package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/pc-admin/internal/domain"
)

func env(over map[string]string) func(string) string {
	base := map[string]string{deployrole.EnvFile: filepath.Join(os.TempDir(), "pc-admin-no-such-role-file")}
	for k, v := range over {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestLoad_Defaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != "127.0.0.1:8087" || c.DBPath != "/data/pc-admin.db" || c.IdempotencyTTL != 24*time.Hour ||
		c.MaxBodyBytes != 256<<10 || c.LogLevel != "info" || c.Guard.Mode() != domain.WriteOff {
		t.Errorf("значения по умолчанию: %+v", c)
	}
	if c.DeployRole.Role != deployrole.RoleDev {
		t.Errorf("роль без файла = %q, ждали dev", c.DeployRole.Role)
	}
}

func TestLoad_Errors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string // имя параметра в тексте ошибки
	}{
		{"плохой_режим", map[string]string{EnvWriteMode: "test_logins"}, EnvWriteMode},
		{"плохой_адрес", map[string]string{EnvAddr: "без-порта"}, EnvAddr},
		{"плохой_срок", map[string]string{EnvIdempotencyTTL: "сутки"}, EnvIdempotencyTTL},
		{"срок_меньше_суток", map[string]string{EnvIdempotencyTTL: "1h"}, EnvIdempotencyTTL},
		{"плохой_предел_тела", map[string]string{EnvMaxBodyKB: "много"}, EnvMaxBodyKB},
		{"нулевой_предел_тела", map[string]string{EnvMaxBodyKB: "0"}, EnvMaxBodyKB},
		{"плохой_уровень_журнала", map[string]string{EnvLogLevel: "шум"}, EnvLogLevel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, ждали упоминание %s", err, tt.want)
			}
		})
	}
}

func TestLoad_WriteAllNeedsRole(t *testing.T) {
	dir := t.TempDir()
	roleFile := filepath.Join(dir, "deploy-role")
	e := map[string]string{EnvWriteMode: "all", deployrole.EnvFile: roleFile}

	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), EnvWriteMode) {
		t.Errorf("all без файла роли: err = %v", err)
	}
	for _, role := range []string{"reference", "production"} {
		if err := os.WriteFile(roleFile, []byte(role+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(env(e))
		if err != nil || c.Guard.Mode() != domain.WriteAll {
			t.Errorf("all при роли %s: %+v, %v", role, c.Guard.Mode(), err)
		}
	}
	if err := os.WriteFile(roleFile, []byte("dev"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(env(e)); err == nil {
		t.Error("all при роли dev должен быть запрещён")
	}
}

func TestLoadDotEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	body := "# комментарий\n\nPC_ADMIN_TEST_FROM_FILE=\"из файла\"\nPC_ADMIN_TEST_PRESET=из файла\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PC_ADMIN_TEST_PRESET", "из окружения")
	t.Setenv("PC_ADMIN_TEST_FROM_FILE", "")
	os.Unsetenv("PC_ADMIN_TEST_FROM_FILE")
	t.Cleanup(func() { os.Unsetenv("PC_ADMIN_TEST_FROM_FILE") })

	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PC_ADMIN_TEST_FROM_FILE"); got != "из файла" {
		t.Errorf("из файла: %q", got)
	}
	if got := os.Getenv("PC_ADMIN_TEST_PRESET"); got != "из окружения" {
		t.Errorf("окружение должно быть важнее файла: %q", got)
	}
	if err := LoadDotEnv(filepath.Join(t.TempDir(), "нет-файла")); err != nil {
		t.Errorf("нет файла — не ошибка: %v", err)
	}
	bad := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(bad, []byte("без равно\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadDotEnv(bad); err == nil {
		t.Error("строка без «=» должна быть ошибкой")
	}
}
