package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
)

const examplePolicy = `test_category_id: 5
callers:
  video-access:
    endpoints: [listDeals, sendDealEmail]
    categories: [5]
    target_stages: ["C5:UC_10SFAP"]
    write_mode: "off"
    email: {sender: sender@example.com, sender_name: УК Пример, responsible_id: 89}
`

func writePolicy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoad_Defaults(t *testing.T) {
	c, err := Load(envOf(map[string]string{
		EnvWebhookURL: "https://example.bitrix24.ru/rest/1/exampletoken0001/",
		EnvPolicyFile: writePolicy(t, examplePolicy),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Rate != 1 || c.Addr != "127.0.0.1:8083" || c.IdempotencyTTL != 24*time.Hour || c.TestObjects {
		t.Errorf("значения по умолчанию: %+v", c)
	}
	p := c.Policies.ByCaller["video-access"]
	if p.WriteMode() != domain.WriteOff || c.Policies.TestCategoryID != 5 {
		t.Errorf("политика: режим %s, тестовая воронка %d", p.WriteMode(), c.Policies.TestCategoryID)
	}
}

func TestLoad_Errors(t *testing.T) {
	policy := writePolicy(t, examplePolicy)
	base := map[string]string{EnvWebhookURL: "https://example.bitrix24.ru/rest/1/exampletoken0001/", EnvPolicyFile: policy}
	for _, tc := range []struct {
		name, key, value string
	}{
		{"no_webhook", EnvWebhookURL, ""},
		{"rate_zero", EnvRate, "0"},
		{"rate_too_high", EnvRate, "3"},
		{"rate_not_number", EnvRate, "fast"},
		{"short_ttl", EnvIdempotencyTTL, "1h"},
		{"bad_wait", EnvRateMaxWait, "soon"},
		{"bad_addr", EnvAddr, "8083"},
		{"bad_test_objects", EnvTestObjects, "yes"},
		{"bad_log_level", EnvLogLevel, "loud"},
		{"bad_file_mb", EnvMaxFileMB, "x"},
		{"no_policy_file", EnvPolicyFile, filepath.Join(t.TempDir(), "missing.yaml")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := map[string]string{}
			for k, v := range base {
				m[k] = v
			}
			m[tc.key] = tc.value
			_, err := Load(envOf(m))
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if strings.Contains(err.Error(), "exampletoken0001") {
				t.Errorf("значение вебхука в ошибке: %v", err)
			}
		})
	}
}

func TestLoadPolicies_Errors(t *testing.T) {
	for name, body := range map[string]string{
		"unknown_key":      examplePolicy + "    writemode: all\n",
		"no_test_category": strings.Replace(examplePolicy, "test_category_id: 5\n", "", 1),
		"no_callers":       "test_category_id: 5\n",
		"bad_mode":         strings.Replace(examplePolicy, `write_mode: "off"`, `write_mode: "maybe"`, 1),
		"bad_deal_ids":     examplePolicy + "    deal_ids: [9001, 0]\n",
		"deal_ids_strings": examplePolicy + "    deal_ids: [abc]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadPolicies(writePolicy(t, body)); err == nil {
				t.Fatal("ожидалась ошибка")
			}
		})
	}
}

func TestLoadPolicies_DealIDs(t *testing.T) {
	p, err := LoadPolicies(writePolicy(t, examplePolicy+"    deal_ids: [9001, 9002]\n"))
	if err != nil {
		t.Fatal(err)
	}
	v := p.ByCaller["video-access"]
	if v.AllowDeal(9001) != nil || v.AllowDeal(9003) == nil {
		t.Errorf("deal_ids не применён: 9001 → %v, 9003 → %v", v.AllowDeal(9001), v.AllowDeal(9003))
	}
}

func TestLoadPolicies_ReadCategories(t *testing.T) {
	p, err := LoadPolicies(writePolicy(t, examplePolicy+"    read_categories: [0, 1]\n"))
	if err != nil {
		t.Fatal(err)
	}
	v := p.ByCaller["video-access"]
	if v.AllowReadCategory(1) != nil || v.AllowReadCategory(3) == nil {
		t.Errorf("read_categories не применён: 1 → %v, 3 → %v", v.AllowReadCategory(1), v.AllowReadCategory(3))
	}
	if v.AllowCategory(1) == nil {
		t.Error("read_categories не должен разрешать запись")
	}
}

