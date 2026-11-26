package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoad_ProviderDefaultsAndValidation(t *testing.T) {
	t.Setenv("BILLING_ADDR", "127.0.0.1:8088")
	t.Setenv("BILLING_DB_PATH", "billing.db")
	t.Setenv("BILLING_LOAD_FIXTURES", "false")
	t.Setenv("BILLING_TOKEN_PANEL", "example-panel-token")
	t.Setenv("BILLING_WRITE_CALLERS", "")
	t.Setenv("BILLING_REGRU_ENABLED", "false")
	t.Setenv("BILLING_MANGO_ENABLED", "false")
	t.Setenv("BILLING_UIS_ENABLED", "false")
	t.Setenv("BILLING_SYNC_INTERVAL", "7m")
	t.Setenv("BILLING_HTTP_TIMEOUT", "3s")

	cfg, err := Load()
	if err != nil || cfg.Sync.Enabled() || cfg.Sync.Interval != 7*time.Minute || cfg.Sync.HTTPTimeout != 3*time.Second {
		t.Fatalf("настройки обновления: %v", err)
	}
	t.Setenv("BILLING_MANGO_ENABLED", "true")
	t.Setenv("BILLING_MANGO_ACCOUNT_ID", "vpbx-main")
	t.Setenv("BILLING_MANGO_URL", "http://127.0.0.1:12345")
	t.Setenv("BILLING_MANGO_API_KEY", "example-api-key")
	t.Setenv("BILLING_MANGO_API_SALT", "example-salt")
	t.Setenv("BILLING_MANGO_TIMEZONE", "Local")
	checkLoadError(t, "BILLING_MANGO_TIMEZONE")

	t.Setenv("BILLING_MANGO_TIMEZONE", "Asia/Yekaterinburg")
	cfg, err = Load()
	if err != nil || cfg.Sync.Mango == nil || cfg.Sync.Mango.Location.String() != "Asia/Yekaterinburg" {
		t.Fatalf("настройки MANGO OFFICE: %v", err)
	}
	t.Setenv("BILLING_LOAD_FIXTURES", "true")
	checkLoadError(t, "BILLING_LOAD_FIXTURES")
	t.Setenv("BILLING_LOAD_FIXTURES", "false")
	t.Setenv("BILLING_UIS_ENABLED", "true")
	t.Setenv("BILLING_UIS_ACCOUNT_ID", "500")
	t.Setenv("BILLING_UIS_URL", "https://dataapi.uiscom.ru/v2.0")
	t.Setenv("BILLING_UIS_TOKEN", "example-uis-token")
	t.Setenv("BILLING_UIS_CURRENCY", "")
	checkLoadError(t, "BILLING_UIS_CURRENCY")

	t.Setenv("BILLING_UIS_CURRENCY", "RUB")
	t.Setenv("BILLING_UIS_URL", "https://dataapi.uiscom.ru/v2.0?secret=example-url-token")
	checkLoadError(t, "BILLING_UIS_URL")

	t.Setenv("BILLING_UIS_MODE", "snapshot")
	t.Setenv("BILLING_UIS_TOKEN", "")
	t.Setenv("BILLING_UIS_SNAPSHOT_DIR", "relative")
	checkLoadError(t, "BILLING_UIS_SNAPSHOT_DIR")
	dir := t.TempDir()
	t.Setenv("BILLING_UIS_SNAPSHOT_DIR", dir)
	cfg, err = Load()
	if err != nil || cfg.Sync.UIS == nil || cfg.Sync.UIS.SnapshotDir != dir || cfg.Sync.UIS.Token != "" || cfg.Sync.UIS.URL != "" {
		t.Fatalf("настройки снимка UIS: %v", err)
	}
	t.Setenv("BILLING_UIS_CURRENCY", "USD")
	checkLoadError(t, "BILLING_UIS_CURRENCY")
}

func checkLoadError(t *testing.T, key string) {
	t.Helper()
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "example-") {
		t.Fatalf("ожидалась безопасная ошибка для %s", key)
	}
}

func TestLoadIPEYE(t *testing.T) {
	t.Setenv("BILLING_IPEYE_ENABLED", "false")
	if err := os.Unsetenv("BILLING_IPEYE_ENABLED"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BILLING_IPEYE_ACCOUNT_ID", "")
	t.Setenv("BILLING_IPEYE_GW_URL", "")
	t.Setenv("BILLING_IPEYE_GW_TOKEN", "")
	sync, err := loadSync()
	if err != nil || sync.IPEYE != nil {
		t.Fatalf("интеграция по умолчанию: %v", err)
	}

	checkError := func(key string) {
		t.Helper()
		if _, err := loadIPEYE(); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("ожидалась ошибка в %s", key)
		}
	}
	t.Setenv("BILLING_IPEYE_ENABLED", "true")
	checkError("BILLING_IPEYE_ACCOUNT_ID")
	t.Setenv("BILLING_IPEYE_ACCOUNT_ID", "ipeye-main")
	t.Setenv("BILLING_IPEYE_GW_URL", "http://ipeye-gateway:8080?key=private")
	checkError("BILLING_IPEYE_GW_URL")
	t.Setenv("BILLING_IPEYE_GW_URL", "http://ipeye-gateway:8080")
	checkError("BILLING_IPEYE_GW_TOKEN")
	t.Setenv("BILLING_IPEYE_GW_TOKEN", "example-route-token")
	sync, err = loadSync()
	if err != nil || sync.IPEYE == nil || !(Sync{IPEYE: sync.IPEYE}).Enabled() || sync.IPEYE.ID != "ipeye-main" {
		t.Fatalf("настройки IPEYE: %v", err)
	}
}
