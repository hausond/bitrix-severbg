package config

import (
	"bitrix-auto/services/video-access/internal/domain/houses"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// unsetEnv убирает переменные сервиса на время теста.
func unsetEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{EnvBitrixGatewayURL, EnvBitrixGatewayToken, EnvIPEYEGatewayURL, EnvIPEYEGatewayToken,
		EnvDocumentsURL, EnvDocumentsPaddleURL, EnvDocumentsToken, EnvDBPath, EnvHTTPAddr} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func TestLoadDotEnvAndYAML(t *testing.T) {
	unsetEnv(t)
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	cfgPath := filepath.Join(dir, "config.yaml")
	token := "example-token-video-0001"

	env := string(rune(0xFEFF)) + "# комментарий\nexport " + EnvBitrixGatewayToken + "=\"" + token + "\"\n" +
		EnvBitrixGatewayURL + "=http://127.0.0.1:8083\nIPEYE_TEST_KEEP=from-file\n\n"
	if err := os.WriteFile(envPath, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	yml := "bitrix:\n  gateway_timeout: 90s\nrequests:\n  category_name: \"Видео\"\n"
	if err := os.WriteFile(cfgPath, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IPEYE_TEST_KEEP", "from-env")

	cfg, err := Load(cfgPath, envPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BitrixGatewayToken != token || cfg.BitrixGatewayURL != "http://127.0.0.1:8083" || cfg.RequireBitrix() != nil {
		t.Fatal("адрес и токен шлюза не прочитаны из .env")
	}
	if os.Getenv("IPEYE_TEST_KEEP") != "from-env" {
		t.Fatal(".env не должен перезаписывать уже заданные переменные")
	}
	if cfg.Bitrix.GatewayTimeout != 90*time.Second || cfg.Requests.CategoryName != "Видео" {
		t.Fatalf("YAML разобран неверно: %+v", cfg)
	}
	if cfg.Bitrix.DownloadTimeout != 15*time.Minute {
		t.Fatalf("незаданные параметры должны остаться по умолчанию: %+v", cfg.Bitrix)
	}
}

func TestLoadWithoutConfigFileUsesDefaults(t *testing.T) {
	unsetEnv(t)
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Requests.CategoryName != "КЛЮЧИ, ВИДЕО, СПРАВКИ" || cfg.Service.DBPath != "data/ipeye-access.db" ||
		cfg.Service.HTTPAddr != "127.0.0.1:8082" {
		t.Fatalf("ожидались значения по умолчанию: %+v", cfg)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", true); err == nil {
		t.Fatal("явно указанный, но отсутствующий конфиг — ошибка")
	}
}

func TestIPEYEDefaults(t *testing.T) {
	unsetEnv(t)
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IPEYE.UserCheckInterval != 2*time.Minute || cfg.IPEYE.RemindAfter != 24*time.Hour ||
		len(cfg.IPEYE.TestLogins) != 3 || cfg.IPEYE.TestLogins[0] != "test_s8_1" ||
		cfg.Service.LoginField != "UF_CRM_DEAL_1713849273576" || cfg.IPEYE.GatewayTimeout != 6*time.Minute {
		t.Fatalf("значения по умолчанию: %+v %+v", cfg.IPEYE, cfg.Service)
	}
	cfg.IPEYE.UserCheckInterval = 0
	if cfg.Validate() == nil {
		t.Fatal("user_check_interval 0 — ошибка")
	}
}

func TestLoadWithoutServicesEnv(t *testing.T) {
	unsetEnv(t)
	cfg, err := Load("", "", false)
	if err != nil {
		t.Fatalf("конфиг без адресов сервисов загружается (их требуют команды): %v", err)
	}
	for _, c := range []struct {
		err  error
		want error
	}{{cfg.RequireBitrix(), ErrNoBitrixGateway}, {cfg.RequireIPEYE(), ErrNoIPEYEGateway}, {cfg.RequireDocuments(), ErrNoDocuments}} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("ожидалась %v, получено %v", c.want, c.err)
		}
	}
}

func TestLoadDBPathAndHTTPAddrFromEnv(t *testing.T) {
	unsetEnv(t)
	t.Setenv(EnvDBPath, " /data/ipeye-access.db ")
	t.Setenv(EnvHTTPAddr, "127.0.0.1:8082")
	cfg, err := Load("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Service.DBPath != "/data/ipeye-access.db" || cfg.Service.HTTPAddr != "127.0.0.1:8082" {
		t.Fatalf("переопределения из окружения: %q %q", cfg.Service.DBPath, cfg.Service.HTTPAddr)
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
	unsetEnv(t)
	cfg, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Documents
	if d.EGRNEngine != "tesseract" || d.NameMaxDistance != 2 ||
		d.PassportField != "UF_CRM_DEAL_1710909192664" || d.EGRNField != "UF_CRM_DEAL_1710908994638" || len(d.StreetFields) != 3 {
		t.Fatalf("значения по умолчанию: %+v", d)
	}
	if cfg.Bitrix.DownloadTimeout <= cfg.Bitrix.GatewayTimeout {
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

func TestRequireServices(t *testing.T) {
	c := Default()
	c.BitrixGatewayURL, c.BitrixGatewayToken = "http://127.0.0.1:8083", "example-token-video-0001"
	c.IPEYEGatewayURL, c.IPEYEGatewayToken = "http://127.0.0.1:8084", "example-token-ipeye-0001"
	if c.RequireBitrix() != nil || c.RequireIPEYE() != nil {
		t.Error("шлюзы с адресом и токеном")
	}
	c.BitrixGatewayToken = ""
	if err := c.RequireBitrix(); !errors.Is(err, ErrNoBitrixGateway) || strings.Contains(err.Error(), "example-token") {
		t.Errorf("без токена bitrix-gateway: %v", err)
	}
	if err := c.RequireDocuments(); !errors.Is(err, ErrNoDocuments) {
		t.Errorf("documents без адреса и токена: %v", err)
	}
	c.DocumentsURL, c.DocumentsToken = "http://127.0.0.1:8010", "example-token-documents-0001"
	if err := c.RequireDocuments(); err != nil {
		t.Errorf("documents с адресом и токеном: %v", err)
	}
	c.Documents.EGRNFallbackEngine = "paddle"
	err := c.RequireDocuments()
	if err == nil || !strings.Contains(err.Error(), EnvDocumentsPaddleURL) || strings.Contains(err.Error(), "example-token") {
		t.Errorf("запасной paddle без адреса экземпляра: %v", err)
	}
	c.DocumentsPaddleURL = "http://127.0.0.1:8011"
	if err := c.RequireDocuments(); err != nil {
		t.Errorf("запасной paddle с адресом: %v", err)
	}
}

func TestLoad_DocumentsEnv(t *testing.T) {
	unsetEnv(t)
	t.Setenv(EnvDocumentsURL, " http://127.0.0.1:8010 ")
	t.Setenv(EnvDocumentsPaddleURL, "http://127.0.0.1:8011")
	t.Setenv(EnvDocumentsToken, " example-token-documents-0001 ")
	c, err := Load(filepath.Join(t.TempDir(), "нет.yaml"), filepath.Join(t.TempDir(), "нет.env"), false)
	if err != nil {
		t.Fatal(err)
	}
	if c.DocumentsURL != "http://127.0.0.1:8010" || c.DocumentsPaddleURL != "http://127.0.0.1:8011" ||
		c.DocumentsToken != "example-token-documents-0001" {
		t.Errorf("переменные documents: %q %q", c.DocumentsURL, c.DocumentsPaddleURL)
	}
}

func TestHousesAndTemplatesFiles(t *testing.T) {
	dir := t.TempDir()
	if d, err := LoadHousesOrEmpty(filepath.Join(dir, "нет.yaml")); err != nil || len(d.Houses) != 0 {
		t.Fatalf("нет файла — пустой справочник: %v %v", d, err)
	}
	if _, err := LoadHouses(filepath.Join(dir, "нет.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LoadHouses без файла: %v", err)
	}
	path := filepath.Join(dir, "sub", "houses.yaml")
	hs := []houses.House{{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "5"}}
	if err := SaveHouses(path, hs, []string{"Тестоград, ул. Учебная, д. 99"}); err != nil {
		t.Fatal(err)
	}
	d, err := LoadHouses(path)
	if err != nil || len(d.Houses) != 1 || d.Houses[0].ID != "h0001" {
		t.Fatalf("после записи: %v %v", d, err)
	}
	if _, err := LoadTemplates(filepath.Join("..", "..", "templates")); err != nil {
		t.Fatalf("шаблоны сервиса: %v", err)
	}
}
