package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/pc-admin/internal/config"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func loadConfig(t *testing.T, addr string) config.Config {
	t.Helper()
	env := map[string]string{
		config.EnvAddr:   addr,
		config.EnvDBPath: filepath.Join(t.TempDir(), "pc-admin.db"),
		// Файла роли нет — роль dev: режим записи остаётся off.
		deployrole.EnvFile: filepath.Join(t.TempDir(), "нет-файла-роли"),
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRun_ServesAndStops(t *testing.T) {
	t.Setenv("PC_ADMIN_TOKEN_PANEL", "test-panel-token-0123456789")
	addr := freeAddr(t)
	cfg := loadConfig(t, addr)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, slog.New(slog.NewJSONHandler(io.Discard, nil))) }()

	var status int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if status != http.StatusOK {
		t.Errorf("healthz: статус %d", status)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("остановка: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("сервис не остановился")
	}
}

func TestRun_NoTokens(t *testing.T) {
	// Без PC_ADMIN_TOKEN_<CALLER> сервис не стартует: открытого API без авторизации не бывает.
	for _, kv := range []string{"PC_ADMIN_TOKEN_PANEL"} {
		t.Setenv(kv, "")
	}
	cfg := loadConfig(t, freeAddr(t))
	if err := Run(context.Background(), cfg, slog.New(slog.NewJSONHandler(io.Discard, nil))); err == nil {
		t.Error("ждали ошибку: не задан токен вызывающего")
	}
}
