package panelsrc_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/services/max-gateway/internal/panelsrc"
)

// Все данные в тестах выдуманы: только адреса и подъезды панелей.

const testToken = "panel-token-example"

// newServer поднимает httptest-сервер с заданным телом и статусом.
func newServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/intercom/devices" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newClient(t *testing.T, baseURL string) *panelsrc.Client {
	t.Helper()
	c, err := panelsrc.New(panelsrc.Options{BaseURL: baseURL, Token: testToken, Timeout: time.Second})
	if err != nil {
		t.Fatalf("panelsrc.New: %v", err)
	}
	return c
}

func TestNew_Validation(t *testing.T) {
	if _, err := panelsrc.New(panelsrc.Options{Token: testToken}); err == nil {
		t.Error("без BaseURL ожидалась ошибка")
	}
	if _, err := panelsrc.New(panelsrc.Options{BaseURL: "http://127.0.0.1:8080"}); err == nil {
		t.Error("без Token ожидалась ошибка")
	}
}

// {"devices":[...]}: List возвращает панели; ID — из host без точек;
// панель без host пропускается, явный id сохраняется.
func TestList_DevicesKey(t *testing.T) {
	body := `{"devices":[
		{"site":"МКД Тестовая 1","entrance":"подъезд 1","host":"10.0.0.5"},
		{"id":"custom-1","site":"МКД Пробная 2","entrance":"подъезд 2","host":"10.0.0.6"},
		{"site":"МКД Без адреса","entrance":"подъезд 3","host":""}
	]}`
	srv := newServer(t, http.StatusOK, body)
	c := newClient(t, srv.URL)

	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("панелей %d, ожидалось 2 (без host пропускается): %+v", len(got), got)
	}
	if got[0].ID != "iw-10-0-0-5" {
		t.Errorf("ID = %q, ожидалось iw-10-0-0-5", got[0].ID)
	}
	if got[0].Site != "МКД Тестовая 1" || got[0].Entrance != "подъезд 1" || got[0].Host != "10.0.0.5" {
		t.Errorf("первая панель: %+v", got[0])
	}
	if got[0].Kind != "domophone" {
		t.Errorf("вид первой панели = %q, ожидалось domophone", got[0].Kind)
	}
	if got[1].ID != "custom-1" {
		t.Errorf("явный id должен сохраняться: %q", got[1].ID)
	}
}

// Альтернативный ключ {"domophones":[...]} тоже принимается.
func TestList_DomophonesKey(t *testing.T) {
	body := `{"domophones":[
		{"site":"МКД Тестовая 1","entrance":"подъезд 1","host":"192.168.1.10"}
	]}`
	srv := newServer(t, http.StatusOK, body)
	c := newClient(t, srv.URL)

	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].ID != "iw-192-168-1-10" {
		t.Fatalf("панели: %+v", got)
	}
}

// HTTP-статусы, отличные от 200, — ошибка.
func TestList_HTTPErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := newServer(t, code, `{}`)
			c := newClient(t, srv.URL)
			if _, err := c.List(context.Background()); err == nil {
				t.Fatalf("статус %d: ожидалась ошибка", code)
			}
		})
	}
}

// Некорректный JSON — ошибка разбора.
func TestList_BadJSON(t *testing.T) {
	srv := newServer(t, http.StatusOK, `{not json`)
	c := newClient(t, srv.URL)
	if _, err := c.List(context.Background()); err == nil {
		t.Error("некорректный JSON: ожидалась ошибка")
	}
}

func TestReady(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ok.Close)
	if err := newClient(t, ok.URL).Ready(context.Background()); err != nil {
		t.Fatalf("Ready(200): %v", err)
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(fail.Close)
	if err := newClient(t, fail.URL).Ready(context.Background()); err == nil {
		t.Error("Ready(500): ожидалась ошибка")
	}
}

func TestDeviceID(t *testing.T) {
	cases := map[string]string{
		"10.0.0.5":     "iw-10-0-0-5",
		"192.168.1.10": "iw-192-168-1-10",
		"panel.local":  "iw-panel-local",
	}
	for host, want := range cases {
		if got := panelsrc.DeviceID(host); got != want {
			t.Errorf("DeviceID(%q) = %q, ожидалось %q", host, got, want)
		}
	}
}

func TestFileSource_List(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panels.json")
	body := map[string]any{
		"domophones": []map[string]string{
			{"site": "МКД Тестовая 1", "entrance": "подъезд 1", "host": "10.0.0.5"},
			{"site": "МКД Пробная 2", "entrance": "подъезд 2", "host": "10.0.0.6"},
		},
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	fs := panelsrc.FileSource{Path: path}
	got, err := fs.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 || got[0].ID != "iw-10-0-0-5" {
		t.Fatalf("панели: %+v", got)
	}
	if err := fs.Ready(context.Background()); err != nil {
		t.Errorf("Ready существующего файла: %v", err)
	}
}

func TestFileSource_MissingFile(t *testing.T) {
	fs := panelsrc.FileSource{Path: filepath.Join(t.TempDir(), "missing.json")}
	if _, err := fs.List(context.Background()); err == nil {
		t.Error("List отсутствующего файла: ожидалась ошибка")
	}
	if err := fs.Ready(context.Background()); err == nil {
		t.Error("Ready отсутствующего файла: ожидалась ошибка")
	}
}
