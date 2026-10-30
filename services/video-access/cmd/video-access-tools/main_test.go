package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ipeyeTitle = `Заполнение CRM-формы "Заявка на включение ежемесячной платы в ЕПД за постоянный доступ к архиву видеозаписей глубиной до 7-ми суток с камер, установленных на объектах, согласно перечню, через приложение IPEYE (видеопоток онлайн предоставляется бесплатно)"`

// cliGateway — шлюз с воронкой 7 и тремя сделками, как у CLI-проверок.
func cliGateway(t *testing.T) *fakeBitrixGW {
	g := newFakeBitrixGW(t)
	g.categories = []map[string]any{
		{"id": 0, "name": "Общая", "sort": 100, "is_default": true},
		{"id": 7, "name": "КЛЮЧИ, ВИДЕО, СПРАВКИ", "sort": 200, "is_default": false},
	}
	g.stages[7] = []map[string]any{
		{"stage_id": "C7:NEW", "name": "Новая заявка", "sort": 10, "semantics": "in_progress", "category_id": 7},
		{"stage_id": "C7:WON", "name": "Выполнено", "sort": 20, "semantics": "success", "category_id": 7},
	}
	field := func(code, typ, title string) map[string]any {
		return map[string]any{"code": code, "upper_name": strings.ToUpper(code), "type": typ, "title": title,
			"is_multiple": false, "is_required": false, "is_read_only": false}
	}
	g.fields = []map[string]any{
		field("id", "integer", "ID"), field("title", "string", "Название"), field("stageId", "crm_status", "Стадия сделки"),
		field("UF_CRM_CITY", "string", "Город/населенный пункт"), field("UF_CRM_HOUSE", "string", "№ дома"),
		field("UF_CRM_FLAT", "string", "№ квартиры"), field("UF_CRM_ACCOUNT", "string", "Лицевой счет в УК"),
	}
	g.deals = []fakeDeal{
		{ID: 103, Title: ipeyeTitle, CategoryID: 7, StageID: "C7:NEW", ContactIDs: []int64{45},
			Fields: map[string]any{"UF_CRM_CITY": "Химки", "UF_CRM_HOUSE": "5", "UF_CRM_FLAT": "12", "UF_CRM_ACCOUNT": ""}},
		{ID: 102, Title: `Заполнение CRM-формы «Заявка на изготовление ключа»`, CategoryID: 7, StageID: "C7:NEW"},
		{ID: 101, Title: "Заполнение CRM-формы «Заявка на включение ежемесячной платы ... через приложение IPEYE»",
			CategoryID: 7, StageID: "C7:WON"},
	}
	return g
}

func runCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	cliGateway(t).env(t)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("bitrix:\n  gateway_timeout: 10s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(append(args, "--config", cfgPath, "--env", ""), &stdout, &stderr)
	if strings.Contains(stdout.String()+stderr.String(), fakeGWToken) {
		t.Fatal("токен шлюза попал в вывод")
	}
	return stdout.String(), stderr.String(), code
}

func TestDiscover(t *testing.T) {
	out, errOut, code := runCLI(t, "discover")
	if code != 0 {
		t.Fatalf("код %d, stderr: %s", code, errOut)
	}
	for _, want := range []string{"КЛЮЧИ, ВИДЕО, СПРАВКИ", "<- выбрана", "C7:NEW", "Новая заявка", "Всего сделок в воронке: 3",
		"UF_CRM_FLAT", "№ квартиры", "Лицевой счет в УК"} {
		if !strings.Contains(out, want) {
			t.Errorf("в выводе нет %q:\n%s", want, out)
		}
	}
	if testing.Verbose() {
		t.Log("\n" + out)
	}
}

func TestUnknownCommand(t *testing.T) {
	if code := run([]string{"crm.deal.update"}, io.Discard, io.Discard); code != 2 {
		t.Fatalf("код %d, ожидался 2", code)
	}
}
