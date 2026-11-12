package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/onec/onectest"
	"bitrix-auto/services/pc-admin/internal/onecbases"
	"bitrix-auto/services/pc-admin/internal/store"
)

const testBearer = "example-panel-0123456789"

type fixture struct {
	srv  *httptest.Server
	logs *syncBuffer
	st   *store.Store
	ssh  *sshFixture
	// dbPath — файл базы: тесты смотрят в столбец ssh_password напрямую.
	dbPath string
	// pollCtx — контекст планировщика автоопроса теста (startPoller).
	pollCtx context.Context
	// share — поддельная обменка 1С (подключена при fixtureOpts.withOneC); reg — метрики сервиса.
	share *onectest.Share
	reg   *metrics.Registry
	// bases — прописывание баз 1С (при fixtureOpts.withBases).
	bases *onecbases.Service
	// rt — поддельный парк роутеров MikroTik (nil при fixtureOpts.noRouters).
	rt *routerFixture
}

func newFixture(t *testing.T) *fixture { return newFixtureOpts(t, fixtureOpts{}) }

type reply struct {
	status int
	body   []byte
	header http.Header
}

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("тело не JSON: %q (%v)", r.body, err)
	}
	return m
}

type call struct {
	method, path string
	body         string
	contentType  string
	auth         string
	headers      map[string]string
}

func (f *fixture) do(t *testing.T, c call) reply {
	t.Helper()
	req, err := http.NewRequest(c.method, f.srv.URL+c.path, strings.NewReader(c.body))
	if err != nil {
		t.Fatal(err)
	}
	if c.auth != "none" {
		cred := c.auth
		if cred == "" {
			cred = testBearer
		}
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	if c.body != "" {
		ct := c.contentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, body: b, header: resp.Header}
}

func write(key string) map[string]string {
	return map[string]string{"Idempotency-Key": key, "X-Actor": "admin.test"}
}

func (f *fixture) create(t *testing.T, key, body string) reply {
	return f.do(t, call{method: "POST", path: "/v1/machines", body: body, headers: write(key)})
}

func TestService_Endpoints(t *testing.T) {
	f := newFixture(t)
	if r := f.do(t, call{method: "GET", path: "/healthz", auth: "none"}); r.status != 200 || r.json(t)["status"] != "ok" {
		t.Errorf("healthz: %d %s", r.status, r.body)
	}
	r := f.do(t, call{method: "GET", path: "/readyz", auth: "none"})
	if r.status != 200 || r.json(t)["status"] != "ok" {
		t.Errorf("readyz: %d %s", r.status, r.body)
	}
	_ = f.st.Close()
	r = f.do(t, call{method: "GET", path: "/readyz", auth: "none"})
	if r.status != 503 || strings.Contains(string(r.body), "pc-admin.db") {
		t.Errorf("readyz без базы: %d %s", r.status, r.body)
	}
	r = f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	if r.status != 200 || !strings.Contains(string(r.body), "pc_admin_http_requests_total") {
		t.Errorf("metrics: %d %s", r.status, r.body)
	}
	if r.header.Get("X-Request-ID") == "" {
		t.Error("нет X-Request-ID в ответе")
	}
}

func TestAuth(t *testing.T) {
	f := newFixture(t)
	for _, cred := range []string{"none", "wrong-credential"} {
		r := f.do(t, call{method: "GET", path: "/v1/machines", auth: cred})
		if r.status != 401 || r.json(t)["code"] != "unauthorized" ||
			!strings.HasPrefix(r.header.Get("Content-Type"), "application/problem+json") {
			t.Errorf("учётные данные %q: %d %s", cred, r.status, r.body)
		}
	}
}

func TestMachines_CreateGetUpdateDelete(t *testing.T) {
	f := newFixture(t)
	r := f.create(t, "panel:machine:new:create:1", `{"name":"PC-01","ip":"11.100.0.10","group":"Касса","assignee":"Тестов Т. Т."}`)
	if r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	m := r.json(t)
	id, _ := m["id"].(string)
	if len(id) != 36 || m["group"] != "Касса" || m["read_only"] != false || m["online"] != nil || m["last_seen_at"] != nil {
		t.Errorf("созданная машина: %v", m)
	}

	r = f.do(t, call{method: "GET", path: "/v1/machines/" + id})
	if r.status != 200 || r.json(t)["ip"] != "11.100.0.10" {
		t.Errorf("чтение: %d %s", r.status, r.body)
	}

	r = f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, body: `{"group":"","read_only":true}`, headers: write("panel:machine:" + id + ":update:1")})
	if r.status != 200 {
		t.Fatalf("изменение: %d %s", r.status, r.body)
	}
	if m := r.json(t); m["group"] != nil || m["read_only"] != true || m["assignee"] != "Тестов Т. Т." {
		t.Errorf("после изменения: %v", m)
	}

	r = f.do(t, call{method: "DELETE", path: "/v1/machines/" + id, headers: write("panel:machine:" + id + ":delete:1")})
	if r.status != 204 || len(r.body) != 0 {
		t.Errorf("удаление: %d %s", r.status, r.body)
	}
	if r = f.do(t, call{method: "GET", path: "/v1/machines/" + id}); r.status != 404 || r.json(t)["code"] != "machine_not_found" {
		t.Errorf("после удаления: %d %s", r.status, r.body)
	}
}

