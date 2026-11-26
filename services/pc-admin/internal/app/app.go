package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/onecbases"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/poller"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routerpoll"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

const (
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	// writeTimeout большой (5 мин): выгрузки CSV/XLSX и конфигурации роутеров
	// пишутся потоково и по медленному каналу идут долго; при этом зависший
	// клиент не удерживает буфер бесконечно.
	writeTimeout = 5 * time.Minute
	idleTimeout  = 2 * time.Minute
)

// Run запускает сервис и ждёт остановки ctx. При остановке дожидается текущих
// запросов (до 15 с).
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	auth, err := bearer.FromEnv(config.Prefix)
	if err != nil {
		return err
	}
	var storeOpts []store.Option
	if cfg.Secrets != nil {
		storeOpts = append(storeOpts, store.WithSecretBox(cfg.Secrets))
	}
	st, err := store.Open(ctx, cfg.DBPath, nil, storeOpts...)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := migrateLegacyPasswords(ctx, st, log); err != nil {
		return err
	}

	reg := metrics.New()
	rs, info, err := newRemote(cfg, st, reg, log)
	if err != nil {
		return err
	}
	defer rs.Close()

	// Автоопрос: планировщик живёт до остановки сервиса; перед закрытием базы и SSH-сервиса его дожидаются
	// (defer-ы выполняются в обратном порядке).
	sched, err := newScheduler(cfg, st, rs, reg, log)
	if err != nil {
		return err
	}
	var lastTick func() (time.Time, bool)
	if sched != nil {
		pctx, pcancel := context.WithCancel(ctx)
		pollDone := make(chan struct{})
		go func() { defer close(pollDone); sched.Run(pctx) }()
		defer func() { pcancel(); <-pollDone }()
		lastTick = sched.LastTick
	}

	// Контроль версий 1С (шаг 10.16a): только чтение обменки. Цикл автопроверки живёт до остановки сервиса.
	oc, err := onec.New(onec.Options{Config: cfg.OneC, Store: st, Metrics: reg, Logger: log})
	if err != nil {
		return err
	}
	octx, ocancel := context.WithCancel(ctx)
	ocDone := make(chan struct{})
	go func() { defer close(ocDone); oc.Run(octx) }()
	defer func() { ocancel(); <-ocDone }()

	// Обновление платформы 1С на машинах (шаг 10.16b): манифест эталонной версии и очередь задач. Без настроек обменки
	// функция выключена. Остановка сервиса задачи не отменяет: установка идёт на машине отдельным процессом.
	// Прописывание баз 1С (шаг 10.17b): назначения машинам и общий список на ПК; после успешной установки 1С — автоприменение.
	bases, err := onecbases.New(onecbases.Options{Store: st, Remote: rs, Guard: cfg.Guard, ListPath: cfg.OneC.Update.CommonListPath,
		AllowServerOS: cfg.OneC.Update.AllowServerOS, Concurrency: cfg.OneC.Update.BasesConcurrency, Logger: log})
	if err != nil {
		return err
	}
	defer bases.Close()
	updater, stopUpdater, err := newOneCUpdater(ctx, cfg, st, rs, oc, bases, reg, log)
	if err != nil {
		return err
	}
	defer stopUpdater()

	// Проверка роутеров MikroTik (шаг 10.18a): только чтение, один вход и три команды print на роутер.
	rosClient := routeros.New(routeros.Config{DialTimeout: cfg.Routers.DialTimeout, CmdTimeout: cfg.Routers.CmdTimeout,
		SessionTimeout: cfg.Routers.SessionTimeout, CollectTimeout: cfg.Routers.CollectTimeout,
		RefreshTimeout: cfg.Routers.RefreshTimeout, ExportMaxBytes: cfg.Routers.ConfigMaxBytes,
		ObjectComments: cfg.Routers.ObjectComments,
		LeaseComments:  cfg.Routers.LeaseComments && cfg.Routers.StoreHostnames})
	// Запись на роутеры (шаг 10.19b/c): режим PC_ADMIN_ROUTER_WRITE_MODE (off по умолчанию) и флаг read_only у роутера.
	// Закрытые ключи сервиса — в каталоге PC_ADMIN_ROUTER_KEY_DIR, шифрованные тем же ключом, что пароли.
	rtr, err := routers.New(routers.Options{Store: st, Checker: rosClient, Collector: rosClient, Tools: rosClient,
		CommentEditAllowed: cfg.DeployRole.Role.AllowsLiveAll(), Writer: rosClient, Keys: routerkeys.New(cfg.Routers.KeyDir, cfg.Secrets), Guard: cfg.Routers.Guard,
		EraseAfterKey: cfg.Routers.EraseAfterKey, RevertTimeout: cfg.Routers.RevertTimeout, SourceAddrs: cfg.Routers.SourceAddrs,
		ConfigKeep:     cfg.Routers.ConfigKeep,
		StoreHostnames: cfg.Routers.StoreHostnames, MaxClients: cfg.Routers.MaxClients, ActiveWindow: cfg.Routers.ActiveWindow,
		MinInterval: cfg.Routers.MinInterval, Concurrency: cfg.Routers.Concurrency, Metrics: reg, Logger: log,
		Poller: rosClient, StoreConfig: cfg.Secrets != nil,
		Maint: rosClient, MaintCfg: routers.MaintConfig{BackupMaxBytes: cfg.RouterMaint.BackupMaxBytes, BackupKeep: cfg.RouterMaint.BackupKeep,
			RebootWait: cfg.RouterMaint.RebootWait, UpdateWait: cfg.RouterMaint.UpdateWait, RebootCooldown: cfg.RouterMaint.RebootCooldown,
			MinFree: cfg.RouterMaint.UpdateMinFree, BackupInterval: cfg.RouterMaint.BackupInterval}})
	if err != nil {
		return err
	}
	defer rtr.Close()
	// Операции обслуживания, прерванные перезапуском сервиса, помечаются interrupted: роутер ждёт осмотра (шаг 10.22).
	if n, rerr := rtr.RecoverMaintenance(ctx); rerr != nil {
		return rerr
	} else if n > 0 {
		log.WarnContext(ctx, "операции обслуживания роутеров прерваны перезапуском", "count", n)
	}

	// Опрос роутеров по расписанию (шаги 10.18c, 10.21): только чтение, те же защиты, что у ручных проверок. Стартовое
	// состояние — PC_ADMIN_ROUTER_POLL_ENABLED (по умолчанию выключен: ни одного подключения). Планировщик
	// останавливается раньше сервиса роутеров и базы (defer-ы выполняются в обратном порядке).
	st.SetMonitorConfig(store.MonitorConfig{GoneAfter: cfg.RouterPoll.GoneAfter, ClientKeep: cfg.RouterPoll.ClientKeep,
		UnreachableAfter: cfg.RouterPoll.AlertUnreachableAfter})
	routerPoll, err := routerpoll.New(routerpoll.Options{Store: st, Routers: rtr, Backups: rtr, Config: cfg.RouterPoll, Metrics: reg, Logger: log})
	if err != nil {
		return err
	}
	rpctx, rpcancel := context.WithCancel(ctx)
	rpDone := make(chan struct{})
	go func() { defer close(rpDone); routerPoll.Run(rpctx) }()
	defer func() { rpcancel(); <-rpDone }()

	handler, err := httpapi.NewHandler(httpapi.Options{
		Store: st, Remote: rs, OneC: oc, OneCUpdate: updater, Bases: bases, Info: info, Auth: auth, MaxBodyBytes: cfg.MaxBodyBytes, IdempotencyTTL: cfg.IdempotencyTTL,
		Routers: rtr, RouterWrite: rtr, RouterMaint: rtr, RouterDefaultUser: cfg.Routers.DefaultUser,
		RouterCheckTimeout:   cfg.Routers.SessionTimeout + 2*cfg.Routers.DialTimeout + 60*time.Second,
		RouterCollectTimeout: cfg.Routers.CollectTimeout + 2*cfg.Routers.DialTimeout + 60*time.Second,
		RouterRefreshTimeout: cfg.Routers.RefreshTimeout + 2*cfg.Routers.DialTimeout + 60*time.Second,
		RouterPoller:         routerPoll, RouterExportMaxRows: cfg.RouterPoll.ExportMaxRows,
		LastTick: lastTick, Metrics: reg, Logger: log,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("адрес %s: %w", cfg.Addr, err)
	}
	logStart(log, cfg, auth.Callers())
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: writeTimeout, IdleTimeout: idleTimeout}
	return serve(ctx, srv, ln)
}

