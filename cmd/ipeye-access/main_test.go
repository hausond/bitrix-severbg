package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ipeye-access/internal/config"
)

const ipeyeTitle = `Заполнение CRM-формы "Заявка на включение ежемесячной платы в ЕПД за постоянный доступ к архиву видеозаписей глубиной до 7-ми суток с камер, установленных на объектах, согласно перечню, через приложение IPEYE (видеопоток онлайн предоставляется бесплатно)"`

// fakePortal отвечает как облачный Битрикс24 на методы, которые использует CLI.
func fakePortal(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var methods []string

	deals := []map[string]any{
		{"id": 103, "title": ipeyeTitle, "categoryId": 7, "stageId": "C7:NEW", "assignedById": 17,
			"opportunity": 0, "currencyId": "RUB", "createdTime": "2026-10-19T10:15:00+03:00",
			"contactIds": []int{45}, "UF_CRM_CITY": "Химки", "UF_CRM_HOUSE": "5", "UF_CRM_FLAT": "12", "UF_CRM_ACCOUNT": ""},
		{"id": 102, "title": `Заполнение CRM-формы «Заявка на изготовление ключа»`, "categoryId": 7, "stageId": "C7:NEW"},
		{"id": 101, "title": "Заполнение CRM-формы «Заявка на включение ежемесячной платы ... через приложение IPEYE»", "categoryId": 7, "stageId": "C7:WON",
			"assignedById": 17, "createdTime": "2026-10-01T09:00:00+03:00", "contactIds": []int{}},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimSuffix(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], ".json")
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		var params map[string]any
		_ = json.NewDecoder(r.Body).Decode(&params)

		var body any
		switch method {
		case "crm.category.list":
			body = map[string]any{"result": map[string]any{"categories": []any{
				map[string]any{"id": 0, "name": "Общая", "sort": 100, "isDefault": "Y"},
				map[string]any{"id": 7, "name": "КЛЮЧИ, ВИДЕО, СПРАВКИ", "sort": 200, "isDefault": "N"},
			}}, "total": 2}
		case "crm.status.list":
			body = map[string]any{"result": []any{
				map[string]any{"STATUS_ID": "C7:NEW", "NAME": "Новая заявка", "SORT": "10", "CATEGORY_ID": "7"},
				map[string]any{"STATUS_ID": "C7:WON", "NAME": "Выполнено", "SORT": "20", "CATEGORY_ID": "7", "SEMANTICS": "S"},
			}, "total": 2}
		case "crm.item.fields":
			body = map[string]any{"result": map[string]any{"fields": map[string]any{
				"id":             map[string]any{"type": "integer", "title": "ID", "upperName": "ID"},
				"title":          map[string]any{"type": "string", "title": "Название", "upperName": "TITLE"},
				"stageId":        map[string]any{"type": "crm_status", "title": "Стадия сделки", "upperName": "STAGE_ID", "statusType": "DEAL_STAGE"},
				"UF_CRM_CITY":    map[string]any{"type": "string", "title": "Город/населенный пункт", "upperName": "UF_CRM_CITY"},
				"UF_CRM_HOUSE":   map[string]any{"type": "string", "title": "№ дома", "upperName": "UF_CRM_HOUSE"},
				"UF_CRM_FLAT":    map[string]any{"type": "string", "title": "№ квартиры", "upperName": "UF_CRM_FLAT"},
				"UF_CRM_ACCOUNT": map[string]any{"type": "string", "title": "Лицевой счет в УК", "upperName": "UF_CRM_ACCOUNT"},
			}}}
		case "crm.item.list":
			filter, _ := params["filter"].(map[string]any)
			var rows []any
			// Как реальный портал: useOriginalUfNames=Y с явным select даёт пустые строки.
			if sel, _ := params["select"].([]any); params["useOriginalUfNames"] == "Y" && !(len(sel) == 1 && sel[0] == "*") {
				body = map[string]any{"result": map[string]any{"items": []any{[]any{}, []any{}}}, "total": 2}
				break
			}
			for _, d := range deals {
				if st, ok := filter["stageId"]; ok && d["stageId"] != st {
					continue
				}
				if ids, ok := filter["@id"].([]any); ok {
					found := false
					for _, id := range ids {
						if int(id.(float64)) == d["id"] {
							found = true
						}
					}
					if !found {
						continue
					}
				}
				rows = append(rows, d)
			}
			body = map[string]any{"result": map[string]any{"items": rows}, "total": len(rows)}
		case "crm.contact.get":
			body = map[string]any{"result": map[string]any{"ID": "45", "NAME": "Иван", "LAST_NAME": "Иванов",
				"EMAIL": []any{map[string]any{"VALUE": "ivanov@example.com", "VALUE_TYPE": "WORK"}},
				"PHONE": []any{map[string]any{"VALUE": "+79001234567", "VALUE_TYPE": "MOBILE"}}}}
		case "user.get":
			w.WriteHeader(http.StatusUnauthorized)
			body = map[string]any{"error": "insufficient_scope", "error_description": "The request requires higher privileges"}
		default:
			t.Errorf("неожиданный метод %s", method)
			w.WriteHeader(http.StatusBadRequest)
			body = map[string]any{"error": "ERROR_METHOD_NOT_FOUND"}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), methods...)
	}
}

func runCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	srv, _ := fakePortal(t)
	t.Setenv(config.EnvWebhookURL, srv.URL+"/rest/1/clisecret42/")
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("bitrix:\n  rate_limit_rps: 1000\n  rate_limit_burst: 100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(append(args, "--config", cfgPath, "--env", ""), &stdout, &stderr)
	if strings.Contains(stdout.String()+stderr.String(), "clisecret42") {
		t.Fatal("секрет вебхука попал в вывод")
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

func TestRequests(t *testing.T) {
	out, errOut, code := runCLI(t, "requests", "--title-contains", "ipeye", "--limit", "10")
	if code != 0 {
		t.Fatalf("код %d, stderr: %s", code, errOut)
	}
	for _, want := range []string{"Найдено заявок: 2", "Сделка #103", "Сделка #101", "C7:NEW (Новая заявка)",
		"#45 Иванов Иван", "ivanov@example.com (WORK)", "+79001234567 (MOBILE)", "№ квартиры", "(контакт не привязан)"} {
		if !strings.Contains(out, want) {
			t.Errorf("в выводе нет %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Сделка #102") {
		t.Error("сделка про ключи не должна попасть в выборку IPEYE")
	}
	if strings.Contains(out, "Лицевой счет в УК") {
		t.Error("пустое поле не должно выводиться")
	}
	if !strings.Contains(errOut, "нет права user") {
		t.Errorf("ожидалось предупреждение о праве user, stderr: %s", errOut)
	}
	if testing.Verbose() {
		t.Log("\n" + out)
	}
}

func TestRequestsJSON(t *testing.T) {
	out, errOut, code := runCLI(t, "requests", "--title-contains", "IPEYE", "--stage", "C7:NEW", "--json")
	if code != 0 {
		t.Fatalf("код %d, stderr: %s", code, errOut)
	}
	var got []struct {
		Deal     map[string]any   `json:"deal"`
		Contacts []map[string]any `json:"contacts"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("вывод не JSON: %v\n%s", err, out)
	}
	if len(got) != 1 || got[0].Deal["id"] != float64(103) || len(got[0].Contacts) != 1 {
		t.Fatalf("неожиданный JSON: %s", out)
	}
}

func TestUnknownCommand(t *testing.T) {
	if code := run([]string{"crm.deal.update"}, io.Discard, io.Discard); code != 2 {
		t.Fatalf("код %d, ожидался 2", code)
	}
}
