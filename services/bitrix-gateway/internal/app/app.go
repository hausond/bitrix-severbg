package app

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/config"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

// Метрики обращений к порталу.
const (
	metricUpstream    = "bitrix_gw_upstream_calls_total"
	metricWait        = "bitrix_gw_rate_limit_wait_seconds"
	metricRejected    = "bitrix_gw_rate_limit_rejected_total"
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	// writeTimeout ограничивает отдачу ответа: файл сделки (до MaxFileBytes) держится
	// в памяти до конца записи, поэтому зависший клиент не должен удерживать буфер.
	writeTimeout       = 5 * time.Minute
	defaultIdleTimeout = 2 * time.Minute
)

// Run запускает шлюз и ждёт остановки ctx. При остановке дожидается текущих
// запросов (до 15 с) и пишет в журнал итоги: вызовы портала, записи, ожидания лимита.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	return run(ctx, cfg, log, upstreamTransport{})
}

type upstreamTransport struct {
	rest         http.RoundTripper
	cabinetRoots *x509.CertPool
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger, upstream upstreamTransport) error {
	pilotMode := strings.TrimSpace(os.Getenv(config.EnvCabinetPilot))
	var sent bitrix.PortalSendObserver
	switch pilotMode {
	case "once":
		sent = observePilotSend(log, time.Now().Add(pilotSendWindow))
	case "", "off":
	default:
		log.Warn("cabinet_pilot", "result", "invalid_pilot_mode")
	}
	auth, err := bearer.FromEnv(config.Prefix)
	if err != nil {
		return err
	}
	for _, c := range auth.Callers() {
		if _, ok := cfg.Policies.ByCaller[c]; !ok {
			return fmt.Errorf("у вызывающего %s есть токен, но нет политики в %s", c, cfg.PolicyFile)
		}
	}
	st, err := store.Open(ctx, cfg.DBPath, nil)
	if err != nil {
		return err
	}
	defer st.Close()

	reg := metrics.New()
	reg.Counter(metricUpstream, "Обращения к порталу по методам и исходам.", "method", "result")
	reg.Histogram(metricWait, "Ожидание слота общего лимита запросов к порталу.", metrics.DurationBuckets)
	reg.Counter(metricRejected, "Запросы, не дождавшиеся слота общего лимита (429).")
	health := &portalHealth{}

	queue, err := limiter.New(limiter.Options{RPS: cfg.Rate, MaxWait: cfg.RateMaxWait,
		Observer: func(wait time.Duration, rejected bool) {
			if rejected {
				reg.Inc(metricRejected)
				return
			}
			reg.Observe(metricWait, wait)
		}})
	if err != nil {
		return err
	}
	client, err := bitrix.New(cfg.WebhookURL, bitrix.Options{
		Limiter:    queue,
		Logger:     log,
		Transport:  upstream.rest,
		PortalSent: sent,
		Observer: func(method string, callErr error) {
			result := resultOf(callErr)
			reg.Inc(metricUpstream, method, result)
			health.record(callErr)
			log.Info("вызов портала", "method", method, "result", result)
		},
	})
	if err != nil {
		return err
	}
	handler, err := httpapi.NewHandler(httpapi.Options{
		Portal: client, Store: st, Auth: auth, Policies: cfg.Policies.ByCaller,
		TestCategoryID: cfg.Policies.TestCategoryID, TestObjects: cfg.TestObjects, TestSourceDeals: cfg.TestSourceDeals,
		MaxFileBytes: cfg.MaxFileBytes, MaxBodyBytes: cfg.MaxBodyBytes, IdempotencyTTL: cfg.IdempotencyTTL,
		PortalHealth: health.status, Metrics: reg, Logger: log,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("адрес %s: %w", cfg.Addr, err)
	}
	logStart(log, cfg, auth.Callers(), ln.Addr().String())
	if pilotMode == "once" {
		pilotContext, cancelPilot := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runCabinetPilot(pilotContext, client, upstream.cabinetRoots, log)
		}()
		defer func() {
			cancelPilot()
			<-done
		}()
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: writeTimeout, IdleTimeout: defaultIdleTimeout}
	return serve(ctx, srv, ln, log, reg)
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener, log *slog.Logger, reg *metrics.Registry) error {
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
	log.Info("шлюз остановлен: итоги",
		"portal_calls", int64(reg.Total(metricUpstream, "")),
		"portal_writes", int64(reg.Total(metricUpstream, "method", writeMethods...)),
		"rate_limit_waits", reg.HistogramCount(metricWait),
		"rate_limit_rejected", int64(reg.Total(metricRejected, "")))
	return err
}