// newOneCUpdater собирает сервис обновления платформы 1С и запускает его цикл. Обменка не настроена — nil и пустая
// остановка (обработчики HTTP отвечают «не настроено»).
func newOneCUpdater(ctx context.Context, cfg config.Config, st *store.Store, rs *remote.Service, oc *onec.Service, bases *onecbases.Service,
	reg *metrics.Registry, log *slog.Logger) (httpapi.OneCUpdater, func(), error) {
	if !oc.Configured() {
		return nil, func() {}, nil
	}
	up, err := onecupdate.New(onecupdate.Options{Store: st, Remote: rs, Share: oc, Guard: cfg.Guard, Update: cfg.OneC.Update,
		AfterInstall: bases.AfterInstall, Metrics: reg, Logger: log})
	if err != nil {
		return nil, nil, err
	}
	uctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); up.Run(uctx) }()
	return up, func() { cancel(); <-done }, nil
}

// migrateLegacyPasswords при наличии ключа шифрования один раз шифрует старые пароли машин
// открытым текстом; без ключа оставляет их рабочими и предупреждает числом записей (без значений).
func migrateLegacyPasswords(ctx context.Context, st *store.Store, log *slog.Logger) error {
	if st.SecretsEnabled() {
		n, err := st.EncryptLegacyPasswords(ctx)
		if err != nil {
			return fmt.Errorf("шифрование старых паролей машин: %w", err)
		}
		if n > 0 {
			log.Info("старые пароли машин зашифрованы", "count", n)
		}
		return nil
	}
	n, err := st.CountLegacyPasswords(ctx)
	if err != nil {
		return fmt.Errorf("проверка паролей машин: %w", err)
	}
	if n > 0 {
		log.Warn("пароли машин хранятся открытым текстом: ключ шифрования не задан", "count", n, "env", config.EnvSecretKey)
	}
	return nil
}