func TestMachines_Validation(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name string
		c    call
	}{
		{"нет_Idempotency_Key", call{method: "POST", path: "/v1/machines", body: `{"name":"a","ip":"11.100.0.1"}`, headers: map[string]string{"X-Actor": "admin.test"}}},
		{"плохой_ключ", call{method: "POST", path: "/v1/machines", body: `{"name":"a","ip":"11.100.0.1"}`, headers: write("Плохой ключ")}},
		{"нет_X_Actor", call{method: "POST", path: "/v1/machines", body: `{"name":"a","ip":"11.100.0.1"}`, headers: map[string]string{"Idempotency-Key": "panel:m:1"}}},
		{"плохой_X_Actor", call{method: "POST", path: "/v1/machines", body: `{"name":"a","ip":"11.100.0.1"}`, headers: map[string]string{"Idempotency-Key": "panel:m:1", "X-Actor": "имя с пробелом"}}},
		{"плохой_ip", call{method: "POST", path: "/v1/machines", body: `{"name":"a","ip":"::1"}`, headers: write("panel:m:1")}},
		{"не_json", call{method: "POST", path: "/v1/machines", body: `{`, headers: write("panel:m:1")}},
		{"плохой_id", call{method: "GET", path: "/v1/machines/не-uuid"}},
		{"плохой_limit", call{method: "GET", path: "/v1/machines?limit=0"}},
		{"плохой_cursor", call{method: "GET", path: "/v1/machines?cursor=abc"}},
		{"пустой_патч", call{method: "PATCH", path: "/v1/machines/0192c3a4-5b6c-7d8e-9f00-112233445566", body: `{}`, headers: write("panel:m:1")}},
		{"аудит_плохой_cursor", call{method: "GET", path: "/v1/audit?cursor=0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := f.do(t, tt.c)
			if r.status != 400 || r.json(t)["code"] != "validation_failed" {
				t.Errorf("%d %s", r.status, r.body)
			}
		})
	}
	big := `{"name":"` + strings.Repeat("я", 5000) + `","ip":"11.100.0.1"}`
	if r := f.create(t, "panel:m:big", big); r.status != 413 || r.json(t)["code"] != "payload_too_large" {
		t.Errorf("большое тело: %d %s", r.status, r.body)
	}
}

func TestMachines_UnknownMachine(t *testing.T) {
	f := newFixture(t)
	id := "0192c3a4-5b6c-7d8e-9f00-112233445566"
	for _, c := range []call{
		{method: "GET", path: "/v1/machines/" + id},
		{method: "PATCH", path: "/v1/machines/" + id, body: `{"name":"x"}`, headers: write("panel:m:1")},
		{method: "DELETE", path: "/v1/machines/" + id, headers: write("panel:m:2")},
	} {
		if r := f.do(t, c); r.status != 404 || r.json(t)["code"] != "machine_not_found" {
			t.Errorf("%s: %d %s", c.method, r.status, r.body)
		}
	}
	// Отказ после начала операции попадает в аудит с результатом error.
	r := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id})
	items, _ := r.json(t)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("записей аудита об отказах: %d (%s)", len(items), r.body)
	}
	first, _ := items[0].(map[string]any)
	if first["result"] != "error" || first["detail"] != "machine_not_found" || first["actor"] != "admin.test" {
		t.Errorf("запись аудита: %v", first)
	}
}

