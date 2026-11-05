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
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/store"
)

const (
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
)

// Run запускает сервис и ждёт остановки ctx. При остановке дожидается текущих
// запросов (до 15 с).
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

	handler, err := httpapi.NewHandler(httpapi.Options{
		Store: st, Auth: auth, MaxBodyBytes: cfg.MaxBodyBytes, IdempotencyTTL: cfg.IdempotencyTTL,
		Metrics: metrics.New(), Logger: log,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("адрес %s: %w", cfg.Addr, err)
	}
	logStart(log, cfg, auth.Callers())
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	return serve(ctx, srv, ln)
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
		"deploy_role", string(cfg.DeployRole.Role), "db", cfg.DBPath)
	if cfg.Guard.Mode() != domain.WriteOff {
		log.Warn("действия на машинах включены", "write_mode", string(cfg.Guard.Mode()))
	}
}
