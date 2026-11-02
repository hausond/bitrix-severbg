package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/ipeye-gateway/internal/domain"
)

const (
	exampleLogin    = "TEST-uk-account"
	examplePassword = "uk-example-password"
)

func env(over map[string]string) func(string) string {
	base := map[string]string{
		EnvLogin:    exampleLogin,
		EnvPassword: examplePassword,
		EnvAPIURL:   "https://api.example.com/rest",
	}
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
	if c.Addr != "127.0.0.1:8084" || c.DBPath != "/data/ipeye-gateway.db" || c.SnapshotTTL != 30*time.Second ||
		c.LKInterval != 3*time.Second || c.LKMaxWait != 2*time.Minute || c.WriteTimeout != 5*time.Minute ||
		c.IdempotencyTTL != 24*time.Hour || c.MaxBodyBytes != 64<<10 || c.LKURL != DefaultLKURL || c.APIRate != 2 {
		t.Errorf("значения по умолчанию: %+v", c)
	}
	if c.Guard.Mode() != domain.WriteOff {
		t.Errorf("режим записи по умолчанию — off, получено %s", c.Guard.Mode())
	}
	if c.LKLogin != c.Login || c.LKPassword != c.Password {
		t.Error("учётная запись веб-ЛК по умолчанию — та же, что у API")
	}
}

func TestLoad_TestLogins(t *testing.T) {
	c, err := Load(env(map[string]string{EnvWriteMode: "test_logins", EnvTestLogins: "TEST_s10_9, TEST_s10_8,"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Guard.Mode() != domain.WriteTestLogins || !c.Guard.IsTestLogin("TEST_s10_8") || len(c.Guard.TestLogins()) != 2 {
		t.Errorf("защита: %s %v", c.Guard.Mode(), c.Guard.TestLogins())
	}
}

func TestLoad_Errors_NameParameterNotValue(t *testing.T) {
	cases := map[string]map[string]string{
		"no_login":            {EnvLogin: ""},
		"no_api_url":          {EnvAPIURL: ""},
		"bad_api_url":         {EnvAPIURL: "ftp://example"},
		"lk_login_only":       {EnvLKLogin: "TEST-other"},
		"bad_mode":            {EnvWriteMode: "live"},
		"test_logins_empty":   {EnvWriteMode: "test_logins"},
		"lk_interval_short":   {EnvLKInterval: "1s"},
		"bad_duration":        {EnvSnapshotTTL: "soon"},
		"negative_ttl":        {EnvSnapshotTTL: "-1s"},
		"idempotency_short":   {EnvIdempotencyTTL: "1h"},
		"write_timeout_short": {EnvWriteTimeout: "10s"},
		"bad_addr":            {EnvAddr: "8084"},
		"bad_level":           {EnvLogLevel: "trace"},
		"bad_rate":            {EnvAPIRate: "100"},
		"bad_body":            {EnvMaxBodyKB: "x"},
		"zero_wait":           {EnvLKMaxWait: "0s"},
		"zero_timeout":        {EnvRequestTimeout: "0s"},
	}
	for name, over := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(over))
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if !strings.Contains(err.Error(), Prefix+"_") {
				t.Errorf("ошибка не называет параметр: %v", err)
			}
			if strings.Contains(err.Error(), examplePassword) || strings.Contains(err.Error(), exampleLogin) {
				t.Errorf("в ошибке секрет: %v", err)
			}
		})
	}
}

func TestLoadDotEnv_DoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "# комментарий\nIPEYE_GW_TEST_DOTENV_A=from-file\nIPEYE_GW_TEST_DOTENV_B=\"quoted\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IPEYE_GW_TEST_DOTENV_A", "from-env")
	t.Setenv("IPEYE_GW_TEST_DOTENV_B", "")
	os.Unsetenv("IPEYE_GW_TEST_DOTENV_B")
	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("IPEYE_GW_TEST_DOTENV_A") != "from-env" || os.Getenv("IPEYE_GW_TEST_DOTENV_B") != "quoted" {
		t.Error("LoadDotEnv: окружение важнее файла, кавычки снимаются")
	}
	if err := LoadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Errorf("нет файла — не ошибка: %v", err)
	}
	bad := filepath.Join(dir, "bad.env")
	_ = os.WriteFile(bad, []byte("NOEQUALS\n"), 0o600)
	if err := LoadDotEnv(bad); err == nil {
		t.Error("строка без = — ошибка")
	}
}

func TestLoad_DeployRoleGuard(t *testing.T) {
	dir := t.TempDir()
	roleFile := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	missing := filepath.Join(dir, "missing")
	cases := []struct {
		name, roleFile, mode string
		wantErr              bool
		wantRole             deployrole.Role
	}{
		{"no_file_all_refused", missing, "all", true, ""},
		{"garbage_all_refused", roleFile("junk", "referenc"), "all", true, ""},
		{"reference_all_allowed", roleFile("ref", "reference"), "all", false, deployrole.RoleReference},
		{"production_all_allowed", roleFile("prod", "production\r\n"), "all", false, deployrole.RoleProduction},
		{"no_file_test_logins_allowed", missing, "test_logins", false, deployrole.RoleDev},
		{"no_file_off_allowed", missing, "off", false, deployrole.RoleDev},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := Load(env(map[string]string{EnvWriteMode: c.mode, EnvTestLogins: "test_s10_1",
				deployrole.EnvFile: c.roleFile}))
			if (err != nil) != c.wantErr {
				t.Fatalf("ошибка %v, ожидалась %t", err, c.wantErr)
			}
			if err == nil && cfg.DeployRole.Role != c.wantRole {
				t.Errorf("роль %s, ожидалась %s", cfg.DeployRole.Role, c.wantRole)
			}
		})
	}
}
