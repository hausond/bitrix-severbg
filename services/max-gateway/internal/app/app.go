package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/max-gateway/internal/alerts"
	"bitrix-auto/services/max-gateway/internal/camerasrc"
	"bitrix-auto/services/max-gateway/internal/config"
	"bitrix-auto/services/max-gateway/internal/httpapi"
	"bitrix-auto/services/max-gateway/internal/maxclient"
	"bitrix-auto/services/max-gateway/internal/metrics"
	"bitrix-auto/services/max-gateway/internal/notify"
	"bitrix-auto/services/max-gateway/internal/panelsrc"
	"bitrix-auto/services/max-gateway/internal/store"
)

const (
	// concurrency — сколько панелей проверяется параллельно.
	concurrency       = 8
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 2 * time.Minute
	idleTimeout       = 2 * time.Minute
	readyTimeout      = 10 * time.Second
)

// Run собирает и запускает шлюз мониторинга домофонов и ждёт остановки ctx.
// version попадает в /v1/info. При остановке дожидается текущих запросов (до 15 с).
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, version string) error {
	auth, err := bearer.FromEnv(config.Prefix)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DBPath, nil)
	if err != nil {
		return err
	}
	defer st.Close()

	reg := metrics.New()

	src, err := newSource(cfg)
	if err != nil {
		return err
	}
	// Автопоиск камер и внешние состояния (облако IPEYE, камеры за шлюзом Redline).
	// Выключенный источник даёт nil — движок и /readyz его не проверяют.
	discovery, states := newDiscovery(cfg)
	// Типизированный nil-указатель в интерфейсном поле не равен nil: передаём
	// источник только когда он действительно настроен.
	var discoveryIf alerts.Discovery
	var handlerDiscovery httpapi.Discoverer
	if discovery != nil {
		discoveryIf = discovery
		handlerDiscovery = discovery
	}

	// Клиент MAX нужен только для оповещений и /readyz. Токена нет — движок
	// работает «в журнал», без единой отправки.
	var client *maxclient.Client
	if cfg.BotToken != "" {
		client, err = maxclient.New(maxclient.Options{
			Token:       cfg.BotToken,
			BaseURL:     cfg.APIURL,
			ExtraCAFile: cfg.ExtraCAFile,
			Timeout:     cfg.MaxTimeout,
		})
		if err != nil {
			return err
		}
	}
	// Движок получает отправителя с ограничением частоты (лимит MAX 2
	// сообщения/сек в чат) и повторами кратковременных сбоев; HTTP API (test и
	// /readyz) работает с клиентом напрямую — там нужен и Me.
	engineSnd := engineSender(client)
	if client != nil {
		engineSnd = notify.New(client, notify.Options{
			MinInterval: cfg.SendInterval,
			Retries:     cfg.SendRetries,
		})
	}

	defaults := store.AlertSettings{
		Enabled:          cfg.AlertsEnabled,
		DownAfterSeconds: int(cfg.DownAfter.Seconds()),
		ConfirmOK:        cfg.ConfirmOK,
	}
	// Настройки оповещений уже сохранены в базе — берём их (первый запуск даёт
	// defaults). Так журнал при старте показывает фактическое состояние.
	settings, err := st.LoadAlertSettings(ctx, defaults)
	if err != nil {
		return err
	}

	engine, err := alerts.New(alerts.Options{
		Config: alerts.Config{
			Interval:     cfg.Interval,
			CheckTimeout: cfg.CheckTimeout,
			Concurrency:  concurrency,
			ChatID:       cfg.ChatID,
			Defaults:     defaults,
		},
		Source:    src,
		Discovery: discoveryIf,
		States:    states,
		Checker:   nil, // watch.TCPChecker по умолчанию
		Store:     st,
		Sender:    engineSnd,
		Logger:    log,
		Metrics:   reg,
	})
	if err != nil {
		return err
	}
	go func() {
		if err := engine.Loop(ctx); err != nil {
			log.Error("цикл проверки домофонов остановлен с ошибкой", "err", err.Error())
		}
	}()

	handler, err := httpapi.NewHandler(httpapi.Options{
		Engine:           engine,
		Source:           src,
		Discovery:        handlerDiscovery,
		Store:            st,
		Sender:           apiSender(client),
		Auth:             auth,
		Metrics:          reg,
		Logger:           log,
		Interval:         cfg.Interval,
		Defaults:         defaults,
		ChatID:           cfg.ChatID,
		DiscoveryEnabled: cfg.Discovery,
		Version:          version,
		MaxBodyBytes:     cfg.MaxBodyBytes,
		ReadyTimeout:     readyTimeout,
	})
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("адрес %s: %w", cfg.Addr, err)
	}
	logStart(log, cfg, auth.Callers(), settings.Enabled)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: writeTimeout, IdleTimeout: idleTimeout}
	return serve(ctx, srv, ln)
}

