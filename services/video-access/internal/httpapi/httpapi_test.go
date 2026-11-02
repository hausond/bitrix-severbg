package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"bitrix-auto/services/video-access/internal/httpapi"
	"bitrix-auto/services/video-access/internal/httpapi/gen"
	"bitrix-auto/services/video-access/internal/store"
)

const panelToken = "example-panel-token-0001"

type fakeEngine struct {
	mu sync.Mutex
	h  workflow.Health
}

func (f *fakeEngine) Health() workflow.Health {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.h
}

// fakeCycles — планировщик: Enqueue считает вызовы, busy — цикл идёт.
type fakeCycles struct {
	mu       sync.Mutex
	enqueued int
	busy     bool
	last     *httpapi.CycleRun
}

func (f *fakeCycles) Enqueue(time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy {
		return httpapi.ErrCycleBusy
	}
	f.enqueued++
	f.busy = true
	return nil
}

func (f *fakeCycles) State() httpapi.CycleState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return httpapi.CycleState{Last: f.last, Queued: f.busy}
}

type env struct {
	t        *testing.T
	srv      *httptest.Server
	st       *store.Store
	engine   *fakeEngine
	cycles   *fakeCycles
	logs     *bytes.Buffer
	contract *contract
	depErr   error
}

func newEnv(t *testing.T, withAuth bool) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "va.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, engine: &fakeEngine{}, cycles: &fakeCycles{}, logs: &bytes.Buffer{}, contract: loadContract(t)}
	var auth *bearer.Authenticator
	if withAuth {
		if auth, err = bearer.New(map[string]string{"panel": panelToken}); err != nil {
			t.Fatal(err)
		}
	}
	ready := func(context.Context) error { return e.depErr }
	h, err := httpapi.NewHandler(httpapi.Options{
		Engine: e.engine, DB: st, Cycles: e.cycles, Auth: auth, Mode: "shadow", DeployRole: "dev",
		Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
		Dependencies: []httpapi.Dependency{
			{Name: gen.BitrixGateway, Ready: ready}, {Name: gen.IpeyeGateway, Ready: ready},
			{Name: gen.Documents, Ready: func(context.Context) error { return nil }},
		},
		Now: func() time.Time { return time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	return e
}

// do выполняет запрос и сверяет ответ с контрактом (specPath — путь как в контракте).
func (e *env) do(method, path, specPath, key string, token string) (int, []byte, http.Header) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	e.contract.checkResponse(e.t, method, specPath, resp.StatusCode, resp.Header.Get("Content-Type"), body)
	return resp.StatusCode, body, resp.Header
}

func code(body []byte) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Code
}

// seed — заявки и журнал; в полях со свободным текстом — выдуманные ПДн, которые
// не должны попасть в ответы API.
func (e *env) seed() {
	e.t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	rows := []struct {
		id      int64
		status  requests.Status
		verdict string
		route   string
		reasons []string
	}{
		{9001, requests.StatusDone, "PASS", "", nil},
		{9002, requests.StatusWaitingDocuments, "REVIEW", requests.RouteResident, []string{"owner_mismatch", "egrn_missing"}},
		{9003, requests.StatusDone, "REVIEW", requests.RouteStaff, []string{"house_not_found"}},
	}
	for i, r := range rows {
		st, err := e.st.Create(ctx, r.id, "live", "")
		if err != nil {
			e.t.Fatal(err)
		}
		st.Status, st.Verdict, st.Route, st.Reasons, st.HouseID = r.status, r.verdict, r.route, r.reasons, "h0001"
		st.LastError = "Тестов Тест Тестович, ул. Учебная, д. 1, кв. 9001, test-resident@example.com"
		st.AccessNote, st.RequestRef = "TEST10_kv9001", "todo:1"
		st.UpdatedAt = at.Add(time.Duration(i) * time.Minute)
		if err := e.st.Save(ctx, &st); err != nil {
			e.t.Fatal(err)
		}
	}
	if err := e.st.StartAction(ctx, 9001, requests.StatusEmailing, "live"); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.FinishAction(ctx, 9001, requests.StatusEmailing, "Тестов TEST10_kv9001 test-resident@example.com"); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.StartAction(ctx, 9001, requests.StatusMovingStage, "live"); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.FinishAction(ctx, 9001, requests.StatusMovingStage, "C5:FINAL_INVOICE"); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.StartAction(ctx, 9002, requests.StatusEmailingResident, "live"); err != nil {
		e.t.Fatal(err)
	}
}

var piiMarkers = []string{"Тестов", "@", "кв.", "Учебная", "TEST10_", "kv9001"}

func assertNoPII(t *testing.T, what string, body []byte) {
	t.Helper()
	for _, m := range piiMarkers {
		if bytes.Contains(body, []byte(m)) {
			t.Errorf("%s: в ответе ПДн (%q): %s", what, m, body)
		}
	}
}

