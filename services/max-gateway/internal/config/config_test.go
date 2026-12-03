package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Все значения в тестах выдуманы; в примерах нет реальных секретов.

const (
	testBotToken = "TEST10_kv9001.bot-token-example"
	testPanelTO  = "TEST10_kv9001.panel-token-example"
)

// envFrom создаёт getenv по карте; незаданные ключи — пустые строки.
func envFrom(over map[string]string) func(string) string {
	base := map[string]string{
		EnvPanelToken: testPanelTO,
	}
	for k, v := range over {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestLoad_Defaults(t *testing.T) {
	c, err := Load(envFrom(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Addr != "127.0.0.1:8085" {
		t.Errorf("Addr = %q, ожидалось 127.0.0.1:8085", c.Addr)
	}
	if c.APIURL != "https://platform-api2.max.ru" {
		t.Errorf("APIURL = %q, ожидалось https://platform-api2.max.ru", c.APIURL)
	}
	if c.DownAfter != 20*time.Minute || c.ConfirmOK != 2 {
		t.Errorf("пороги = {%v %d}, ожидалось {20m 2}", c.DownAfter, c.ConfirmOK)
	}
	if c.Interval != 60*time.Second {
		t.Errorf("Interval = %v, ожидалось 60s", c.Interval)
	}
	if c.PanelURL != DefaultPanelURL || c.LogLevel != "info" {
		t.Errorf("PanelURL=%q LogLevel=%q", c.PanelURL, c.LogLevel)
	}
	if c.AlertsEnabled {
		t.Error("оповещения по умолчанию выключены")
	}
	if c.SendInterval != 500*time.Millisecond || c.SendRetries != 2 {
		t.Errorf("троттлинг = {%v %d}, ожидалось {500ms 2}", c.SendInterval, c.SendRetries)
	}
	if !c.Discovery {
		t.Error("автопоиск камер по умолчанию включён")
	}
	if c.RedlineURL != "" || c.PCAdminURL != "" || c.IPEYEURL != "" {
		t.Errorf("источники камер без адресов пусты: %q %q %q", c.RedlineURL, c.PCAdminURL, c.IPEYEURL)
	}
}

// Оповещения включены — нужны и токен бота, и id чата.
func TestLoad_AlertsConsistency(t *testing.T) {
	cases := map[string]struct {
		over map[string]string
		ok   bool
	}{
		"enabled_no_token": {map[string]string{EnvAlerts: "true"}, false},
		"enabled_no_chat":  {map[string]string{EnvAlerts: "true", EnvBotToken: testBotToken}, false},
		"enabled_ok":       {map[string]string{EnvAlerts: "true", EnvBotToken: testBotToken, EnvChatID: "123456789"}, true},
		"disabled_no_bot":  {map[string]string{EnvAlerts: "false"}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load(envFrom(c.over))
			if (err == nil) != c.ok {
				t.Fatalf("ошибка %v, ожидался успех=%t", err, c.ok)
			}
			if c.ok && !cfg.AlertsEnabled && c.over[EnvAlerts] == "true" {
				t.Error("AlertsEnabled должен быть включён")
			}
		})
	}
}

// Неверные значения дают ошибку, называющую параметр, но не секрет.
func TestLoad_Errors(t *testing.T) {
	cases := map[string]map[string]string{
		"bad_interval":    {EnvInterval: "soon"},
		"short_interval":  {EnvInterval: "500ms"},
		"down_after_0":    {EnvDownAfter: "0s"},
		"down_after_big":  {EnvDownAfter: "48h"},
		"confirm_ok_101":  {EnvConfirmOK: "101"},
		"down_after_nan":  {EnvDownAfter: "x"},
		"bad_addr":        {EnvAddr: "8085"},
		"bad_log_level":   {EnvLogLevel: "trace"},
		"bad_api_url":     {EnvAPIURL: "ftp://example"},
		"bad_panel_url":   {EnvPanelURL: "not-a-url"},
		"bad_chat_id":     {EnvChatID: "abc"},
		"bad_body_kb":     {EnvMaxBodyKB: "0"},
		"bad_check_to":    {EnvCheckTO: "0s"},
		"bad_send_int":    {EnvSendInterval: "soon"},
		"short_send_int":  {EnvSendInterval: "50ms"},
		"long_send_int":   {EnvSendInterval: "20s"},
		"send_retries_hi": {EnvSendRetries: "11"},
		"send_retries_lo": {EnvSendRetries: "-1"},
	}
	for name, over := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(envFrom(over))
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if !strings.Contains(err.Error(), Prefix+"_") {
				t.Errorf("ошибка не называет параметр: %v", err)
			}
			if strings.Contains(err.Error(), testBotToken) || strings.Contains(err.Error(), testPanelTO) {
				t.Errorf("в ошибке секрет: %v", err)
			}
		})
	}
}

// Панель можно задать файлом вместо URL: PanelURL не проверяется.
func TestLoad_PanelFileInsteadOfURL(t *testing.T) {
	c, err := Load(envFrom(map[string]string{
		EnvPanelFile: "C:\\test-panels.json",
		EnvPanelURL:  "not-a-url", // игнорируется при заданном файле
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.PanelFile == "" {
		t.Error("PanelFile должен быть задан")
	}
}

func TestLoadDotEnv_DoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "# комментарий\nMAX_GW_TEST_DOTENV_A=from-file\nMAX_GW_TEST_DOTENV_B=\"quoted\"\n\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAX_GW_TEST_DOTENV_A", "from-env")
	os.Unsetenv("MAX_GW_TEST_DOTENV_B")

	if err := LoadDotEnv(path); err != nil {
		t.Fatalf("LoadDotEnv: %v", err)
	}
	if got := os.Getenv("MAX_GW_TEST_DOTENV_A"); got != "from-env" {
		t.Errorf("окружение важнее файла: %q", got)
	}
	if got := os.Getenv("MAX_GW_TEST_DOTENV_B"); got != "quoted" {
		t.Errorf("кавычки должны сниматься: %q", got)
	}
	t.Cleanup(func() { os.Unsetenv("MAX_GW_TEST_DOTENV_B") })

	// Нет файла — не ошибка.
	if err := LoadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Errorf("нет файла — не ошибка: %v", err)
	}

	// Строка без «=» — ошибка.
	bad := filepath.Join(dir, "bad.env")
	if err := os.WriteFile(bad, []byte("NOEQUALS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadDotEnv(bad); err == nil {
		t.Error("строка без = — ожидалась ошибка")
	}
}