// newSource выбирает источник списка панелей: локальный JSON-файл (если задан
// MAX_GW_PANEL_FILE) либо REST-клиент панели управления.
func newSource(cfg config.Config) (panelsrc.Source, error) {
	if cfg.PanelFile != "" {
		return panelsrc.FileSource{Path: cfg.PanelFile}, nil
	}
	return panelsrc.New(panelsrc.Options{
		BaseURL: cfg.PanelURL,
		Token:   cfg.PanelToken,
		Timeout: cfg.PanelTimeout,
	})
}

// newDiscovery собирает источник автопоиска камер (redline-gateway, pc-admin,
// ipeye-gateway) и источник состояний облака. Автопоиск выключен или нет ни
// одного настроенного источника — nil (движок и /readyz их не используют).
// newDiscovery собирает источник автопоиска камер (redline-gateway, pc-admin,
// ipeye-gateway) и внешние источники состояний (облако IPEYE, камеры за шлюзом
// Redline). Автопоиск выключен или нет ни одного настроенного источника — nil.
func newDiscovery(cfg config.Config) (*camerasrc.Discoverer, []alerts.StateSource) {
	if !cfg.Discovery {
		return nil, nil
	}
	d := &camerasrc.Discoverer{}
	var redline *camerasrc.Redline
	if c, err := camerasrc.NewRedline(camerasrc.Options{BaseURL: cfg.RedlineURL, Token: cfg.RedlineToken, Timeout: cfg.SourceTimeout}); err == nil {
		d.Redline = c
		redline = c
	}
	if c, err := camerasrc.NewPCAdmin(camerasrc.Options{BaseURL: cfg.PCAdminURL, Token: cfg.PCAdminToken, Timeout: cfg.SourceTimeout}); err == nil {
		d.PCAdmin = c
	}
	var ipeye *camerasrc.IPEYE
	if c, err := camerasrc.NewIPEYE(camerasrc.Options{BaseURL: cfg.IPEYEURL, Token: cfg.IPEYEToken, Timeout: cfg.SourceTimeout}); err == nil {
		d.IPEYE = c
		ipeye = c
	}
	if d.Redline == nil && d.PCAdmin == nil && d.IPEYE == nil {
		return nil, nil
	}
	// Порядок источников состояний фиксированный; nil-указатели интерфейсов не шлём.
	var states []alerts.StateSource
	if redline != nil {
		states = append(states, redline)
	}
	if ipeye != nil {
		states = append(states, ipeye)
	}
	return d, states
}

// engineSender отдаёт движку только отправителя; клиента нет — nil-интерфейс,
// чтобы alerts не пытался отправлять в MAX.
func engineSender(c *maxclient.Client) maxclient.Sender {
	if c == nil {
		return nil
	}
	return c
}

// apiSender отдаёт HTTP API клиента MAX (Send и Me) для /readyz; без токена — nil.
func apiSender(c *maxclient.Client) httpapi.Sender {
	if c == nil {
		return nil
	}
	return c
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return fmt.Errorf("HTTP-сервер: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	err := srv.Shutdown(sctx)
	if serr := <-errc; serr != nil && !errors.Is(serr, http.ErrServerClosed) && err == nil {
		err = serr
	}
	return err
}

// logStart пишет параметры запуска без секретов и ПДн: только адреса, флаги и роль.
func logStart(log *slog.Logger, cfg config.Config, callers []string, alertsEnabled bool) {
	if cfg.DeployRole.Warning != "" {
		log.Warn(cfg.DeployRole.Warning, "deploy_role", string(cfg.DeployRole.Role), "deploy_role_file", cfg.DeployRole.Path)
	}
	log.Info("шлюз запущен",
		"addr", cfg.Addr,
		"callers", callers,
		"alerts", alertsEnabled,
		"interval_ms", cfg.Interval.Milliseconds(),
		"check_timeout_ms", cfg.CheckTimeout.Milliseconds(),
		"chat_id_set", cfg.ChatID != 0,
		"send_interval_ms", cfg.SendInterval.Milliseconds(),
		"send_retries", cfg.SendRetries,
		"deploy_role", string(cfg.DeployRole.Role),
		"db", cfg.DBPath)
	if alertsEnabled {
		log.Warn("оповещения в MAX включены", "chat_id_set", cfg.ChatID != 0)
	}
}