func TestMachines_DuplicateIP(t *testing.T) {
	f := newFixture(t)
	if r := f.create(t, "panel:m:1", `{"name":"a","ip":"11.100.0.1"}`); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	r := f.create(t, "panel:m:2", `{"name":"b","ip":"11.100.0.1"}`)
	if r.status != 409 || r.json(t)["code"] != "conflict" {
		t.Errorf("дубль IP: %d %s", r.status, r.body)
	}
	// Ключ после отказа свободен: тот же запрос с исправленным IP проходит.
	if r = f.create(t, "panel:m:2", `{"name":"b","ip":"11.100.0.1"}`); r.status != 409 {
		t.Errorf("повтор отказа выполняется заново: %d", r.status)
	}
}

func TestIdempotency(t *testing.T) {
	f := newFixture(t)
	body := `{"name":"PC-01","ip":"11.100.0.10"}`
	first := f.create(t, "panel:machine:new:create:1", body)
	second := f.create(t, "panel:machine:new:create:1", body)
	if first.status != 201 || second.status != 201 || !bytes.Equal(first.body, second.body) {
		t.Fatalf("повтор должен вернуть тот же ответ: %d %s / %d %s", first.status, first.body, second.status, second.body)
	}
	list := f.do(t, call{method: "GET", path: "/v1/machines"})
	if items, _ := list.json(t)["items"].([]any); len(items) != 1 {
		t.Errorf("повтор создал вторую машину: %s", list.body)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit"})
	if items, _ := audit.json(t)["items"].([]any); len(items) != 1 {
		t.Errorf("повтор записал аудит второй раз: %s", audit.body)
	}
	other := f.create(t, "panel:machine:new:create:1", `{"name":"PC-02","ip":"11.100.0.11"}`)
	if other.status != 409 || other.json(t)["code"] != "conflict" {
		t.Errorf("тот же ключ с другим телом: %d %s", other.status, other.body)
	}
}

func TestMachines_ListPagingAndFilters(t *testing.T) {
	f := newFixture(t)
	for i, g := range []string{"A", "B", "A"} {
		body := `{"name":"PC","ip":"11.100.0.` + string(rune('1'+i)) + `","group":"` + g + `"}`
		if r := f.create(t, "panel:m:"+string(rune('a'+i)), body); r.status != 201 {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	r := f.do(t, call{method: "GET", path: "/v1/machines?limit=2"})
	page := r.json(t)
	items, _ := page["items"].([]any)
	cursor, _ := page["next_cursor"].(string)
	if len(items) != 2 || cursor == "" {
		t.Fatalf("первая страница: %s", r.body)
	}
	r = f.do(t, call{method: "GET", path: "/v1/machines?limit=2&cursor=" + cursor})
	page = r.json(t)
	if items, _ = page["items"].([]any); len(items) != 1 || page["next_cursor"] != nil {
		t.Errorf("вторая страница: %s", r.body)
	}
	r = f.do(t, call{method: "GET", path: "/v1/machines?group=B"})
	if items, _ = r.json(t)["items"].([]any); len(items) != 1 {
		t.Errorf("фильтр по группе: %s", r.body)
	}
	r = f.do(t, call{method: "GET", path: "/v1/machines?online=true"})
	if items, _ = r.json(t)["items"].([]any); r.status != 200 || len(items) != 0 {
		t.Errorf("фильтр online до этапа а: %d %s", r.status, r.body)
	}
}

func TestImport(t *testing.T) {
	f := newFixture(t)
	f.create(t, "panel:m:1", `{"name":"exists","ip":"11.100.0.1"}`)
	csv := "name;ip;group\nPC-02;11.100.0.2;Касса\nPC-03;11.100.0.1;\nPC-04;плохой;\n"
	imp := func(key, query string) reply {
		return f.do(t, call{method: "POST", path: "/v1/machines/import" + query, body: csv, contentType: "text/csv", headers: write(key)})
	}

	r := imp("panel:import:1", "?dry_run=true")
	got := r.json(t)
	if r.status != 200 || got["dry_run"] != true || got["created"] != float64(1) || got["skipped"] != float64(1) {
		t.Fatalf("dry_run: %d %s", r.status, r.body)
	}
	if errs, _ := got["errors"].([]any); len(errs) != 1 {
		t.Errorf("ошибки строк: %s", r.body)
	}
	if list := f.do(t, call{method: "GET", path: "/v1/machines"}); len(list.json(t)["items"].([]any)) != 1 {
		t.Error("dry_run записал машины")
	}

	r = imp("panel:import:2", "")
	if got = r.json(t); r.status != 200 || got["created"] != float64(1) || got["dry_run"] != false {
		t.Fatalf("импорт: %d %s", r.status, r.body)
	}
	if list := f.do(t, call{method: "GET", path: "/v1/machines"}); len(list.json(t)["items"].([]any)) != 2 {
		t.Error("импорт не добавил машину")
	}
	r = f.do(t, call{method: "POST", path: "/v1/machines/import", body: "name\nPC\n", contentType: "text/csv", headers: write("panel:import:3")})
	if r.status != 400 || r.json(t)["code"] != "validation_failed" {
		t.Errorf("файл без колонки ip: %d %s", r.status, r.body)
	}
}

func TestAudit_ListAndCursor(t *testing.T) {
	f := newFixture(t)
	for i := range 3 {
		key := "panel:m:" + string(rune('a'+i))
		if r := f.create(t, key, `{"name":"PC","ip":"11.100.0.`+string(rune('1'+i))+`"}`); r.status != 201 {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	r := f.do(t, call{method: "GET", path: "/v1/audit?limit=2"})
	page := r.json(t)
	items, _ := page["items"].([]any)
	cursor, _ := page["next_cursor"].(string)
	if len(items) != 2 || cursor == "" {
		t.Fatalf("первая страница аудита: %s", r.body)
	}
	e, _ := items[0].(map[string]any)
	if e["action"] != "machine.create" || e["actor"] != "admin.test" || e["caller"] != "panel" || e["result"] != "ok" ||
		e["machine_id"] == nil || e["request_id"] == "" {
		t.Errorf("запись аудита: %v", e)
	}
	r = f.do(t, call{method: "GET", path: "/v1/audit?limit=2&cursor=" + cursor})
	if items, _ = r.json(t)["items"].([]any); len(items) != 1 {
		t.Errorf("вторая страница аудита: %s", r.body)
	}
	r = f.do(t, call{method: "GET", path: "/v1/audit?actor=nobody"})
	if items, _ = r.json(t)["items"].([]any); len(items) != 0 {
		t.Errorf("фильтр по администратору: %s", r.body)
	}
}

func TestStubs_NotImplemented(t *testing.T) {
	f := newFixture(t)
	id := "0192c3a4-5b6c-7d8e-9f00-112233445566"
	for _, c := range []call{
		{method: "POST", path: "/v1/machines/" + id + "/firewall", body: `{"name":"r","direction":"inbound","action":"allow","protocol":"tcp"}`, headers: write("panel:fw:1")},
		{method: "POST", path: "/v1/machines/" + id + "/software", body: `{"source":"winget","package":"Git.Git"}`, headers: write("panel:sw:1")},
		{method: "GET", path: "/v1/machines/" + id + "/files?q=report"},
		{method: "GET", path: "/v1/scans"},
		{method: "POST", path: "/v1/scans", body: `{"cidr":"11.100.0.0/24"}`, headers: write("panel:scan:1")},
	} {
		r := f.do(t, c)
		if r.status != 501 || r.json(t)["code"] != "not_implemented" ||
			!strings.HasPrefix(r.header.Get("Content-Type"), "application/problem+json") {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.body)
		}
	}
	if r := f.do(t, call{method: "GET", path: "/v1/scans", auth: "none"}); r.status != 401 {
		t.Errorf("заготовка без токена: %d", r.status)
	}
}

func TestLogs_NoPersonalData(t *testing.T) {
	f := newFixture(t)
	const machinePw = "example-machine-pw-log-check"
	r := f.create(t, "panel:m:1", fmt.Sprintf(`{"name":"PC-01","ip":"11.100.0.10","assignee":"Выдуманов Выдуман Выдуманович","%s":"%s"}`, pwName, machinePw))
	if r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	id, _ := r.json(t)["id"].(string)
	sealed, _ := f.rawPassword(t, id)
	f.do(t, call{method: "GET", path: "/v1/machines"})
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	logs := f.logs.String()
	// Пароль, его шифртекст и ФИО не попадают ни в журнал, ни в аудит.
	for name, text := range map[string]string{"журнал": logs, "аудит": string(audit.body)} {
		for _, secret := range []string{"Выдуманов", testBearer, machinePw, sealed} {
			if strings.Contains(text, secret) {
				t.Errorf("в %s есть %q", name, secret[:min(len(secret), 4)]+"…")
			}
		}
	}
	if !strings.Contains(logs, `"actor":"admin.test"`) {
		t.Error("в журнале нет имени администратора для действия")
	}
}