// newRemote собирает SSH-клиент и сервис действий на машинах. Служебный ключ
// загружается при старте: файл задан, но не читается или не ed25519 — сервис не
// стартует (ошибка называет параметр, но не содержимое файла).
func newRemote(cfg config.Config, st *store.Store, reg *metrics.Registry, log *slog.Logger) (*remote.Service, httpapi.Info, error) {
	info := httpapi.Info{WriteMode: string(cfg.Guard.Mode()), DeployRole: string(cfg.DeployRole.Role), SSHUser: cfg.SSH.User,
		AutoInstallKey: cfg.AutoInstallKey, Polling: pollingInfo(cfg.Poll)}
	scfg := sshx.Config{
		User: cfg.SSH.User, Password: cfg.SSH.Password.Reveal(), Port: cfg.SSH.Port,
		DialTimeout: cfg.SSH.DialTimeout, CmdTimeout: cfg.SSH.CmdTimeout, Concurrency: cfg.SSH.Concurrency,
	}
	publicKey := ""
	if cfg.SSH.KeyFile != "" {
		signer, err := sshx.LoadSigner(cfg.SSH.KeyFile)
		if err != nil {
			return nil, httpapi.Info{}, fmt.Errorf("%s: %w", config.EnvSSHKeyFile, err)
		}
		scfg.Signer = signer
		publicKey = sshx.PublicKeyLine(signer.PublicKey())
		info.PublicKey, info.KeyFingerprint = publicKey, ssh.FingerprintSHA256(signer.PublicKey())
	}
	client, err := sshx.New(scfg)
	if err != nil {
		return nil, httpapi.Info{}, err
	}
	rs, err := remote.New(remote.Options{Store: st, Transport: client, Guard: cfg.Guard, PublicKey: publicKey,
		AutoInstall: cfg.AutoInstallKey, CommonListPath: cfg.OneC.Update.CommonListPath, Metrics: reg, Logger: log})
	if err != nil {
		return nil, httpapi.Info{}, err
	}
	return rs, info, nil
}

// pollingInfo переводит настройки автоопроса в то, что показывает /v1/info.
func pollingInfo(p config.Poll) httpapi.PollingConfig {
	return httpapi.PollingConfig{Enabled: p.Enabled, StatusInterval: p.StatusInterval, PortsInterval: p.PortsInterval,
		SoftwareInterval: p.SoftwareInterval, FirewallInterval: p.FirewallInterval, Concurrency: p.Concurrency, BackoffMax: p.BackoffMax}
}

// newScheduler создаёт планировщик автоопроса; выключен настройкой (PC_ADMIN_POLL_ENABLED) — nil: ни одной горутины,
// ни одного запроса к машинам.
func newScheduler(cfg config.Config, st *store.Store, rs *remote.Service, reg *metrics.Registry, log *slog.Logger) (*poller.Scheduler, error) {
	if !cfg.Poll.Enabled {
		return nil, nil
	}
	return poller.New(poller.Options{
		Config: poller.Config{
			Enabled: true,
			Intervals: map[domain.PollKind]time.Duration{
				domain.PollStatus: cfg.Poll.StatusInterval, domain.PollPorts: cfg.Poll.PortsInterval,
				domain.PollSoftware: cfg.Poll.SoftwareInterval, domain.PollFirewall: cfg.Poll.FirewallInterval,
			},
			Concurrency: cfg.Poll.Concurrency, BackoffMax: cfg.Poll.BackoffMax,
		},
		Store: st, Runner: rs, Metrics: reg, Logger: log,
	})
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

func logStart(log *slog.Logger, cfg config.Config, callers []string) {
	if cfg.DeployRole.Warning != "" {
		log.Warn(cfg.DeployRole.Warning, "deploy_role", string(cfg.DeployRole.Role), "deploy_role_file", cfg.DeployRole.Path)
	}
	log.Info("сервис запущен", "addr", cfg.Addr, "callers", callers, "write_mode", string(cfg.Guard.Mode()),
		"deploy_role", string(cfg.DeployRole.Role), "db", cfg.DBPath, "ssh_user", cfg.SSH.User,
		"ssh_password_configured", cfg.SSH.Password != "", "ssh_key_configured", cfg.SSH.KeyFile != "", "secrets_enabled", cfg.Secrets != nil,
		"ssh_concurrency", cfg.SSH.Concurrency, "auto_install_key", cfg.AutoInstallKey, "poll_enabled", cfg.Poll.Enabled,
		"onec_configured", cfg.OneC.Configured(), "onec_check_interval", cfg.OneC.CheckInterval.String())
	if cfg.Guard.Mode() != domain.WriteOff {
		log.Warn("действия на машинах включены", "write_mode", string(cfg.Guard.Mode()))
	}
}
