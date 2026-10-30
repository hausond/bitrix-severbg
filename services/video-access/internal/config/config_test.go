package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadDotEnvAndYAML(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	cfgPath := filepath.Join(dir, "config.yaml")
	secret := "https://example.bitrix24.ru/rest/1/secret123/"

	env := string(rune(0xFEFF)) + "# комментарий\nexport " + EnvWebhookURL + "=\"" + secret + "\"\nIPEYE_TEST_KEEP=from-file\n\n"
	if err := os.WriteFile(envPath, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	yml := "bitrix:\n  rate_limit_rps: 1.5\n  retry_max_delay: 10s\nrequests:\n  category_name: \"Видео\"\n"
	if err := os.WriteFile(cfgPath, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvWebhookURL, "")
	os.Unsetenv(EnvWebhookURL)
	t.Setenv("IPEYE_TEST_KEEP", "from-env")

	cfg, err := Load(cfgPath, envPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebhookURL != secret {
		t.Fatal("вебхук не прочитан из .env")
	}
	if os.Getenv("IPEYE_TEST_KEEP") != "from-env" {
		t.Fatal(".env не должен перезаписывать уже заданные переменные")
	}
	if cfg.Bitrix.RateLimitRPS != 1.5 || cfg.Bitrix.RetryMaxDelay != 10*time.Second || cfg.Requests.CategoryName != "Видео" {
		t.Fatalf("YAML разобран неверно: %+v", cfg)
	}
	if cfg.Bitrix.MaxAttempts != 6 {
		t.Fatalf("незаданные параметры должны остаться по умолчанию: %+v", cfg.Bitrix)
	}
}

func TestLoadWithoutConfigFileUsesDefaults(t *testing.T) {
	t.Setenv(EnvWebhookURL, "https://example.bitrix24.ru/rest/1/x/")
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Requests.CategoryName != "КЛЮЧИ, ВИДЕО, СПРАВКИ" || cfg.Bitrix.RateLimitRPS != 2 {
		t.Fatalf("ожидались значения по умолчанию: %+v", cfg)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", true); err == nil {
		t.Fatal("явно указанный, но отсутствующий конфиг — ошибка")
	}
}

func TestIPEYECredentialsAndDefaults(t *testing.T) {
	t.Setenv(EnvWebhookURL, "https://example.bitrix24.ru/rest/1/x/")
	t.Setenv(EnvIPEYELogin, "")
	t.Setenv(EnvIPEYEPassword, "")
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireIPEYE(); err == nil {
		t.Fatal("без учётных данных IPEYE — ошибка")
	}
	if cfg.IPEYE.UserCheckInterval != 2*time.Minute || cfg.IPEYE.RemindAfter != 24*time.Hour ||
		len(cfg.IPEYE.TestLogins) != 3 || cfg.IPEYE.TestLogins[0] != "test_s8_1" ||
		cfg.Service.LoginField != "UF_CRM_DEAL_1713849273576" {
		t.Fatalf("значения по умолчанию: %+v %+v", cfg.IPEYE, cfg.Service)
	}
	t.Setenv(EnvIPEYELogin, " uk-login ")
	t.Setenv(EnvIPEYEPassword, "secret-pass-1")
	cfg, err = Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil || cfg.RequireIPEYE() != nil || cfg.IPEYELogin != "uk-login" || cfg.IPEYEPassword != "secret-pass-1" {
		t.Fatalf("учётные данные: %v", err)
	}
	if strings.Contains(ErrNoIPEYE.Error(), "secret") {
		t.Fatal("значение в тексте ошибки")
	}
	cfg.IPEYE.UserCheckInterval = 0
	if cfg.Validate() == nil {
		t.Fatal("user_check_interval 0 — ошибка")
	}
}

func TestMissingWebhook(t *testing.T) {
	t.Setenv(EnvWebhookURL, "")
	_, err := Load("", "", false)
	if err == nil || !strings.Contains(err.Error(), EnvWebhookURL) {
		t.Fatalf("ожидалась ошибка про %s, получено %v", EnvWebhookURL, err)
	}
}

func TestDotEnvErrorDoesNotLeakValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("https://example.bitrix24.ru/rest/1/secret999/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := LoadDotEnv(path)
	if err == nil || strings.Contains(err.Error(), "secret999") {
		t.Fatalf("ошибка должна быть и не содержать значение: %v", err)
	}
}

func TestDocumentsDefaultsAndValidation(t *testing.T) {
	t.Setenv(EnvWebhookURL, "https://example.bitrix24.ru/rest/1/x/")
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Documents
	if d.OCRURL != "http://127.0.0.1:8010" || d.EGRNEngine != "tesseract" || d.NameMaxDistance != 2 ||
		d.PassportField != "UF_CRM_DEAL_1710909192664" || d.EGRNField != "UF_CRM_DEAL_1710908994638" || len(d.StreetFields) != 3 {
		t.Fatalf("значения по умолчанию: %+v", d)
	}
	if cfg.Bitrix.DownloadTimeout <= cfg.Bitrix.RequestTimeout || cfg.Bitrix.DownloadIdleTimeout <= 0 {
		t.Fatalf("таймауты скачивания: %+v", cfg.Bitrix)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("documents:\n  egrn_engine: easyocr\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "", true); err == nil || !strings.Contains(err.Error(), "egrn_engine") {
		t.Fatalf("неизвестный движок OCR должен отклоняться: %v", err)
	}
	if err := os.WriteFile(path, []byte("documents:\n  name_max_distance: -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "", true); err == nil {
		t.Fatal("отрицательный допуск должен отклоняться")
	}
}

func TestFormsAndReasonGroups(t *testing.T) {
	cfg := Default()
	if len(cfg.Service.Forms) != 2 || cfg.Service.Forms[1].ID != "video_fragment" || cfg.Service.DocumentsStage != "C5:UC_10SFAP" ||
		cfg.Service.ResidentEmailInterval != 24*time.Hour {
		t.Fatalf("формы по умолчанию: %+v", cfg.Service)
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	g := cfg.Service.ReasonGroups
	if !contains(g.Resident, "owner_mismatch") || !contains(g.Internal, "owner_uncertain") || !contains(g.Internal, "contact_mismatch") {
		t.Fatalf("группы причин: %+v", g)
	}

	dir := t.TempDir()
	write := func(yml string) error {
		p := filepath.Join(dir, "c.yaml")
		if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(EnvWebhookURL, "https://example.bitrix24.ru/rest/1/secret123/")
		_, err := Load(p, "", true)
		return err
	}
	// Старые ключи не принимаются молча.
	if err := write("service:\n  pass_stage: C5:WON\n"); err == nil || !strings.Contains(err.Error(), "service.forms") {
		t.Fatalf("pass_stage: %v", err)
	}
	if err := write("service:\n  forms:\n    - id: a\n      title_contains: [x]\n      service_name: s\n"); err == nil ||
		!strings.Contains(err.Error(), "pass_stage") {
		t.Fatalf("форма без стадии: %v", err)
	}
	if err := write("service:\n  forms:\n    - {id: a, title_contains: [x], service_name: s, pass_stage: P}\n" +
		"    - {id: a, title_contains: [y], service_name: s, pass_stage: P}\n"); err == nil || !strings.Contains(err.Error(), "повторяется") {
		t.Fatalf("повтор id: %v", err)
	}
	if err := write("service:\n  reason_groups:\n    resident: [egrn_missing]\n    internal: [egrn_missing]\n"); err == nil {
		t.Fatal("код в обеих группах должен быть ошибкой")
	}
	if err := write("service:\n  reason_groups:\n    resident: [egrn_missing]\n    internal: [contact_mismatch]\n"); err != nil {
		t.Fatal(err)
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func TestFormAccountRequired(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		f    Form
		want bool
	}{{Form{}, true}, {Form{RequireAccount: &yes}, true}, {Form{RequireAccount: &no}, false}} {
		if got := c.f.AccountRequired(); got != c.want {
			t.Errorf("%+v: AccountRequired = %v", c.f, got)
		}
	}
	if f := DefaultForms()[1]; f.ArchiveNotice == "" || DefaultForms()[0].ArchiveNotice != "" {
		t.Fatalf("archive_notice по умолчанию: %q", f.ArchiveNotice)
	}
}

func TestMailSenderValidation(t *testing.T) {
	cfg := Default()
	cfg.WebhookURL = "https://x.test/webhook"
	for _, ok := range []string{"", "box@example.test"} {
		cfg.Service.MailSender = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("mail_sender %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"no-at", "a@b@c", "Имя <a@b.test>", "a@b.test, c@d.test"} {
		cfg.Service.MailSender = bad
		if err := cfg.Validate(); err == nil {
			t.Errorf("mail_sender %q должен быть отклонён", bad)
		}
	}
}

func TestServiceMailFrom(t *testing.T) {
	s := Service{MailSender: "box@example.test", MailSenderName: "УК Пример"}
	if got := s.MailFrom(); got != "УК Пример <box@example.test>" {
		t.Errorf("MailFrom = %q", got)
	}
	if got := (Service{MailSender: "box@example.test"}).MailFrom(); got != "box@example.test" {
		t.Errorf("без имени: %q", got)
	}
	if got := (Service{MailSenderName: "УК"}).MailFrom(); got != "" {
		t.Errorf("без адреса: %q", got)
	}
}

func TestRequireBitrix(t *testing.T) {
	c := Config{}
	if err := c.RequireBitrix(BitrixDirect); !errors.Is(err, ErrNoWebhook) {
		t.Errorf("direct без вебхука: %v", err)
	}
	if err := c.RequireBitrix(BitrixGateway); !errors.Is(err, ErrNoGateway) {
		t.Errorf("gateway без адреса и токена: %v", err)
	}
	if err := c.RequireBitrix("both"); err == nil {
		t.Error("неизвестный источник — ожидалась ошибка")
	}
	c.GatewayURL, c.GatewayToken = "http://127.0.0.1:8083", "example-token-video-0001"
	if err := c.RequireBitrix(BitrixGateway); err != nil {
		t.Errorf("gateway с адресом и токеном: %v", err)
	}
	if err := c.RequireBitrix(BitrixDirect); !errors.Is(err, ErrNoWebhook) {
		t.Errorf("direct требует вебхук и при заданном шлюзе: %v", err)
	}
}

func TestRequireIPEYEMode(t *testing.T) {
	c := Config{}
	if err := c.RequireIPEYEMode(IPEYEDirect); !errors.Is(err, ErrNoIPEYE) {
		t.Errorf("direct без учётной записи ЛК: %v", err)
	}
	if err := c.RequireIPEYEMode(IPEYEGateway); !errors.Is(err, ErrNoIPEYEGateway) {
		t.Errorf("gateway без адреса и токена: %v", err)
	}
	if err := c.RequireIPEYEMode("both"); err == nil {
		t.Error("неизвестный источник — ожидалась ошибка")
	}
	c.IPEYEGatewayURL, c.IPEYEGatewayToken = "http://127.0.0.1:8084", "example-token-ipeye-0001"
	if err := c.RequireIPEYEMode(IPEYEGateway); err != nil {
		t.Errorf("gateway с адресом и токеном: %v", err)
	}
	if err := c.RequireIPEYEMode(IPEYEDirect); !errors.Is(err, ErrNoIPEYE) {
		t.Errorf("direct требует учётную запись ЛК и при заданном шлюзе: %v", err)
	}
	d := Default()
	if d.IPEYE.Mode != IPEYEDirect || d.IPEYE.GatewayTimeout <= 0 {
		t.Errorf("по умолчанию ipeye.mode — direct: %q", d.IPEYE.Mode)
	}
	d.IPEYE.Mode = "both"
	if err := d.validate(); err == nil {
		t.Error("неверный ipeye.mode — ожидалась ошибка")
	}
}

func TestRequireOCRMode(t *testing.T) {
	c := Default()
	if c.Documents.OCRMode != OCRLegacy {
		t.Errorf("по умолчанию documents.ocr_mode — legacy: %q", c.Documents.OCRMode)
	}
	if err := c.RequireOCRMode(OCRLegacy); err != nil {
		t.Errorf("legacy не требует окружения: %v", err)
	}
	if err := c.RequireOCRMode(OCRDocuments); !errors.Is(err, ErrNoDocuments) {
		t.Errorf("documents без адреса и токена: %v", err)
	}
	if err := c.RequireOCRMode("both"); err == nil {
		t.Error("неизвестный путь — ожидалась ошибка")
	}
	c.DocumentsURL, c.DocumentsToken = "http://127.0.0.1:8010", "example-token-documents-0001"
	if err := c.RequireOCRMode(OCRDocuments); err != nil {
		t.Errorf("documents с адресом и токеном: %v", err)
	}
	c.Documents.EGRNFallbackEngine = "paddle"
	err := c.RequireOCRMode(OCRDocuments)
	if err == nil || !strings.Contains(err.Error(), EnvDocumentsPaddleURL) || strings.Contains(err.Error(), "example-token") {
		t.Errorf("запасной paddle без адреса экземпляра: %v", err)
	}
	c.DocumentsPaddleURL = "http://127.0.0.1:8011"
	if err := c.RequireOCRMode(OCRDocuments); err != nil {
		t.Errorf("запасной paddle с адресом: %v", err)
	}
	c.Documents.OCRMode = "both"
	if err := c.validate(); err == nil {
		t.Error("неверный documents.ocr_mode — ожидалась ошибка")
	}
}

func TestLoad_DocumentsEnv(t *testing.T) {
	t.Setenv(EnvDocumentsURL, " http://127.0.0.1:8010 ")
	t.Setenv(EnvDocumentsPaddleURL, "http://127.0.0.1:8011")
	t.Setenv(EnvDocumentsToken, " example-token-documents-0001 ")
	t.Setenv(EnvWebhookURL, "https://example.bitrix24.ru/rest/1/example/")
	c, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), filepath.Join(t.TempDir(), "нет.env"), false)
	if err != nil {
		t.Fatal(err)
	}
	if c.DocumentsURL != "http://127.0.0.1:8010" || c.DocumentsPaddleURL != "http://127.0.0.1:8011" ||
		c.DocumentsToken != "example-token-documents-0001" {
		t.Errorf("переменные documents: %q %q", c.DocumentsURL, c.DocumentsPaddleURL)
	}
}