// writeMethods — изменяющие методы портала (для итога «записей за прогон»).
var writeMethods = []string{"crm.item.update", "crm.timeline.comment.add", "crm.activity.add",
	"crm.activity.todo.add", "crm.activity.update", "crm.contact.add", "crm.contact.update", "crm.contact.delete",
	"crm.item.add", "crm.item.delete"}

func logStart(log *slog.Logger, cfg config.Config, callers []string, addr string) {
	modes := map[string]string{}
	names := make([]string, 0, len(cfg.Policies.ByCaller))
	for name, p := range cfg.Policies.ByCaller {
		names = append(names, name)
		modes[name] = string(p.WriteMode())
	}
	sort.Strings(names)
	if cfg.DeployRole.Warning != "" {
		log.Warn(cfg.DeployRole.Warning, "deploy_role", string(cfg.DeployRole.Role), "deploy_role_file", cfg.DeployRole.Path)
	}
	log.Info("шлюз запущен", "addr", addr, "webhook", bitrix.MaskWebhookURL(cfg.WebhookURL),
		"rate", cfg.Rate, "rate_max_wait_ms", cfg.RateMaxWait.Milliseconds(), "callers", callers,
		"policies", names, "write_modes", modes, "test_objects", cfg.TestObjects,
		"test_source_deals", len(cfg.TestSourceDeals), "deploy_role", string(cfg.DeployRole.Role), "db", cfg.DBPath)
	for _, name := range names {
		if cfg.Policies.ByCaller[name].WriteMode() != domain.WriteOff {
			log.Warn("запись в портал включена политикой", "caller", name, "write_mode", modes[name])
		}
	}
}

// resultOf — исход обращения для метки метрики: ok или класс ошибки.
func resultOf(err error) string {
	if err == nil {
		return "ok"
	}
	var be *bitrix.Error
	if !errors.As(err, &be) {
		return "error"
	}
	switch be.Kind {
	case bitrix.KindQueryLimit, bitrix.KindOperationTimeLimit:
		return "rate_limited"
	case bitrix.KindUnauthorized, bitrix.KindInsufficientScope, bitrix.KindAccessDenied:
		return "access_denied"
	case bitrix.KindNotFound:
		return "not_found"
	case bitrix.KindServer, bitrix.KindTransport:
		return "unavailable"
	case bitrix.KindMethodNotAllowed:
		return "forbidden"
	}
	return "error"
}

// portalHealth — итог последнего обращения к порталу для /readyz: не готов, только
// если портал отказал в доступе или заблокировал запросы (сеть и лимиты — временно).
type portalHealth struct {
	mu     sync.Mutex
	detail string
}

func (h *portalHealth) record(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var be *bitrix.Error
	switch {
	case err == nil:
		h.detail = ""
	case errors.As(err, &be) && (be.Kind == bitrix.KindUnauthorized || be.Kind == bitrix.KindInsufficientScope):
		h.detail = "портал не принимает вебхук: " + be.Hint()
	case errors.As(err, &be) && be.Kind == bitrix.KindBlocked:
		h.detail = "портал заблокировал REST-запросы (OVERLOAD_LIMIT)"
	}
}

func (h *portalHealth) status() (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.detail == "", h.detail
}