func TestServiceEndpoints(t *testing.T) {
	e := newEnv(t, true)
	if status, body, _ := e.do("GET", "/healthz", "/healthz", "", ""); status != 200 || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("/healthz: %d %s", status, body)
	}
	if status, body, _ := e.do("GET", "/readyz", "/readyz", "", ""); status != 200 {
		t.Fatalf("/readyz: %d %s", status, body)
	}
	e.depErr = errors.New("шлюз не готов (HTTP 503)")
	status, body, _ := e.do("GET", "/readyz", "/readyz", "", "")
	if status != 503 || !strings.Contains(string(body), "bitrix-gateway") || !strings.Contains(string(body), "ipeye-gateway") {
		t.Fatalf("/readyz без шлюзов: %d %s", status, body)
	}
	// Зависимость отвечает, но последний цикл с ней не справился — тоже не готов,
	// а /healthz по-прежнему 200.
	e.depErr = nil
	e.engine.h = workflow.Health{OCRError: "documents: example failure"}
	status, body, _ = e.do("GET", "/readyz", "/readyz", "", "")
	if status != 503 || !strings.Contains(string(body), "распознавания") || strings.Contains(string(body), "example failure") {
		t.Fatalf("/readyz после ошибки цикла: %d %s", status, body)
	}
	if status, _, _ := e.do("GET", "/healthz", "/healthz", "", ""); status != 200 {
		t.Fatalf("/healthz при неготовых зависимостях: %d", status)
	}
	e.seed()
	status, body, _ = e.do("GET", "/metrics", "/metrics", "", "")
	if status != 200 || !strings.Contains(string(body), `ipeye_requests{status="done"} 2`) {
		t.Fatalf("/metrics: %d %s", status, body)
	}
}

func TestAuth(t *testing.T) {
	e := newEnv(t, true)
	status, body, h := e.do("GET", "/v1/status", "/v1/status", "", "")
	if status != 401 || code(body) != "unauthorized" || h.Get("X-Request-ID") == "" {
		t.Fatalf("без токена: %d %s", status, body)
	}
	if status, _, _ := e.do("GET", "/v1/status", "/v1/status", "", "example-wrong-token"); status != 401 {
		t.Fatalf("чужой токен: %d", status)
	}
	if status, body, _ := e.do("GET", "/v1/status", "/v1/status", "", panelToken); status != 200 {
		t.Fatalf("с токеном: %d %s", status, body)
	}
	noAuth := newEnv(t, false)
	if status, _, _ := noAuth.do("GET", "/v1/requests", "/v1/requests", "", panelToken); status != 401 {
		t.Fatalf("токены не заданы — /v1/* закрыт: %d", status)
	}
	if status, _, _ := noAuth.do("GET", "/healthz", "/healthz", "", ""); status != 200 {
		t.Fatalf("токены не заданы — /healthz открыт: %d", status)
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t, true)
	e.seed()
	e.cycles.last = &httpapi.CycleRun{StartedAt: time.Date(2026, 10, 30, 8, 59, 0, 0, time.UTC),
		FinishedAt: time.Date(2026, 10, 30, 8, 59, 30, 0, time.UTC), Processed: 3}
	status, body, _ := e.do("GET", "/v1/status", "/v1/status", "", panelToken)
	if status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	var st gen.ServiceStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != gen.Shadow || st.DeployRole == nil || *st.DeployRole != gen.Dev || st.RequestsByStatus["done"] != 2 ||
		st.RequestsByVerdict["REVIEW"] != 2 || st.LastCycle == nil || *st.LastCycle.DurationMs != 30000 ||
		len(st.Dependencies) != 4 {
		t.Errorf("состояние: %s", body)
	}
	assertNoPII(t, "/v1/status", body)
}

func TestListRequests(t *testing.T) {
	e := newEnv(t, true)
	e.seed()
	cases := []struct {
		name, query string
		want        []int64
	}{
		{"all", "", []int64{9003, 9002, 9001}},
		{"route_auto", "?route=auto", []int64{9001}},
		{"route_resident", "?route=resident", []int64{9002}},
		{"verdict_review", "?verdict=REVIEW", []int64{9003, 9002}},
		{"two_statuses", "?status=done&status=waiting_documents&verdict=REVIEW", []int64{9003, 9002}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, body, _ := e.do("GET", "/v1/requests"+c.query, "/v1/requests", "", panelToken)
			if status != 200 {
				t.Fatalf("%d %s", status, body)
			}
			var list gen.AccessRequestList
			_ = json.Unmarshal(body, &list)
			if got := dealIDs(list.Items); !equal(got, c.want) {
				t.Errorf("сделки %v, ожидались %v", got, c.want)
			}
			assertNoPII(t, c.name, body)
		})
	}
	// Постранично по одной.
	var got []int64
	path := "/v1/requests?limit=1"
	for i := 0; i < 5; i++ {
		_, body, _ := e.do("GET", path, "/v1/requests", "", panelToken)
		var list gen.AccessRequestList
		_ = json.Unmarshal(body, &list)
		got = append(got, dealIDs(list.Items)...)
		if list.NextCursor == nil {
			break
		}
		path = "/v1/requests?limit=1&cursor=" + *list.NextCursor
	}
	if !equal(got, []int64{9003, 9002, 9001}) {
		t.Errorf("постранично: %v", got)
	}
	_, body, _ := e.do("GET", "/v1/requests?route=resident", "/v1/requests", "", panelToken)
	if !strings.Contains(string(body), `"reasons":["egrn_missing","owner_mismatch"]`) ||
		!strings.Contains(string(body), `"form_id":"ipeye_access"`) {
		t.Errorf("причины по алфавиту и форма: %s", body)
	}
}

