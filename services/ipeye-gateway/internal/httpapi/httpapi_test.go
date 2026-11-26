package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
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
	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/gate"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye/ipeyetest"
	"bitrix-auto/services/ipeye-gateway/internal/metrics"
	"bitrix-auto/services/ipeye-gateway/internal/snapshot"
	"bitrix-auto/services/ipeye-gateway/internal/store"
)

// Все логины, пароли, токены и названия в тестах выдуманы.

const (
	callerToken         = "example-token-video-access"
	accountBalanceToken = "example-token-account-balance"
	residentLogin       = "TEST_kv45"   // как логин жильца: в журнал — только маской
	testLogin           = "TEST_s10_9"  // из списка тестовых: в журнале виден полностью
	adminLogin          = "TEST_admin1" // со специальными правами в веб-ЛК
	newPassword         = "kv45example"
)

// syncBuffer — журнал, в который пишут несколько горутин.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	h    http.Handler
	api  *ipeyetest.Server
	lk   *ipeyetest.LKServer
	gate *gate.Gate
	logs *syncBuffer
	reg  *metrics.Registry
}

func newEnv(t *testing.T, mode domain.WriteMode, testLogins ...string) *env {
	t.Helper()
	api := ipeyetest.New(t)
	api.Groups = []ipeyetest.Group{{ID: 100, Name: "МКД Тестовая 1"}, {ID: 200, Name: "МКД Пробная 2"}}
	api.Devices = []ipeyetest.Device{
		{Devcode: "c1", Name: "Тестовая 1 подъезд 1", Group: 100},
		{Devcode: "c2", Name: "Тестовая 1 подъезд 2", Group: 100},
		{Devcode: "c3", Name: "Пробная 2 вход", Group: 200},
	}
	resident := api.AddUser(residentLogin)
	api.Grant(resident, ipeyetest.Watch(), "c1")
	api.AddUser(adminLogin)

	lk := ipeyetest.NewLK(t)
	lk.Groups = []ipeyetest.LKGroup{{ID: 501, Name: "Archive"}, {ID: 502, Name: "users"},
		{ID: 503, Name: "Стрим", Special: map[string]bool{"balance_visibility": true}}}
	lk.Devices = []ipeyetest.LKDevice{{ID: 7001, Devcode: "c1", Group: 100}, {ID: 7002, Devcode: "c2", Group: 100},
		{ID: 7003, Devcode: "c3", Group: 200}}
	lk.AddUser(residentLogin, 502)
	lk.AddUser(adminLogin, 0).Special["devices_access"] = true

	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	guard, err := domain.NewGuard(mode, testLogins)
	if err != nil {
		t.Fatal(err)
	}
	live := mode == domain.WriteAll
	var test []string
	if mode == domain.WriteTestLogins {
		test = testLogins
	}
	client, err := ipeye.New(ipeye.Options{BaseURL: api.BaseURL(), Login: ipeyetest.Login, Password: ipeyetest.Password,
		RateLimitRPS: 1000, RateLimitBurst: 1000, RetryBaseDelay: time.Millisecond, Live: live, TestLogins: test, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	lkc, err := ipeye.NewLK(ipeye.LKOptions{URL: lk.URL(), Login: ipeyetest.Login, Password: ipeyetest.Password,
		UserGroup: "users", RateLimitRPS: 1000, RateLimitBurst: 1000, RetryBaseDelay: time.Millisecond,
		Live: live, TestLogins: test, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "gw.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	secret, err := st.FingerprintSecret(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	snaps, _ := snapshot.New(client.Snapshot, time.Minute, nil)
	g, _ := gate.New(100*time.Millisecond, nil)
	auth, _ := bearer.New(map[string]string{"video-access": callerToken, "account-balance": accountBalanceToken})
	reg := metrics.New()
	h, err := httpapi.NewHandler(httpapi.Options{API: client, LK: lkc, Snapshots: snaps, Gate: g, Store: st, Auth: auth,
		Guard: guard, FingerprintSecret: secret, MaxBodyBytes: 64 << 10, IdempotencyTTL: 24 * time.Hour,
		Metrics: reg, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	return &env{h: h, api: api, lk: lk, gate: g, logs: logs, reg: reg}
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) problemCode() string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &p)
	return p.Code
}

func (e *env) do(t *testing.T, method, path, key string, body any) reply {
	t.Helper()
	return e.doAs(t, callerToken, method, path, key, body)
}

func (e *env) doAs(t *testing.T, token, method, path, key string, body any) reply {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return reply{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
}

func create(login string, devcodes ...string) map[string]any {
	return map[string]any{"login": login, "password": "Pwexample1", "devcodes": devcodes, "comment": "сделка 1"}
}

// wizardCalls — сколько запросов мастера (создание и правка) дошло до веб-ЛК.
func (e *env) wizardCalls() int {
	n := 0
	for k, v := range e.lk.Calls {
		if strings.HasPrefix(k, "proc_sub_user_add") || strings.HasPrefix(k, "proc_sub_user_edit") {
			n += v
		}
	}
	return n
}

func (e *env) upstreamCalls() int {
	n := len(e.lk.Calls)
	for _, v := range e.api.Calls {
		n += v
	}
	return n
}

func TestWriteModeOff_ForbiddenBeforeAnyUpstreamCall(t *testing.T) {
	e := newEnv(t, domain.WriteOff, testLogin)
	cases := map[string]reply{
		"create":   e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:1:create:1", create(testLogin, "c1")),
		"grant":    e.do(t, "POST", "/v1/pseudo-users/"+testLogin+"/grants", "video-access:deal:1:grant:1", map[string]any{"devcodes": []string{"c1"}}),
		"password": e.do(t, "PUT", "/v1/pseudo-users/"+testLogin+"/password", "video-access:deal:1:pw:1", map[string]any{"password": newPassword}),
		"delete":   e.do(t, "DELETE", "/v1/pseudo-users/"+testLogin, "video-access:deal:1:delete:1", nil),
	}
	for name, r := range cases {
		if r.status != 403 || r.problemCode() != "forbidden_by_guard" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	if n := e.upstreamCalls(); n != 0 {
		t.Errorf("при режиме off в IPEYE ушло %d запросов", n)
	}
}

func TestWriteModeTestLogins_OnlyTestLogins(t *testing.T) {
	e := newEnv(t, domain.WriteTestLogins, testLogin)
	r := e.do(t, "POST", "/v1/pseudo-users/"+residentLogin+"/grants", "video-access:deal:2:grant:1", map[string]any{"devcodes": []string{"c2"}})
	if r.status != 403 || r.problemCode() != "forbidden_by_guard" {
		t.Fatalf("не тестовый логин: %d %s", r.status, r.body)
	}
	r = e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password", "video-access:deal:2:pw:1", map[string]any{"password": newPassword})
	if r.status != 403 {
		t.Fatalf("пароль не тестового логина: %d %s", r.status, r.body)
	}
	if n := e.upstreamCalls(); n != 0 {
		t.Fatalf("отказ защиты должен быть до обращения к IPEYE, ушло %d", n)
	}
	r = e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:3:create:1", create(testLogin, "c1", "c3"))
	if r.status != 201 {
		t.Fatalf("тестовый логин: %d %s", r.status, r.body)
	}
	u := e.lk.User(testLogin)
	if u == nil || u.GroupID != 502 || len(u.Perms) != 2 || !u.Perms[7001]["live"] || !u.Perms[7003]["archive"] {
		t.Fatalf("создан не так: %+v", u)
	}
}

func TestSpecialFields_NeverSent(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	if r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:4:create:1", create(testLogin, "c1")); r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	if r := e.do(t, "POST", "/v1/pseudo-users/"+residentLogin+"/grants", "video-access:deal:5:grant:1",
		map[string]any{"devcodes": []string{"c2"}}); r.status != 200 {
		t.Fatalf("права: %d %s", r.status, r.body)
	}
	if len(e.lk.Bodies) == 0 {
		t.Fatal("мастер не вызывался")
	}
	for i, b := range e.lk.Bodies {
		for _, f := range append(append([]string{}, ipeyetest.LKSpecial...), "email", "pass_change", "pass_email_recover") {
			if _, ok := b[f]; ok {
				t.Fatalf("тело %d несёт поле %q", i, f)
			}
		}
	}
}

func TestCreate_SpecialAfterSave_OutcomeUnknownAndRemoved(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	e.lk.ForceSpecial = "sub_admin_access"
	r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:6:create:1", create(testLogin, "c1"))
	if r.status != 504 || r.problemCode() != "outcome_unknown" {
		t.Fatalf("ожидался 504 outcome_unknown: %d %s", r.status, r.body)
	}
	if u := e.lk.User(testLogin); u == nil || u.Special["sub_admin_access"] {
		t.Fatalf("специальное право должно быть снято: %+v", u)
	}
	// Ответ 504 сохранён под ключом: повтор не создаёт и не правит заново.
	before := e.wizardCalls()
	if r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:6:create:1", create(testLogin, "c1")); r.status != 504 {
		t.Fatalf("повтор: %d %s", r.status, r.body)
	}
	if e.wizardCalls() != before {
		t.Fatal("повтор с тем же ключом снова дошёл до веб-ЛК")
	}
}

func TestCreate_IdempotencyKey(t *testing.T) {
	e := newEnv(t, domain.WriteTestLogins, testLogin)
	key := "video-access:deal:7:create:1"
	first := e.do(t, "POST", "/v1/pseudo-users", key, create(testLogin, "c1"))
	if first.status != 201 {
		t.Fatalf("создание: %d %s", first.status, first.body)
	}
	again := e.do(t, "POST", "/v1/pseudo-users", key, create(testLogin, "c1"))
	if again.status != 201 || !bytes.Equal(again.body, first.body) {
		t.Fatalf("повтор с тем же ключом: %d %s", again.status, again.body)
	}
	if n := e.lk.Calls["proc_sub_user_add step-3"]; n != 1 {
		t.Fatalf("сохранений в веб-ЛК %d, ожидалось 1", n)
	}
	users := 0
	for _, u := range e.lk.Users {
		if u.Login == testLogin {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("пользователей %s: %d", testLogin, users)
	}
	other := e.do(t, "POST", "/v1/pseudo-users", key, create(testLogin, "c2"))
	if other.status != 409 || other.problemCode() != "conflict" {
		t.Fatalf("тот же ключ, другое тело: %d %s", other.status, other.body)
	}
	if e.reg.Total("ipeye_gw_idempotent_replays_total", "") != 1 {
		t.Error("повтор не посчитан в метрике")
	}
	// Новый ключ, логин уже есть — 200, created=false, без нового сохранения.
	exist := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:7:create:2", create(testLogin, "c1"))
	var got struct {
		Created bool `json:"created"`
	}
	_ = json.Unmarshal(exist.body, &got)
	if exist.status != 200 || got.Created || e.lk.Calls["proc_sub_user_add step-3"] != 1 {
		t.Fatalf("логин уже есть: %d %s", exist.status, exist.body)
	}
}

func TestCreate_Errors(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	e.lk.Taken = map[string]bool{strings.ToLower(testLogin): true}
	cases := map[string]struct {
		key    string
		body   any
		status int
		code   string
	}{
		"login_taken":     {key: "video-access:deal:8:create:1", body: create(testLogin, "c1"), status: 409, code: "conflict"},
		"unknown_camera":  {key: "video-access:deal:8:create:2", body: create("TEST_s10_7", "nope"), status: 400, code: "validation_failed"},
		"bad_login":       {key: "video-access:deal:8:create:3", body: create("TEST s10", "c1"), status: 400, code: "validation_failed"},
		"no_password":     {key: "video-access:deal:8:create:4", body: map[string]any{"login": "TEST_s10_7", "devcodes": []string{"c1"}}, status: 400, code: "validation_failed"},
		"no_key":          {body: create("TEST_s10_7", "c1"), status: 400, code: "validation_failed"},
		"bad_key":         {key: "Bad Key", body: create("TEST_s10_7", "c1"), status: 400, code: "validation_failed"},
		"special_group":   {key: "video-access:deal:8:create:5", body: map[string]any{"login": "TEST_s10_7", "password": "Pwexample1", "devcodes": []string{"c1"}, "user_group_id": 503}, status: 403, code: "forbidden_by_guard"},
		"missing_group":   {key: "video-access:deal:8:create:6", body: map[string]any{"login": "TEST_s10_7", "password": "Pwexample1", "devcodes": []string{"c1"}, "user_group_id": 999}, status: 400, code: "validation_failed"},
		"duplicate_codes": {key: "video-access:deal:8:create:7", body: create("TEST_s10_7", "c1", "c1"), status: 400, code: "validation_failed"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := e.do(t, "POST", "/v1/pseudo-users", c.key, c.body)
			if r.status != c.status || r.problemCode() != c.code {
				t.Fatalf("%d %s", r.status, r.body)
			}
		})
	}
	if e.lk.User("TEST_s10_7") != nil {
		t.Fatal("при ошибках пользователь не должен создаваться")
	}
	// Ошибки «точно не выполнено» освобождают ключ: тот же ключ с исправленным телом проходит.
	if r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:8:create:2", create("TEST_s10_7", "c1")); r.status != 201 {
		t.Fatalf("после 400 ключ должен освободиться: %d %s", r.status, r.body)
	}
}

func TestSpecialUser_NotChanged(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	cases := map[string]reply{
		"grant":    e.do(t, "POST", "/v1/pseudo-users/"+adminLogin+"/grants", "video-access:deal:9:grant:1", map[string]any{"devcodes": []string{"c1"}}),
		"password": e.do(t, "PUT", "/v1/pseudo-users/"+adminLogin+"/password", "video-access:deal:9:pw:1", map[string]any{"password": newPassword}),
		"delete":   e.do(t, "DELETE", "/v1/pseudo-users/"+adminLogin, "video-access:deal:9:delete:1", nil),
	}
	for name, r := range cases {
		if r.status != 403 || r.problemCode() != "forbidden_by_guard" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	if e.wizardCalls() != 0 || len(e.api.Patches) != 0 || len(e.api.Deletes) != 0 {
		t.Fatal("пользователь со специальными правами изменён")
	}
}

func TestGrant_ReturnsAccess(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	r := e.do(t, "POST", "/v1/pseudo-users/"+residentLogin+"/grants", "video-access:deal:10:grant:1",
		map[string]any{"devcodes": []string{"c2"}})
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var a struct {
		Login       string `json:"login"`
		UserGroupID int64  `json:"user_group_id"`
		Special     map[string]bool
		Cameras     []struct {
			Devcode string `json:"devcode"`
		} `json:"cameras"`
	}
	if err := json.Unmarshal(r.body, &a); err != nil {
		t.Fatal(err)
	}
	// Права в мок-API мастер не меняет: в ответе — права по API (c1) и группа из веб-ЛК.
	if a.Login != residentLogin || a.UserGroupID != 502 || len(a.Cameras) != 1 || a.Cameras[0].Devcode != "c1" {
		t.Fatalf("ответ: %+v", a)
	}
	if u := e.lk.User(residentLogin); !u.Perms[7002]["live"] || !u.Perms[7002]["archive"] {
		t.Fatalf("права в веб-ЛК не выданы: %+v", u.Perms)
	}
}

func TestPasswordAndDelete(t *testing.T) {
	e := newEnv(t, domain.WriteTestLogins, residentLogin)
	r := e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password", "video-access:deal:11:pw:1", map[string]any{"password": newPassword})
	if r.status != 204 || len(e.api.Patches) != 1 || e.api.Patches[0]["password"] != newPassword {
		t.Fatalf("пароль: %d %s", r.status, r.body)
	}
	if r := e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password", "video-access:deal:11:pw:1", map[string]any{"password": newPassword}); r.status != 204 || len(e.api.Patches) != 1 {
		t.Fatalf("повтор с тем же ключом: %d, PATCH %d", r.status, len(e.api.Patches))
	}
	r = e.do(t, "DELETE", "/v1/pseudo-users/"+residentLogin, "video-access:deal:11:delete:1", nil)
	if r.status != 204 || len(e.api.Deletes) != 1 {
		t.Fatalf("удаление: %d %s", r.status, r.body)
	}
	if _, ok := e.api.UserByLogin(residentLogin); ok {
		t.Fatal("пользователь не удалён")
	}
	r = e.do(t, "GET", "/v1/pseudo-users/"+residentLogin, "", nil)
	if r.status != 404 || r.problemCode() != "pseudo_user_not_found" {
		t.Fatalf("после удаления: %d %s", r.status, r.body)
	}
}

func TestPassword_AmbiguousFailure_OutcomeUnknown(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	e.api.FailAfter["PATCH /users/members"] = [2]int{500, 10}
	r := e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password", "video-access:deal:12:pw:1", map[string]any{"password": newPassword})
	if r.status != 504 || r.problemCode() != "outcome_unknown" {
		t.Fatalf("ожидался 504: %d %s", r.status, r.body)
	}
}

func TestSnapshot_CacheAndRefresh(t *testing.T) {
	e := newEnv(t, domain.WriteOff)
	r := e.do(t, "GET", "/v1/snapshot", "", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	var s struct {
		PseudoUsers []struct {
			Login string `json:"login"`
		} `json:"pseudo_users"`
		Cameras []struct {
			Devcode     string `json:"devcode"`
			Permissions []struct {
				PseudoUserID int64 `json:"pseudo_user_id"`
				Rights       map[string]bool
			} `json:"permissions"`
		} `json:"cameras"`
		DeviceGroups []struct {
			DeviceGroupID int64    `json:"device_group_id"`
			IDSource      string   `json:"id_source"`
			Cameras       []string `json:"cameras"`
			Candidates    []int64  `json:"candidates"`
		} `json:"device_groups"`
	}
	if err := json.Unmarshal(r.body, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.PseudoUsers) != 2 || len(s.Cameras) != 3 || len(s.DeviceGroups) != 2 || s.DeviceGroups[0].DeviceGroupID != 100 ||
		s.DeviceGroups[0].IDSource != "order" || len(s.DeviceGroups[0].Cameras) != 2 || s.DeviceGroups[0].Candidates == nil {
		t.Fatalf("снимок: %s", r.body)
	}
	if p := s.Cameras[0].Permissions; len(p) != 1 || !p[0].Rights["live"] || !p[0].Rights["archive"] || !p[0].Rights["alarms"] {
		t.Fatalf("права камеры: %+v", p)
	}
	e.do(t, "GET", "/v1/snapshot", "", nil)
	if n := e.api.Count("GET /users/members"); n != 1 {
		t.Fatalf("второе чтение должно быть из кэша, запросов %d", n)
	}
	e.do(t, "GET", "/v1/snapshot?refresh=true", "", nil)
	if n := e.api.Count("GET /users/members"); n != 2 {
		t.Fatalf("refresh=true читает заново, запросов %d", n)
	}
	if e.reg.Total("ipeye_gw_snapshot_cache_total", "result", "hit") != 1 {
		t.Error("метрика кэша")
	}
}

func TestGetPseudoUser_SpecialAndCameras(t *testing.T) {
	e := newEnv(t, domain.WriteOff)
	r := e.do(t, "GET", "/v1/pseudo-users/"+adminLogin, "", nil)
	var a struct {
		Special struct {
			AllDevices bool `json:"all_devices"`
			SubAdmin   bool `json:"sub_admin"`
		} `json:"special"`
		Cameras []any `json:"cameras"`
	}
	_ = json.Unmarshal(r.body, &a)
	if r.status != 200 || !a.Special.AllDevices || a.Special.SubAdmin || a.Cameras == nil {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := e.do(t, "GET", "/v1/pseudo-users/TEST_nobody", "", nil); r.status != 404 {
		t.Fatalf("нет пользователя: %d %s", r.status, r.body)
	}
	if r := e.do(t, "GET", "/v1/pseudo-users/x", "", nil); r.status != 400 {
		t.Fatalf("неверный логин: %d %s", r.status, r.body)
	}
}

func TestCaptcha_UpstreamUnavailableAndNotReady(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	e.lk.Captcha = true
	r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:13:create:1", create(testLogin, "c1"))
	if r.status != 502 || r.problemCode() != "upstream_unavailable" || !strings.Contains(string(r.body), "капчу") {
		t.Fatalf("капча: %d %s", r.status, r.body)
	}
	ready := e.do(t, "GET", "/readyz", "", nil)
	if ready.status != 503 || !strings.Contains(string(ready.body), `"name":"lk","ok":false`) {
		t.Fatalf("readyz при капче: %d %s", ready.status, ready.body)
	}
	// Капча — точно не выполнено: ключ освобождён.
	e.lk.Captcha = false
	if r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:13:create:1", create(testLogin, "c1")); r.status != 502 {
		t.Fatalf("после капчи вход приостановлен на час: %d %s", r.status, r.body)
	}
}

func TestLKQueueBusy_RateLimited(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	release, err := e.gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r := e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:14:create:1", create(testLogin, "c1"))
	if r.status != 429 || r.problemCode() != "upstream_rate_limited" || r.header.Get("Retry-After") == "" {
		t.Fatalf("очередь занята: %d %s", r.status, r.body)
	}
	if e.upstreamCalls() != 0 {
		t.Fatal("при занятой очереди в IPEYE ничего не уходит")
	}
}

func TestServiceEndpoints_AndAuth(t *testing.T) {
	e := newEnv(t, domain.WriteOff)
	for _, p := range []string{"/healthz", "/readyz", "/metrics"} {
		req := httptest.NewRequest("GET", p, nil)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Errorf("%s без токена: %d %s", p, rec.Code, rec.Body)
		}
	}
	req := httptest.NewRequest("GET", "/v1/snapshot", nil)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("/v1 без токена: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "/v1/pseudo-users", strings.NewReader(strings.Repeat("x", 70<<10)))
	req.Header.Set("Authorization", "Bearer "+callerToken)
	req.Header.Set("Idempotency-Key", "video-access:deal:15:create:1")
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 413 {
		t.Fatalf("большое тело: %d", rec.Code)
	}
}

// TestLogs_NoResidentLoginsPasswordsOrSecrets — ни в одной строке журнала (запросы
// шлюза, вызовы IPEYE, ошибки) нет логина жильца, паролей, учётной записи ЛК и
// токена; тестовый логин виден полностью.
func TestLogs_NoResidentLoginsPasswordsOrSecrets(t *testing.T) {
	e := newEnv(t, domain.WriteAll, testLogin)
	e.do(t, "GET", "/v1/pseudo-users/"+residentLogin, "", nil)
	e.do(t, "POST", "/v1/pseudo-users/"+residentLogin+"/grants", "video-access:deal:16:grant:1", map[string]any{"devcodes": []string{"c2"}})
	e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password", "video-access:deal:16:pw:1", map[string]any{"password": newPassword})
	e.do(t, "PUT", "/v1/pseudo-users/"+residentLogin+"/password/", "video-access:deal:16:pw:2", map[string]any{"password": newPassword})
	e.do(t, "GET", "/v1/pseudo-users/"+residentLogin+"/"+residentLogin, "", nil)
	e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:16:create:1", create("TEST_kv46", "c1"))
	e.do(t, "GET", "/v1/snapshot", "", nil)
	e.do(t, "DELETE", "/v1/pseudo-users/"+residentLogin, "video-access:deal:16:delete:1", nil)
	e.api.FailAfter["PATCH /users/members"] = [2]int{500, 10}
	e.do(t, "PUT", "/v1/pseudo-users/"+adminLogin+"/password", "video-access:deal:16:pw:3", map[string]any{"password": newPassword})
	e.do(t, "POST", "/v1/pseudo-users", "video-access:deal:16:create:2", create(testLogin, "c1"))

	logs := e.logs.String()
	if !strings.Contains(logs, "запрос обработан") || !strings.Contains(logs, "изменение выполнено") {
		t.Fatalf("журнал пуст или без записей о запросах: %q", logs)
	}
	for _, secret := range []string{residentLogin, "TEST_kv46", adminLogin, newPassword, "Pwexample1",
		ipeyetest.Login, ipeyetest.Password, callerToken, "tok0001"} {
		if strings.Contains(logs, secret) {
			t.Errorf("в журнале есть %q", secret)
		}
	}
	if !strings.Contains(logs, `"path":"/v1/pseudo-users/`+testLogin) && !strings.Contains(logs, `"login":"`+testLogin) {
		t.Error("тестовый логин в журнале должен быть виден полностью")
	}
	if !strings.Contains(logs, `"path":"/v1/pseudo-users/T******##/grants"`) {
		t.Error("логин жильца в пути должен быть маской")
	}
}
