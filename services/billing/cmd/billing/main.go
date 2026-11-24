package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"bitrix-auto/services/billing/internal/app"
	"bitrix-auto/services/billing/internal/config"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "billing", "version", "1.0.0")
	if err := run(log); err != nil {
		log.Error("сервис биллинга завершился", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, cfg, log)
}
