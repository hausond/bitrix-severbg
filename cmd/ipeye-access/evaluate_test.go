package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ipeye-access/internal/config"
)

// Все ФИО и адреса выдуманы.
const (
	evalSecret = "evalsecret77"
	fakeEGRN   = `Выписка из Единого государственного реестра недвижимости
Местоположение: Тестовая обл., г. Тестоград, ул. Вымышленная, д. 5, кв. 12
Площадь, м2: 40
1. Правообладатель (правообладатели): 1.1. Пробная Анна Сергеевна
2. Вид, номер, дата и время государственной регистрации права: 2.1. Собственность`
)

func evalPortal(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimSuffix(r.URL.Path, "/")
		method := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".json")
		file := func(id int) map[string]any {
			return map[string]any{"id": id, "url": "/x", "urlMachine": srv.URL + "/rest/1/" + evalSecret + "/crm.controller.item.getFile/?token=sig" + string(rune('0'+id))}
		}
		var body any
		switch method {
		case "crm.category.list":
			body = map[string]any{"result": map[string]any{"categories": []any{
				map[string]any{"id": 5, "name": "КЛЮЧИ, ВИДЕО, СПРАВКИ", "sort": 100}}}}
		case "crm.status.list":
			body = map[string]any{"result": []any{map[string]any{"STATUS_ID": "C5:WON", "NAME": "Выполнено", "SORT": "10"}}}
		case "crm.item.fields":
			body = map[string]any{"result": map[string]any{"fields": map[string]any{
				"title": map[string]any{"type": "string", "title": "Название"},
			}}}
		case "crm.item.list":
			body = map[string]any{"result": map[string]any{"items": []any{
				map[string]any{"id": 701, "title": `Заполнение CRM-формы "Заявка на ключ"`, "stageId": "C5:WON", "contactIds": []int{45},
					"UF_PASSPORT": []any{file(1)}, "UF_EGRN": []any{file(2)},
					"UF_CITY": "Тестоград", "UF_STREET": "Вымышленная", "UF_HOUSE": "5", "UF_FLAT": "12"},
				map[string]any{"id": 700, "title": "без файлов", "stageId": "C5:WON"},
			}}, "total": 2}
		case "crm.contact.get":
			body = map[string]any{"result": map[string]any{"ID": "45", "NAME": "Анна", "LAST_NAME": "Пробная"}}
		case "crm.controller.item.getfile", "crm.controller.item.getFile":
			if r.URL.Query().Get("token") == "sig1" {
				w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1, 2, 3})
			} else {
				w.Write([]byte("%PDF-1.7\n fake pdf body"))
			}
			return
		default:
			t.Errorf("неожиданный метод %s", method)
			w.WriteHeader(http.StatusBadRequest)
			body = map[string]any{"error": "ERROR_METHOD_NOT_FOUND"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func evalOCR(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/health":
			body = map[string]any{"status": "ok", "engines": []string{"passport", "pdf", "tesseract"}}
		case "/v1/passport":
			body = map[string]any{"documents": []any{map[string]any{"doc_type": "INTPASSPORT_2011",
				"last_name": "ПРОБНАЯ", "first_name": "АННА", "middle_name": "СЕРГЕЕВНА"}}}
		case "/v1/pdf/text":
			body = map[string]any{"pages": []string{fakeEGRN}}
		default:
			t.Errorf("неожиданный запрос к ocrsvc: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"error": "not found"}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEvaluateEndToEndWithoutPersonalDataInOutput(t *testing.T) {
	portal, ocr := evalPortal(t), evalOCR(t)
	t.Setenv(config.EnvWebhookURL, portal.URL+"/rest/1/"+evalSecret+"/")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yml := "bitrix:\n  rate_limit_rps: 1000\n  rate_limit_burst: 100\n" +
		"documents:\n  ocr_url: " + ocr.URL + "\n  passport_field: UF_PASSPORT\n  egrn_field: UF_EGRN\n" +
		"  city_field: UF_CITY\n  street_fields: [UF_STREET]\n  house_field: UF_HOUSE\n  flat_field: UF_FLAT\n"
	if err := os.WriteFile(cfgPath, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	var stdout, stderr bytes.Buffer
	code := run([]string{"evaluate", "--limit", "5", "--out", outDir, "--config", cfgPath, "--env", ""}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("код %d, stderr: %s", code, stderr.String())
	}
	console := stdout.String() + stderr.String()
	for _, pd := range []string{"Пробная", "ПРОБНАЯ", "Анна", "Сергеевна", "Тестоград", "Вымышленная", evalSecret, "sig1"} {
		if strings.Contains(console, pd) {
			t.Errorf("в консоль попало %q:\n%s", pd, console)
		}
	}
	for _, want := range []string{"1 сделок", "PASS", "1/1 (100%)", "PDF с текстом"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("в метриках нет %q:\n%s", want, stdout.String())
		}
	}
	files, _ := filepath.Glob(filepath.Join(outDir, "evaluate-*.csv"))
	if len(files) != 1 {
		t.Fatalf("нет CSV-отчёта: %v", files)
	}
	data, _ := os.ReadFile(files[0])
	if !strings.Contains(string(data), "701") || !strings.Contains(string(data), "PASS") {
		t.Fatalf("в отчёте нет сделки: %s", data)
	}
}