func TestLoadPolicies_ExampleFile(t *testing.T) {
	p, err := LoadPolicies(filepath.Join("..", "..", "policy.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, caller := range []string{"video-access", "parking", "panel"} {
		if p.ByCaller[caller].WriteMode() != domain.WriteOff {
			t.Errorf("%s: в примере запись должна быть выключена", caller)
		}
	}
	for _, op := range []domain.Operation{domain.OpListCategories, domain.OpListDeals, domain.OpGetDeal,
		domain.OpGetContact, domain.OpListDealProductRows, domain.OpDownloadDealFile, domain.OpUpdateDealStage,
		domain.OpSendDealEmail} {
		if err := p.ByCaller["panel"].AllowOperation(op); err != nil {
			t.Errorf("panel: эндпоинт %s: %v", op, err)
		}
	}
	for _, st := range []string{"C7:WON", "C3:WON"} {
		if err := p.ByCaller["panel"].AllowTargetStage(st); err != nil {
			t.Errorf("panel: целевая стадия %s: %v", st, err)
		}
	}
	for _, id := range []int64{3, 7} {
		if err := p.ByCaller["panel"].AllowCategory(id); err != nil {
			t.Errorf("panel: воронка домофонии %d: %v", id, err)
		}
	}
	if err := p.ByCaller["panel"].AllowCategory(5); err == nil {
		t.Error("panel: запись разрешена только в воронки домофонии 3 и 7")
	}
	parking := p.ByCaller["parking"]
	if err := parking.AllowOperation(domain.OpUpdateDealStage); err != nil {
		t.Errorf("parking: перевод стадии: %v", err)
	}
	if err := parking.AllowTargetStage("C1:WON"); err != nil {
		t.Errorf("parking: целевая стадия C1:WON: %v", err)
	}
	if err := parking.AllowDeal(1); err != nil {
		t.Errorf("parking: в примере deal_ids не задан: %v", err)
	}
	for _, id := range []int64{0, 1, 3, 5, 7} {
		if err := parking.AllowReadCategory(id); err != nil {
			t.Errorf("parking: чтение воронки %d (статистика продаж): %v", id, err)
		}
	}
	if err := parking.AllowCategory(5); err == nil {
		t.Error("parking: запись разрешена только в воронку 1")
	}
}

func TestLoadDotEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	body := "# комментарий\nBITRIX_GW_TEST_DOTENV_A=1\nBITRIX_GW_TEST_DOTENV_B=\"2\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BITRIX_GW_TEST_DOTENV_B", "from-env")
	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Unsetenv("BITRIX_GW_TEST_DOTENV_A") })
	if os.Getenv("BITRIX_GW_TEST_DOTENV_A") != "1" || os.Getenv("BITRIX_GW_TEST_DOTENV_B") != "from-env" {
		t.Error("окружение должно быть важнее .env")
	}
	if err := LoadDotEnv(filepath.Join(t.TempDir(), "none")); err != nil {
		t.Errorf("нет файла — не ошибка: %v", err)
	}
	if err := os.WriteFile(path, []byte("NOEQUALS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadDotEnv(path); err == nil {
		t.Error("строка без = — ожидалась ошибка")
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
	allPolicy := writePolicy(t, strings.Replace(examplePolicy, `write_mode: "off"`, `write_mode: "all"`, 1))
	testPolicy := writePolicy(t, strings.Replace(examplePolicy, `write_mode: "off"`, `write_mode: "test_objects"`, 1))
	cases := []struct {
		name     string
		roleFile string
		policy   string
		wantErr  bool
		wantRole deployrole.Role
	}{
		{"no_file_all_refused", filepath.Join(dir, "missing"), allPolicy, true, ""},
		{"garbage_all_refused", roleFile("junk", "prod"), allPolicy, true, ""},
		{"reference_all_allowed", roleFile("ref", "reference\n"), allPolicy, false, deployrole.RoleReference},
		{"production_all_allowed", roleFile("prod", "production"), allPolicy, false, deployrole.RoleProduction},
		{"no_file_test_objects_allowed", filepath.Join(dir, "missing"), testPolicy, false, deployrole.RoleDev},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := Load(envOf(map[string]string{
				EnvWebhookURL:      "https://example.bitrix24.ru/rest/1/exampletoken0001/",
				EnvPolicyFile:      c.policy,
				deployrole.EnvFile: c.roleFile,
			}))
			if (err != nil) != c.wantErr {
				t.Fatalf("ошибка %v, ожидалась %t", err, c.wantErr)
			}
			if err == nil && cfg.DeployRole.Role != c.wantRole {
				t.Errorf("роль %s, ожидалась %s", cfg.DeployRole.Role, c.wantRole)
			}
		})
	}
}

func TestLoad_TestSourceDeals(t *testing.T) {
	base := map[string]string{
		EnvWebhookURL: "https://example.bitrix24.ru/rest/1/exampletoken0001/",
		EnvPolicyFile: writePolicy(t, examplePolicy), deployrole.EnvFile: filepath.Join(t.TempDir(), "missing"),
	}
	base[EnvTestSources] = " 9001, 9003 ,"
	c, err := Load(envOf(base))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TestSourceDeals) != 2 || !c.TestSourceDeals[9001] || !c.TestSourceDeals[9003] {
		t.Errorf("сделки-источники: %v", c.TestSourceDeals)
	}
	for _, bad := range []string{"9001;9003", "-5", "abc"} {
		base[EnvTestSources] = bad
		if _, err := Load(envOf(base)); err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
		}
	}
}
