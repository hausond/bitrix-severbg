package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"bitrix-auto/services/billing/internal/config"
	"bitrix-auto/services/billing/internal/fixture"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/store"
)

// Run открывает SQLite, запускает HTTP и включённые обновления до отмены ctx.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	db, err := store.Open(startup, cfg.DBPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if cfg.LoadFixtures || cfg.Sync.Enabled() {
		if err := db.CheckDataMode(startup, cfg.LoadFixtures); err != nil {
			return err
		}
	}
	if cfg.LoadFixtures {
		batch, err := fixture.Load()
		if err != nil {
			return err
		}
		if err := db.Save(startup, batch); err != nil {
			return fmt.Errorf("загрузка фикстур: %w", err)
		}
	}
	handler, err := httpapi.NewHandler(db, cfg.Auth, log, cfg.WriteCallers...)
	if err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(startup, "tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("открытие HTTP-порта: %w", err)
	}
	cancel()
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	log.InfoContext(ctx, "сервис биллинга запущен", "addr", listener.Addr().String(), "fixtures", cfg.LoadFixtures)
	if cfg.Sync.Enabled() {
		stopSync := startSync(ctx, cfg.Sync, db, log)
		defer stopSync()
	}
	if cfg.Browser.Addr == "" {
		return serve(ctx, server, listener)
	}
	edge, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Browser.Addr)
	if err != nil {
		listener.Close()
		return fmt.Errorf("открытие браузерного входа: %w", err)
	}
	browser := &http.Server{Handler: httpapi.BrowserHandler(handler, cfg.Browser.AuthURL, cfg.Browser.Token, cfg.Browser.Origins),
		ReadTimeout: server.ReadTimeout, ReadHeaderTimeout: server.ReadHeaderTimeout, WriteTimeout: server.WriteTimeout, IdleTimeout: server.IdleTimeout}
	group, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 2)
	go func() { done <- serve(group, server, listener) }()
	go func() { done <- serve(group, browser, edge) }()
	first := <-done
	stop()
	return errors.Join(first, <-done)
}

func serve(ctx context.Context, server *http.Server, listener net.Listener) error {
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("работа HTTP-сервера: %w", err)
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := server.Shutdown(stop)
		if err != nil {
			_ = server.Close()
		}
		serveErr := <-done
		if err != nil {
			return fmt.Errorf("остановка HTTP-сервера: %w", err)
		}
		if !errors.Is(serveErr, http.ErrServerClosed) {
			return fmt.Errorf("работа HTTP-сервера: %w", serveErr)
		}
		return nil
	}
}
