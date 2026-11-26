package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/ipeye-gateway/internal/config"
	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/gate"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/metrics"
	"bitrix-auto/services/ipeye-gateway/internal/snapshot"
	"bitrix-auto/services/ipeye-gateway/internal/store"
)

// Метрики обращений к IPEYE.
const (
	metricUpstream    = "ipeye_gw_upstream_calls_total"
	metricLKFailures  = "ipeye_gw_lk_failures_total"
	metricQueueWait   = "ipeye_gw_lk_queue_wait_seconds"
	metricQueueReject = "ipeye_gw_lk_queue_rejected_total"
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 2 * time.Minute
	idleTimeout       = 2 * time.Minute
)

// Цели обращений (метка target).
const (
	targetAPI = "api"
	targetLK  = "lk"
)

// Run запускает шлюз и ждёт остановки ctx. При остановке дожидается текущих
// запросов (до 15 с) и пишет в журнал итоги: обращения к API и веб-ЛК, изменения,
// очередь к веб-ЛК.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	auth, err := bearer.FromEnv(config.Prefix)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DBPath, nil)
	if err != nil {
		return err
	}
	defer st.Close()
	secret, err := st.FingerprintSecret(ctx)
	if err != nil {
		return err
	}

	reg := metrics.New()
	reg.Counter(metricUpstream, "Обращения к IPEYE: цель (api, lk), операция и исход.", "target", "op", "result")
	reg.Counter(metricLKFailures, "Неудачные обращения к веб-ЛК.")
	reg.Histogram(metricQueueWait, "Ожидание очереди к веб-ЛК.", metrics.DurationBuckets)
	reg.Counter(metricQueueReject, "Операции, не дождавшиеся очереди к веб-ЛК (429).")

	api, lk, err := newClients(cfg, log, reg)
	if err != nil {
		return err
	}
	snaps, err := snapshot.New(api.Snapshot, cfg.SnapshotTTL, nil)
	if err != nil {
		return err
	}
	lkGate, err := gate.New(cfg.LKMaxWait, func(wait time.Duration, rejected bool) {
		if rejected {
			reg.Inc(metricQueueReject)
			return
		}
		reg.Observe(metricQueueWait, wait)
	})
	if err != nil {
		return err
	}
	handler, err := httpapi.NewHandler(httpapi.Options{
		API: api, LK: lk, Snapshots: snaps, Gate: lkGate, Store: st, Auth: auth, Guard: cfg.Guard,
		FingerprintSecret: secret, MaxBodyBytes: cfg.MaxBodyBytes, IdempotencyTTL: cfg.IdempotencyTTL,
		WriteTimeout: cfg.WriteTimeout, Metrics: reg, Logger: log,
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
	return serve(ctx, srv, ln, log, reg)
}

// newClients — клиенты API и веб-ЛК с защитой записи шлюза: в режиме all —
// изменения любых логинов, test_logins — только тестовых, off — никаких.
func newClients(cfg config.Config, log *slog.Logger, reg *metrics.Registry) (*ipeye.Client, *ipeye.LK, error) {
	live := cfg.Guard.Mode() == domain.WriteAll
	var test []string
	if cfg.Guard.Mode() == domain.WriteTestLogins {
		test = cfg.Guard.TestLogins()
	}
	api, err := ipeye.New(ipeye.Options{
		BaseURL: cfg.APIURL, Login: cfg.Login, Password: cfg.Password,
		RateLimitRPS: cfg.APIRate, RequestTimeout: cfg.RequestTimeout,
		Live: live, TestLogins: test, Logger: log, Observer: observer(targetAPI, log, reg),
	})
	if err != nil {
		return nil, nil, err
	}
	lk, err := ipeye.NewLK(ipeye.LKOptions{
		URL: cfg.LKURL, Login: cfg.LKLogin, Password: cfg.LKPassword, UserGroup: cfg.LKUserGroup,
		RateLimitRPS: 1 / cfg.LKInterval.Seconds(), RateLimitBurst: 1, RequestTimeout: cfg.RequestTimeout,
		Live: live, TestLogins: test, Logger: log, Observer: observer(targetLK, log, reg),
	})
	if err != nil {
		return nil, nil, err
	}
	return api, lk, nil
}

// observer — журнал «вызов IPEYE» и метрики на каждое HTTP-обращение. В op нет
// логинов и тел (только метод и путь API или route веб-ЛК).
func observer(target string, log *slog.Logger, reg *metrics.Registry) func(op string, err error) {
	return func(op string, err error) {
		result := resultOf(err)
		reg.Inc(metricUpstream, target, op, result)
		if target == targetLK && err != nil {
			reg.Inc(metricLKFailures)
		}
		log.Info("вызов IPEYE", "target", target, "op", op, "result", result, "write", IsWriteOp(op))
	}
}

// IsWriteOp — изменяющее обращение к IPEYE: PATCH/DELETE API или мастер
// псевдопользователя веб-ЛК (любой шаг).
func IsWriteOp(op string) bool {
	method, rest, _ := strings.Cut(op, " ")
	switch method {
	case http.MethodPatch, http.MethodDelete, http.MethodPut:
		return true
	case http.MethodPost:
		return strings.HasPrefix(rest, "proc_sub_user_add") || strings.HasPrefix(rest, "proc_sub_user_edit")
	}
	return false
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
		"api_calls", int64(reg.Total(metricUpstream, "target", targetAPI)),
		"lk_calls", int64(reg.Total(metricUpstream, "target", targetLK)),
		"lk_failures", int64(reg.Total(metricLKFailures, "")),
		"lk_queue_waits", reg.HistogramCount(metricQueueWait),
		"lk_queue_rejected", int64(reg.Total(metricQueueReject, "")))
	return err
}

func logStart(log *slog.Logger, cfg config.Config, callers []string) {
	test := cfg.Guard.TestLogins()
	sort.Strings(test)
	if cfg.DeployRole.Warning != "" {
		log.Warn(cfg.DeployRole.Warning, "deploy_role", string(cfg.DeployRole.Role), "deploy_role_file", cfg.DeployRole.Path)
	}
	log.Info("шлюз запущен", "addr", cfg.Addr, "callers", callers, "write_mode", string(cfg.Guard.Mode()),
		"deploy_role", string(cfg.DeployRole.Role),
		"test_logins", test, "snapshot_ttl_ms", cfg.SnapshotTTL.Milliseconds(), "lk_interval_ms", cfg.LKInterval.Milliseconds(),
		"lk_max_wait_ms", cfg.LKMaxWait.Milliseconds(), "lk_user_group", cfg.LKUserGroup, "db", cfg.DBPath)
	if cfg.Guard.Mode() != domain.WriteOff {
		log.Warn("запись в IPEYE включена", "write_mode", string(cfg.Guard.Mode()))
	}
}

// resultOf — исход обращения для метки метрики: ok или класс ошибки.
func resultOf(err error) string {
	if err == nil {
		return "ok"
	}
	var e *ipeye.Error
	if !errors.As(err, &e) {
		return "error"
	}
	switch e.Kind {
	case ipeye.KindRateLimited:
		return "rate_limited"
	case ipeye.KindUnauthorized:
		return "unauthorized"
	case ipeye.KindCaptcha:
		return "captcha"
	case ipeye.KindMutationNotAllowed:
		return "forbidden"
	case ipeye.KindNotFound, ipeye.KindUserNotFound:
		return "not_found"
	case ipeye.KindServer, ipeye.KindTransport:
		return "unavailable"
	}
	return "error"
}
