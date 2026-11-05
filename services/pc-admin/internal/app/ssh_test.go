package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

func loadConfigWith(t *testing.T, addr string, extra map[string]string) config.Config {
	t.Helper()
	env := map[string]string{
		config.EnvAddr:     addr,
		config.EnvDBPath:   filepath.Join(t.TempDir(), "pc-admin.db"),
		deployrole.EnvFile: filepath.Join(t.TempDir(), "нет-файла-роли"),
	}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRun_ServiceKeyLoadedAtStart(t *testing.T) {
	const token = "example-panel-token-0123456789"
	t.Setenv("PC_ADMIN_TOKEN_PANEL", token)
	keyFile := filepath.Join(t.TempDir(), "service_key")
	pub, err := sshx.GenerateKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	cfg := loadConfigWith(t, addr, map[string]string{config.EnvSSHKeyFile: keyFile, config.EnvSSHPassword: "example-ssh-password"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, slog.New(slog.NewJSONHandler(io.Discard, nil))) }()

	var body map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/ssh/public-key", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if body["public_key"] != sshx.PublicKeyLine(pub) {
		t.Errorf("публичный ключ в ответе: %v", body)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("остановка: %v", err)
	}
}

func TestRun_BadServiceKeyFile(t *testing.T) {
	t.Setenv("PC_ADMIN_TOKEN_PANEL", "example-panel-token-0123456789")
	keyFile := filepath.Join(t.TempDir(), "not_a_key")
	if err := os.WriteFile(keyFile, []byte("secret-looking-text"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfigWith(t, freeAddr(t), map[string]string{config.EnvSSHKeyFile: keyFile})
	err := Run(context.Background(), cfg, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), config.EnvSSHKeyFile) || strings.Contains(err.Error(), "secret-looking-text") {
		t.Errorf("ожидалась ошибка с именем параметра и без содержимого файла: %v", err)
	}
}