func TestListRequests_Validation(t *testing.T) {
	e := newEnv(t, true)
	for _, q := range []string{"?limit=0", "?limit=501", "?limit=x", "?status=unknown", "?verdict=MAYBE", "?route=nobody",
		"?cursor=not-a-cursor", "?cursor=ajE6MTox"} {
		status, body, _ := e.do("GET", "/v1/requests"+q, "/v1/requests", "", panelToken)
		if status != 400 || code(body) != "validation_failed" {
			t.Errorf("%s: %d %s", q, status, body)
		}
	}
}

func TestGetRequest(t *testing.T) {
	e := newEnv(t, true)
	e.seed()
	status, body, _ := e.do("GET", "/v1/requests/9001", "/v1/requests/{deal_id}", "", panelToken)
	if status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	var d gen.AccessRequestDetail
	_ = json.Unmarshal(body, &d)
	if d.DealId != 9001 || len(d.Journal) != 2 || d.Route == nil || *d.Route != gen.Auto ||
		d.Journal[0].Result != nil || d.Journal[1].Result == nil || *d.Journal[1].Result != "C5:FINAL_INVOICE" {
		t.Errorf("заявка: %s", body)
	}
	assertNoPII(t, "/v1/requests/9001", body)
	status, body, _ = e.do("GET", "/v1/requests/9999", "/v1/requests/{deal_id}", "", panelToken)
	if status != 404 || code(body) != "request_not_found" {
		t.Errorf("нет заявки: %d %s", status, body)
	}
	if status, _, _ := e.do("GET", "/v1/requests/abc", "/v1/requests/{deal_id}", "", panelToken); status != 400 {
		t.Errorf("deal_id не число: %d", status)
	}
}

func TestListJournal(t *testing.T) {
	e := newEnv(t, true)
	e.seed()
	status, body, _ := e.do("GET", "/v1/journal", "/v1/journal", "", panelToken)
	var list gen.JournalEntryList
	_ = json.Unmarshal(body, &list)
	if status != 200 || len(list.Items) != 3 {
		t.Fatalf("журнал: %d %s", status, body)
	}
	assertNoPII(t, "/v1/journal", body)
	_, body, _ = e.do("GET", "/v1/journal?deal_id=9002", "/v1/journal", "", panelToken)
	list = gen.JournalEntryList{}
	_ = json.Unmarshal(body, &list)
	if len(list.Items) != 1 || list.Items[0].State != gen.JournalEntryStateStarted || list.Items[0].DoneAt != nil {
		t.Errorf("журнал сделки 9002: %s", body)
	}
	var steps []string
	path := "/v1/journal?deal_id=9001&limit=1"
	for i := 0; i < 5; i++ {
		_, body, _ := e.do("GET", path, "/v1/journal", "", panelToken)
		page := gen.JournalEntryList{}
		_ = json.Unmarshal(body, &page)
		for _, it := range page.Items {
			steps = append(steps, it.Step)
		}
		if page.NextCursor == nil {
			break
		}
		path = "/v1/journal?deal_id=9001&limit=1&cursor=" + *page.NextCursor
	}
	if strings.Join(steps, ",") != "moving_stage,emailing" {
		t.Errorf("журнал постранично: %v", steps)
	}
}

func TestStartCycle(t *testing.T) {
	e := newEnv(t, true)
	status, first, _ := e.do("POST", "/v1/cycles", "/v1/cycles", "panel:cycle:20261030T0900:start", panelToken)
	if status != 202 {
		t.Fatalf("постановка: %d %s", status, first)
	}
	status, again, _ := e.do("POST", "/v1/cycles", "/v1/cycles", "panel:cycle:20261030T0900:start", panelToken)
	if status != 202 || !bytes.Equal(first, again) || e.cycles.enqueued != 1 {
		t.Errorf("повтор с тем же ключом: %d %s, циклов поставлено %d", status, again, e.cycles.enqueued)
	}
	status, body, _ := e.do("POST", "/v1/cycles", "/v1/cycles", "panel:cycle:20261030T0901:start", panelToken)
	if status != 409 || code(body) != "conflict" {
		t.Errorf("цикл уже поставлен: %d %s", status, body)
	}
	if status, body, _ := e.do("POST", "/v1/cycles", "/v1/cycles", "", panelToken); status != 400 {
		t.Errorf("без ключа: %d %s", status, body)
	}
	if status, body, _ := e.do("POST", "/v1/cycles", "/v1/cycles", "Bad Key", panelToken); status != 400 {
		t.Errorf("ключ не по шаблону: %d %s", status, body)
	}
}

func dealIDs(items []gen.AccessRequest) []int64 {
	out := make([]int64, 0, len(items))
	for _, it := range items {
		out = append(out, it.DealId)
	}
	return out
}

func equal(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
