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

	"bitrix-auto/services/video-access/internal/config"
)

// Все ФИО и адреса выдуманы.
const (
	evalSecret = "example-token-documents-77"
	fakeEGRN   = `Выписка из Единого государственного реестра недвижимости
Местоположение: Тестовая обл., г. Тестоград, ул. Вымышленная, д. 5, кв. 12
Площадь, м2: 40
1. Правообладатель (правообладатели): 1.1. Пробная Анна Сергеевна
2. Вид, номер, дата и время государственной регистрации права: 2.1. Собственность`
)

// evalGateway — шлюз с одной заявкой с паспортом и выпиской и одной сделкой без файлов.
func evalGateway(t *testing.T) *fakeBitrixGW {
	g := newFakeBitrixGW(t)
	g.categories = []map[string]any{{"id": 5, "name": "КЛЮЧИ, ВИДЕО, СПРАВКИ", "sort": 100, "is_default": false}}
	g.stages[5] = []map[string]any{{"stage_id": "C5:WON", "name": "Выполнено", "sort": 10, "semantics": "success", "category_id": 5}}
	g.fields = []map[string]any{{"code": "title", "upper_name": "TITLE", "type": "string", "title": "Название",
		"is_multiple": false, "is_required": false, "is_read_only": false}}
	g.deals = []fakeDeal{
		{ID: 701, Title: `Заполнение CRM-формы "Заявка на ключ"`, CategoryID: 5, StageID: "C5:WON", ContactIDs: []int64{45},
			Fields: map[string]any{"UF_CITY": "Тестоград", "UF_STREET": "Вымышленная", "UF_HOUSE": "5", "UF_FLAT": "12"},
			Files: []fakeFile{{ID: 1, Field: "UF_PASSPORT", Data: []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1, 2, 3}},
				{ID: 2, Field: "UF_EGRN", Data: []byte("%PDF-1.7\n fake pdf body")}}},
		{ID: 700, Title: "без файлов", CategoryID: 5, StageID: "C5:WON"},
	}
	g.contacts[45] = map[string]any{"id": 45, "name": "Анна", "last_name": "Пробная", "emails": []any{}, "phones": []any{}}
	return g
}

func evalOCR(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/readyz":
			body = map[string]any{"status": "ok", "engines": []string{"passport", "pdf", "tesseract"}}
		case "/v1/passport":
			body = map[string]any{"documents": []any{map[string]any{"doc_type": "INTPASSPORT_2011",
				"last_name": "ПРОБНАЯ", "first_name": "АННА", "middle_name": "СЕРГЕЕВНА"}}}
		case "/v1/pdf/text":
			body = map[string]any{"pages": []string{fakeEGRN}}
		default:
			t.Errorf("неожиданный запрос к documents: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"error": "not found"}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEvaluateEndToEndWithoutPersonalDataInOutput(t *testing.T) {
	evalGateway(t).env(t)
	ocr := evalOCR(t)
	t.Setenv(config.EnvDocumentsURL, ocr.URL)
	t.Setenv(config.EnvDocumentsToken, evalSecret)
	t.Setenv(config.EnvDocumentsPaddleURL, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yml := "documents:\n  passport_field: UF_PASSPORT\n  egrn_field: UF_EGRN\n" +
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
	for _, pd := range []string{"Пробная", "ПРОБНАЯ", "Анна", "Сергеевна", "Тестоград", "Вымышленная", evalSecret, fakeGWToken} {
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
