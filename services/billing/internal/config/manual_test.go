package config

import (
	"slices"
	"testing"
)

func TestLoad_RequiresTokensForWriteCallers(t *testing.T) {
	t.Setenv("BILLING_ADDR", "127.0.0.1:8088")
	t.Setenv("BILLING_DB_PATH", "billing.db")
	t.Setenv("BILLING_LOAD_FIXTURES", "false")
	t.Setenv("BILLING_REGRU_ENABLED", "false")
	t.Setenv("BILLING_MANGO_ENABLED", "false")
	t.Setenv("BILLING_UIS_ENABLED", "false")
	t.Setenv("BILLING_TOKEN_PANEL", "example-billing-reader")
	t.Setenv("BILLING_TOKEN_PANEL_EDITOR", "example-billing-editor")
	t.Setenv("BILLING_WRITE_CALLERS", "")
	cfg, err := Load()
	if err != nil || len(cfg.WriteCallers) != 0 {
		t.Fatalf("запись должна быть выключена по умолчанию: %v", err)
	}
	t.Setenv("BILLING_WRITE_CALLERS", "panel-editor")
	cfg, err = Load()
	if err != nil || !slices.Equal(cfg.WriteCallers, []string{"panel-editor"}) {
		t.Fatalf("список вызывающих для ручного ввода: %v, %v", cfg.WriteCallers, err)
	}
	t.Setenv("BILLING_WRITE_CALLERS", "unknown-example")
	checkLoadError(t, "BILLING_WRITE_CALLERS")
}
