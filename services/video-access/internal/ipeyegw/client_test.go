package ipeyegw

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Все логины, пароли и токены в тестах выдуманы.

const testToken = "example-token-ipeye-0001"

type call struct {
	method, path, key, body string
}

// fakeGateway — мок ipeye-gateway: ответы по «метод путь», учёт запросов.
type fakeGateway struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []call
	route map[string]func(n int) (int, string)
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{route: map[string]func(int) (int, string){}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		g.mu.Lock()
		g.calls = append(g.calls, call{method: r.Method, path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), body: string(b)})
		n := 0
		for _, c := range g.calls {
			if c.method+" "+c.path == key {
				n++
			}
		}
		h := g.route[key]
		g.mu.Unlock()
		if h == nil {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"x","status":404,"code":"pseudo_user_not_found"}`)
			return
		}
		status, resp := h(n)
		if status >= 400 {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		if status == 429 {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) on(key string, h func(n int) (int, string)) { g.route[key] = h }

func (g *fakeGateway) last() call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[len(g.calls)-1]
}

func (g *fakeGateway) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func problem(status int, code string) (int, string) {
	return status, `{"type":"about:blank","title":"x","status":` + strconv.Itoa(status) + `,"code":"` + code + `","detail":"подробности"}`
}

func newClient(t *testing.T, g *fakeGateway) *Client {
	t.Helper()
	c, err := New(Options{BaseURL: g.srv.URL, Token: testToken, RetryBaseDelay: time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func labelled() context.Context {
	return actions.WithDeal(actions.WithOperation(context.Background(), "set_password", 2), 9001)
}

func TestNew_Validation(t *testing.T) {
	if _, err := New(Options{BaseURL: "ftp://x", Token: testToken}); err == nil {
		t.Error("неверный адрес")
	}
	if _, err := New(Options{BaseURL: "http://127.0.0.1:8084", Token: " "}); err == nil {
		t.Error("пустой токен")
	}
}

const snapshotJSON = `{
  "taken_at": "2026-10-29T09:00:00Z",
  "pseudo_users": [{"pseudo_user_id": 1001, "login": "TEST_kv45"}, {"pseudo_user_id": 1002, "login": "TEST_s10_9"}],
  "cameras": [
    {"devcode": "c1", "name": "Тестовая 1 подъезд 1", "device_group_id": 100, "online": true, "description": "вход",
     "permissions": [{"pseudo_user_id": 1001, "rights": {"live": true, "archive": true, "alarms": true}},
                     {"pseudo_user_id": 1002, "rights": {"live": true, "archive": false, "camera_edit": true}}]},
    {"devcode": "c2", "name": "Тестовая 1 подъезд 2", "device_group_id": 0, "online": false, "permissions": []}
  ],
  "device_groups": [
    {"name": "МКД Тестовая 1", "parent_id": 0, "comment": "к", "device_group_id": 100, "id_source": "order", "candidates": [], "cameras": ["c1"]},
    {"name": "Пустая", "parent_id": 100, "device_group_id": 0, "candidates": [200, 300], "cameras": []}
  ]
}`

func TestSnapshot_SameAsDirectClient(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET /v1/snapshot", func(int) (int, string) { return 200, snapshotJSON })
	got, err := newClient(t, g).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := &ipeye.Snapshot{
		Users: []ipeye.PseudoUser{{ID: 1001, Login: "TEST_kv45"}, {ID: 1002, Login: "TEST_s10_9"}},
		Devices: []ipeye.Device{
			{Devcode: "c1", Name: "Тестовая 1 подъезд 1", GroupID: 100, Online: true, Description: "вход",
				Permissions: map[int64]ipeye.Rights{
					1001: {OnlinePlay: true, ArchMap: true, ArchiveAlarms: true},
					1002: {OnlinePlay: true, DevEdit: true},
				}},
			{Devcode: "c2", Name: "Тестовая 1 подъезд 2"},
		},
		Groups: []ipeye.Group{
			{Name: "МКД Тестовая 1", Comment: "к", ID: 100, IDBy: "order", Cameras: []string{"c1"}},
			{Name: "Пустая", ParentID: 100, Candidates: []int64{200, 300}},
		},
		TakenAt: time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("снимок:\n got %+v\nwant %+v", got, want)
	}
	if u, ok := got.FindUser("TEST_KV45"); !ok || u.ID != 1001 || len(got.UserCameras(1001)) != 1 {
		t.Fatal("методы снимка")
	}
}

func TestSnapshot_RetriesTemporary(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET /v1/snapshot", func(n int) (int, string) {
		if n == 1 {
			return problem(502, "upstream_unavailable")
		}
		return 200, snapshotJSON
	})
	if _, err := newClient(t, g).Snapshot(context.Background()); err != nil || g.count() != 2 {
		t.Fatalf("повтор после 502: %v, запросов %d", err, g.count())
	}
	g2 := newFakeGateway(t)
	g2.on("GET /v1/snapshot", func(int) (int, string) { return problem(401, "unauthorized") })
	if _, err := newClient(t, g2).Snapshot(context.Background()); !errors.Is(err, ipeye.ErrUnauthorized) || g2.count() != 1 {
		t.Fatalf("401 не повторяется: %v, %d", err, g2.count())
	}
}

func TestChangePassword_KeyAndErrors(t *testing.T) {
	g := newFakeGateway(t)
	status := 204
	code := ""
	g.on("PUT /v1/pseudo-users/TEST_s10_9/password", func(int) (int, string) {
		if status == 204 {
			return 204, ""
		}
		return problem(status, code)
	})
	c := newClient(t, g)
	if err := c.ChangePassword(labelled(), "TEST_s10_9", "pw-example1"); err != nil {
		t.Fatal(err)
	}
	last := g.last()
	if last.key != "video-access:deal:9001:set-password:set_password.2" || !strings.Contains(last.body, `"password":"pw-example1"`) {
		t.Fatalf("ключ %q, тело %q", last.key, last.body)
	}
	if strings.Contains(last.key, "TEST_s10_9") {
		t.Fatal("логин в ключе идемпотентности")
	}
	cases := []struct {
		status     int
		code       string
		sentinel   error
		notApplied bool
	}{
		{403, "forbidden_by_guard", ipeye.ErrMutationNotAllowed, true},
		{404, "pseudo_user_not_found", ipeye.ErrUserNotFound, true},
		{400, "validation_failed", ipeye.ErrValidation, true},
		{429, "upstream_rate_limited", ipeye.ErrRateLimited, true},
		{502, "upstream_unavailable", ipeye.ErrServer, true},
		{504, "outcome_unknown", ipeye.ErrServer, false},
		{409, "conflict", ipeye.ErrServer, false},
		{500, "internal", ipeye.ErrServer, false},
	}
	for _, cs := range cases {
		status, code = cs.status, cs.code
		err := c.ChangePassword(labelled(), "TEST_s10_9", "pw-example1")
		if !errors.Is(err, cs.sentinel) || ipeye.IsNotApplied(err) != cs.notApplied {
			t.Errorf("%d: %v (NotApplied=%v)", cs.status, err, ipeye.IsNotApplied(err))
		}
		if err != nil && strings.Contains(err.Error(), "pw-example1") {
			t.Errorf("%d: пароль в ошибке", cs.status)
		}
	}
}

func TestWrite_TransportError_OutcomeUnknown(t *testing.T) {
	g := newFakeGateway(t)
	c := newClient(t, g)
	g.srv.Close()
	err := c.DeletePseudoUser(labelled(), "TEST_kv45")
	if !errors.Is(err, ipeye.ErrTransport) || ipeye.IsNotApplied(err) {
		t.Fatalf("сеть при изменении — исход неизвестен: %v", err)
	}
	if strings.Contains(err.Error(), "TEST_kv45") {
		t.Fatalf("логин в ошибке: %v", err)
	}
}

func TestCreateUser(t *testing.T) {
	g := newFakeGateway(t)
	resp := func(int) (int, string) {
		return 201, `{"pseudo_user_id": 9001, "login": "TEST_s10_9", "created": true}`
	}
	g.on("POST /v1/pseudo-users", func(n int) (int, string) { return resp(n) })
	c := newClient(t, g)
	ctx := actions.WithDeal(actions.WithOperation(context.Background(), "requesting_user", 1), 77)
	id, err := c.CreateUser(ctx, ipeye.NewUser{Login: "TEST_s10_9", Password: "pw-example1", Devcodes: []string{"c1"}, Comment: "сделка 77"})
	if err != nil || id != 9001 {
		t.Fatalf("создание: %d %v", id, err)
	}
	last := g.last()
	var body map[string]any
	_ = json.Unmarshal([]byte(last.body), &body)
	if last.key != "video-access:deal:77:create-pseudo-user:requesting_user.1" || body["comment"] != "сделка 77" ||
		body["password"] != "pw-example1" || body["user_group_id"] != nil {
		t.Fatalf("запрос: %q %v", last.key, body)
	}
	resp = func(int) (int, string) { return problem(409, "conflict") }
	if _, err := c.CreateUser(ctx, ipeye.NewUser{Login: "TEST_s10_9", Password: "pw-example1", Devcodes: []string{"c1"}}); !errors.Is(err, ipeye.ErrLoginTaken) || !ipeye.IsNotApplied(err) {
		t.Fatalf("логин занят: %v", err)
	}
	resp = func(int) (int, string) {
		return 200, `{"pseudo_user_id": 9001, "login": "TEST_s10_9", "created": false}`
	}
	if id, err := c.CreateUser(ctx, ipeye.NewUser{Login: "TEST_s10_9", Password: "pw-example1", Devcodes: []string{"c1"}}); err != nil || id != 9001 {
		t.Fatalf("логин уже был: %d %v", id, err)
	}
}

func TestGrantWatch_SpecialAccessVsGuard(t *testing.T) {
	g := newFakeGateway(t)
	g.on("POST /v1/pseudo-users/TEST_kv45/grants", func(int) (int, string) { return problem(403, "forbidden_by_guard") })
	special := true
	g.on("GET /v1/pseudo-users/TEST_kv45", func(int) (int, string) {
		return 200, `{"pseudo_user_id": 1001, "login": "TEST_kv45", "user_group_id": 0, "cameras": [],
			"special": {"sub_admin": false, "devices_add": false, "all_devices": ` + jsonBool(special) + `,
			"devices_archive_delete": false, "devices_delete": false, "accounting": false, "balance": false}}`
	})
	c := newClient(t, g)
	err := c.GrantWatch(labelled(), "TEST_kv45", []string{"c1"})
	if !errors.Is(err, ipeye.ErrSpecialAccess) || !ipeye.IsNotApplied(err) || strings.Contains(err.Error(), "TEST_kv45") {
		t.Fatalf("специальные права: %v", err)
	}
	special = false
	err = c.GrantWatch(labelled(), "TEST_kv45", []string{"c1"})
	if !errors.Is(err, ipeye.ErrMutationNotAllowed) || !ipeye.IsNotApplied(err) {
		t.Fatalf("защита режима: %v", err)
	}
	g.on("POST /v1/pseudo-users/TEST_kv45/grants", func(int) (int, string) { return 200, `{}` })
	if err := c.GrantWatch(labelled(), "TEST_kv45", []string{"c1"}); err != nil {
		t.Fatal(err)
	}
}

func jsonBool(b bool) string { return strconv.FormatBool(b) }

func TestIdempotencyKey_WithoutLabels(t *testing.T) {
	a, b := idempotencyKey(context.Background(), "delete-pseudo-user"), idempotencyKey(context.Background(), "delete-pseudo-user")
	if a == b || !strings.HasPrefix(a, "video-access:pseudo-user:delete-pseudo-user:r") {
		t.Fatalf("без меток — случайный ключ: %q %q", a, b)
	}
	onlyOp := actions.WithOperation(context.Background(), "set_password", 1)
	if k := idempotencyKey(onlyOp, "set-password"); !strings.Contains(k, ":r") {
		t.Fatalf("без сделки — случайный ключ: %q", k)
	}
}
