package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/metrics"
	"bitrix-auto/services/max-gateway/internal/store"
)

// Все данные выдуманы: адреса из документации (RFC 5737, example).

var testNow = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

// stubEngine — заглушка движка (в этих тестах не используется).
type stubEngine struct{}

func (stubEngine) Run(context.Context) (store.RunRecord, error) { return store.RunRecord{}, nil }
func (stubEngine) Last(context.Context) (store.RunRecord, bool, bool) {
	return store.RunRecord{}, false, false
}
func (stubEngine) Running() bool { return false }

// stubSource — заглушка источника домофонов.
type stubSource struct{ err error }

func (s stubSource) Ready(context.Context) error { return s.err }

// stubDiscoverer — заглушка автопоиска.
type stubDiscoverer struct {
	devices []domain.Device
	failed  []string
}

func (d stubDiscoverer) Discover(context.Context) ([]domain.Device, []string) {
	return d.devices, d.failed
}
func (d stubDiscoverer) Ready(context.Context) []string { return d.failed }

func newTestHandler(t *testing.T, disc Discoverer, authToken string) (http.Handler, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"),
		func() time.Time { return testNow })
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	auth, err := bearer.New(map[string]string{"panel": authToken})
	if err != nil {
		t.Fatalf("bearer.New: %v", err)
	}
	h, err := NewHandler(Options{
		Engine:           stubEngine{},
		Source:           stubSource{},
		Discovery:        disc,
		Store:            st,
		Auth:             auth,
		Metrics:          metrics.New(),
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval:         time.Minute,
		Now:              func() time.Time { return testNow },
		DiscoveryEnabled: disc != nil,
		Version:          "test",
		MaxBodyBytes:     1 << 20,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return h, st
}

func doReq(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Реестр: список пуст, автопоиск вносит кандидатов выключенными, подтверждение
// включает, удаление убирает; состояние отражается в списке.
func TestRegistry_FullFlow(t *testing.T) {
	const token = "example-panel-token"
	disc := stubDiscoverer{devices: []domain.Device{
		{ID: "cam-192-0-2-1", Kind: domain.KindCamera, Label: "Cam1", Host: "192.0.2.1"},
		{ID: "ipeye-abc", Kind: domain.KindCloudCamera, Label: "Облачная", Devcode: "abc"},
	}}
	h, st := newTestHandler(t, disc, token)

	// Неавторизованный запрос — 401.
	if rec := doReq(t, h, http.MethodGet, "/v1/registry", "", ""); rec.Code != 401 {
		t.Fatalf("без токена: код %d, ожидалось 401", rec.Code)
	}

	// Пустой реестр.
	rec := doReq(t, h, http.MethodGet, "/v1/registry", token, "")
	if rec.Code != 200 {
		t.Fatalf("GET реестра: код %d: %s", rec.Code, rec.Body.String())
	}
	var list gen.RegistryList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("разбор реестра: %v", err)
	}
	if len(list.Entries) != 0 {
		t.Fatalf("пустой реестр: %+v", list.Entries)
	}

	// Автопоиск: 2 найдено, 2 добавлено.
	rec = doReq(t, h, http.MethodPost, "/v1/registry/discover", token, "")
	if rec.Code != 200 {
		t.Fatalf("discover: код %d: %s", rec.Code, rec.Body.String())
	}
	var dr gen.DiscoverResult
	_ = json.Unmarshal(rec.Body.Bytes(), &dr)
	if dr.Found != 2 || dr.Added == nil || *dr.Added != 2 {
		t.Fatalf("итог автопоиска: %+v", dr)
	}

	// После автопоиска записи выключены.
	rec = doReq(t, h, http.MethodGet, "/v1/registry", token, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	for _, e := range list.Entries {
		if e.Enabled {
			t.Errorf("после автопоиска запись включена: %+v", e)
		}
	}

	// Состояние камеры отражается в списке реестра.
	_ = st.SaveStatus(context.Background(), domain.Status{
		Device: domain.Device{ID: "cam-192-0-2-1", Kind: domain.KindCamera, Host: "192.0.2.1"},
		State:  domain.StateDown,
	}, testNow)
	rec = doReq(t, h, http.MethodGet, "/v1/registry", token, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	found := false
	for _, e := range list.Entries {
		if e.Id == "cam-192-0-2-1" {
			found = true
			if e.State == nil || *e.State != gen.RegistryEntryState("down") {
				t.Errorf("состояние камеры в реестре: %+v", e.State)
			}
		}
	}
	if !found {
		t.Fatal("камера cam-192-0-2-1 не найдена в реестре")
	}

	// Подтверждение (включаем).
	rec = doReq(t, h, http.MethodPut, "/v1/registry/cam-192-0-2-1", token, `{"enabled":true}`)
	if rec.Code != 200 {
		t.Fatalf("PUT реестра: код %d: %s", rec.Code, rec.Body.String())
	}
	var entry gen.RegistryEntry
	_ = json.Unmarshal(rec.Body.Bytes(), &entry)
	if !entry.Enabled {
		t.Errorf("запись не включена: %+v", entry)
	}

	// Удаление.
	if rec = doReq(t, h, http.MethodDelete, "/v1/registry/cam-192-0-2-1", token, ""); rec.Code != 204 {
		t.Fatalf("DELETE: код %d", rec.Code)
	}
	// Повторное удаление — 404.
	if rec = doReq(t, h, http.MethodDelete, "/v1/registry/cam-192-0-2-1", token, ""); rec.Code != 404 {
		t.Fatalf("повторное удаление: код %d, ожидалось 404", rec.Code)
	}
}

// Ручное добавление камеры и валидация: локальной нужен host, облачной — devcode.
func TestRegistry_CreateValidation(t *testing.T) {
	h, _ := newTestHandler(t, nil, "example-panel-token")
	const token = "example-panel-token"

	// Локальная камера.
	rec := doReq(t, h, http.MethodPost, "/v1/registry", token,
		`{"kind":"camera","host":"192.0.2.77","label":"Двор"}`)
	if rec.Code != 200 {
		t.Fatalf("create camera: код %d: %s", rec.Code, rec.Body.String())
	}
	// Локальная без host — 400.
	if rec = doReq(t, h, http.MethodPost, "/v1/registry", token, `{"kind":"camera"}`); rec.Code != 400 {
		t.Fatalf("camera без host: код %d, ожидалось 400", rec.Code)
	}
	// Облачная без devcode — 400.
	if rec = doReq(t, h, http.MethodPost, "/v1/registry", token, `{"kind":"cloud_camera"}`); rec.Code != 400 {
		t.Fatalf("cloud без devcode: код %d, ожидалось 400", rec.Code)
	}
	// Неизвестный вид — 400.
	if rec = doReq(t, h, http.MethodPost, "/v1/registry", token, `{"kind":"nvr","host":"192.0.2.1"}`); rec.Code != 400 {
		t.Fatalf("неизвестный вид: код %d, ожидалось 400", rec.Code)
	}
}

// Список устройств фильтруется по виду (домофоны / камеры).
func TestListDevices_Filter(t *testing.T) {
	h, st := newTestHandler(t, nil, "example-panel-token")
	const token = "example-panel-token"
	ctx := context.Background()
	for _, d := range []domain.Device{
		{ID: "dom-1", Kind: domain.KindDomophone, Host: "192.0.2.1"},
		{ID: "cam-1", Kind: domain.KindCamera, Host: "192.0.2.2"},
		{ID: "ipeye-1", Kind: domain.KindCloudCamera, Devcode: "x"},
	} {
		if err := st.SaveStatus(ctx, domain.Status{Device: d, State: domain.StateUp}, testNow); err != nil {
			t.Fatal(err)
		}
	}
	count := func(path string) int {
		rec := doReq(t, h, http.MethodGet, path, token, "")
		if rec.Code != 200 {
			t.Fatalf("%s: код %d", path, rec.Code)
		}
		var l gen.DeviceList
		_ = json.Unmarshal(rec.Body.Bytes(), &l)
		return len(l.Devices)
	}
	if got := count("/v1/devices"); got != 3 {
		t.Errorf("/v1/devices: %d, ожидалось 3", got)
	}
	if got := count("/v1/domophones"); got != 1 {
		t.Errorf("/v1/domophones: %d, ожидалось 1", got)
	}
	if got := count("/v1/cameras"); got != 2 {
		t.Errorf("/v1/cameras: %d, ожидалось 2 (локальная + облачная)", got)
	}
}
