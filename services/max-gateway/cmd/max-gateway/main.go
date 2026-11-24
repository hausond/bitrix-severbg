// Команда max-gateway — шлюз мониторинга домофонов и оповещений в MAX.
//
//	max-gateway [-env-file .env]          запустить шлюз
//	max-gateway healthcheck [-env-file …] проверить /healthz (для HEALTHCHECK в Docker)
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"bitrix-auto/services/max-gateway/internal/app"
	"bitrix-auto/services/max-gateway/internal/config"
)

// version — версия сборки (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("max-gateway "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", ".env", "файл переменных окружения (нет файла — только окружение)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := config.LoadDotEnv(*envFile); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	switch cmd {
	case "serve":
		return serve(stderr)
	case "healthcheck":
		return healthcheck(stderr)
	}
	fmt.Fprintf(stderr, "неизвестная команда %q (serve, healthcheck)\n", cmd)
	return 2
}

func serve(stderr io.Writer) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, "конфигурация:", err)
		return 1
	}
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.LogLevel))
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).
		With("service", "max-gateway", "version", version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg, log, version); err != nil {
		log.Error("шлюз не запущен или остановлен с ошибкой", "err", err.Error())
		return 1
	}
	return 0
}

// healthcheck запрашивает /healthz на адресе MAX_GW_ADDR (0.0.0.0/:: → 127.0.0.1).
func healthcheck(stderr io.Writer) int {
	addr := strings.TrimSpace(os.Getenv(config.EnvAddr))
	if addr == "" {
		addr = config.DefaultAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(stderr, config.EnvAddr+": ожидается хост:порт")
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "healthz:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "healthz: статус", resp.StatusCode)
		return 1
	}
	return 0
}
