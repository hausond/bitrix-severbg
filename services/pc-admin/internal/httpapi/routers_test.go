package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

var rtKeySeq atomic.Int64

func rkey(action string) string { return fmt.Sprintf("panel:router:%s:%d", action, rtKeySeq.Add(1)) }

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rcreate создаёт роутер через API и возвращает его id.
func (f *fixture) rcreate(t *testing.T, host, pw string) string {
	t.Helper()
	body := map[string]any{"name": rtName, "host": host, "username": rtUser}
	if pw != "" {
		body["password"] = pw
	}
	r := f.do(t, call{method: "POST", path: "/v1/routers", body: jsonOf(t, body), headers: write(rkey("create"))})
	if r.status != 201 {
		t.Fatalf("создание роутера: %d %s", r.status, r.body)
	}
	return r.json(t)["id"].(string)
}

func (f *fixture) rget(t *testing.T, id string) map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/routers/" + id})
	if r.status != 200 {
		t.Fatalf("GET роутера: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func (f *fixture) rcheck(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/check", headers: write(rkey("check"))})
}

func (f *fixture) rbatch(t *testing.T, ids ...string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/check", body: jsonOf(t, map[string]any{"ids": ids}), headers: write(rkey("batch"))})
}

func (f *fixture) waitBatch(t *testing.T) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r := f.do(t, call{method: "GET", path: "/v1/routers/check"})
		if r.status != 200 {
			t.Fatalf("состояние пачки: %d %s", r.status, r.body)
		}
		if m := r.json(t); m["running"] == false {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("пачка не завершилась")
	return nil
}

func wantProblem(t *testing.T, r reply, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("статус %d, ожидался %d: %s", r.status, status, r.body)
	}
	if got := r.json(t)["code"]; got != code {
		t.Fatalf("code = %v, ожидался %s: %s", got, code, r.body)
	}
}

func TestRouters_CreateGetList(t *testing.T) {
	f := newFixture(t)
	body := jsonOf(t, map[string]any{"name": rtName, "host": " 198.51.100.10 ", "password": rtGoodPW})
	key := rkey("create")
	r := f.do(t, call{method: "POST", path: "/v1/routers", body: body, headers: write(key)})
	if r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	m := r.json(t)
	id := m["id"].(string)
	if m["name"] != rtName || m["host"] != "198.51.100.10" || m["port"] != float64(22) || m["username"] != "admin" ||
		m["state"] != "unchecked" || m["password_state"] != "set" || m["legacy_ssh"] != false || m["host_key_fingerprint"] != nil {
		t.Fatalf("ответ: %s", r.body)
	}
	if _, has := m["password"]; has || strings.Contains(string(r.body), rtGoodPW) {
		t.Fatalf("пароль в ответе: %s", r.body)
	}
	// Повтор с тем же ключом и телом — тот же ответ, роутер один.
	again := f.do(t, call{method: "POST", path: "/v1/routers", body: body, headers: write(key)})
	if again.status != 201 || again.json(t)["id"] != id {
		t.Fatalf("повтор: %d %s", again.status, again.body)
	}
	// Тот же ключ с другим телом — конфликт.
	other := jsonOf(t, map[string]any{"name": rtName, "host": "198.51.100.11"})
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers", body: other, headers: write(key)}), 409, "conflict")
	// Такая же пара адрес+порт под новым ключом.
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers", body: body, headers: write(rkey("create"))}), 409, "duplicate_router")
	// Тот же адрес на другом порту — отдельный роутер.
	ported := jsonOf(t, map[string]any{"name": rtName, "host": "198.51.100.10", "port": 2222, "username": rtUser})
	if r := f.do(t, call{method: "POST", path: "/v1/routers", body: ported, headers: write(rkey("create"))}); r.status != 201 ||
		r.json(t)["port"] != float64(2222) || r.json(t)["username"] != rtUser {
		t.Fatalf("другой порт: %d %s", r.status, r.body)
	}

	if got := f.rget(t, id); got["id"] != id || got["state"] != "unchecked" {
		t.Fatalf("GET: %v", got)
	}
	list := f.do(t, call{method: "GET", path: "/v1/routers?limit=1"}).json(t)
	items := list["items"].([]any)
	if len(items) != 1 || list["next_cursor"] != id {
		t.Fatalf("первая страница: %v", list)
	}
	next := f.do(t, call{method: "GET", path: "/v1/routers?limit=1&cursor=" + id}).json(t)
	if len(next["items"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatalf("вторая страница: %v", next)
	}
	byState := f.do(t, call{method: "GET", path: "/v1/routers?state=unchecked&q=198.51.100"}).json(t)["items"].([]any)
	if len(byState) != 1 {
		t.Fatalf("фильтр: %d", len(byState))
	}
	if got := f.do(t, call{method: "GET", path: "/v1/routers?state=no_password"}).json(t)["items"].([]any); len(got) != 1 {
		t.Fatalf("no_password: %d", len(got))
	}
	// Нет ни одного обращения к роутерам: создание и чтение с роутером не связаны.
	if f.rt.server().Connections() != 0 {
		t.Fatal("создание подключалось к роутеру")
	}
}

func TestRouters_Validation(t *testing.T) {
	f := newFixture(t)
	long := strings.Repeat("я", 121)
	for name, tc := range map[string]map[string]any{
		"имя хоста":        {"name": "n", "host": "router.example"},
		"метаданные":       {"name": "n", "host": "169.254.169.254"},
		"IPv6":             {"name": "n", "host": "2001:db8::1"},
		"с портом в host":  {"name": "n", "host": "198.51.100.1:22"},
		"нет host":         {"name": "n"},
		"пустое название":  {"name": "", "host": "198.51.100.1"},
		"длинное название": {"name": long, "host": "198.51.100.1"},
		"порт 0":           {"name": "n", "host": "198.51.100.1", "port": 0},
		"порт 70000":       {"name": "n", "host": "198.51.100.1", "port": 70000},
		"порт отрицат.":    {"name": "n", "host": "198.51.100.1", "port": -1},
		"логин с пробелом": {"name": "n", "host": "198.51.100.1", "username": "a b"},
		"длинный пароль":   {"name": "n", "host": "198.51.100.1", "password": strings.Repeat("x", 129)},
	} {
		r := f.do(t, call{method: "POST", path: "/v1/routers", body: jsonOf(t, tc), headers: write(rkey("create"))})
		if r.status != 400 || r.json(t)["code"] != "validation_failed" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
			continue
		}
		// Значения полей в сообщение не попадают.
		for _, leak := range []string{"router.example", "169.254", "2001:db8", long, "198.51.100.1"} {
			if strings.Contains(string(r.body), leak) {
				t.Errorf("%s: в ответе есть %q", name, leak)
			}
		}
	}
	ok := jsonOf(t, map[string]any{"name": "n", "host": "198.51.100.1"})
	for name, c := range map[string]call{
		"нет X-Actor":        {method: "POST", path: "/v1/routers", body: ok, headers: map[string]string{"Idempotency-Key": rkey("create")}},
		"нет ключа":          {method: "POST", path: "/v1/routers", body: ok, headers: map[string]string{"X-Actor": "admin.test"}},
		"плохой X-Actor":     {method: "POST", path: "/v1/routers", body: ok, headers: map[string]string{"X-Actor": "a b", "Idempotency-Key": rkey("create")}},
		"плохой ключ":        {method: "POST", path: "/v1/routers", body: ok, headers: map[string]string{"X-Actor": "admin.test", "Idempotency-Key": "BAD KEY"}},
		"не JSON":            {method: "POST", path: "/v1/routers", body: "не json", headers: write(rkey("create"))},
		"плохой id в пути":   {method: "GET", path: "/v1/routers/not-a-uuid"},
		"плохой id check":    {method: "POST", path: "/v1/routers/not-a-uuid/check", headers: write(rkey("check"))},
		"плохой cursor":      {method: "GET", path: "/v1/routers?cursor=%21"},
		"плохой state":       {method: "GET", path: "/v1/routers?state=weird"},
		"плохой limit":       {method: "GET", path: "/v1/routers?limit=0"},
		"слишком длинный q":  {method: "GET", path: "/v1/routers?q=" + strings.Repeat("a", 200)},
		"плохой id credent.": {method: "PUT", path: "/v1/routers/not-a-uuid/credentials", body: `{"username":"u"}`, headers: write(rkey("cred"))},
	} {
		if r := f.do(t, c); r.status != 400 || r.json(t)["code"] != "validation_failed" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Без токена — 401.
	if r := f.do(t, call{method: "GET", path: "/v1/routers", auth: "none"}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/routers", auth: "wrong-example-token"}); r.status != 401 {
		t.Errorf("чужой токен: %d", r.status)
	}
	if items := f.do(t, call{method: "GET", path: "/v1/routers"}).json(t)["items"].([]any); len(items) != 0 {
		t.Fatalf("после отказов в реестре %d роутеров", len(items))
	}
}

func TestRouters_NotFound(t *testing.T) {
	f := newFixture(t)
	const missing = "01900000-0000-7000-8000-000000000001"
	for name, c := range map[string]call{
		"GET":         {method: "GET", path: "/v1/routers/" + missing},
		"PATCH":       {method: "PATCH", path: "/v1/routers/" + missing, body: `{"name":"n"}`, headers: write(rkey("patch"))},
		"DELETE":      {method: "DELETE", path: "/v1/routers/" + missing, headers: write(rkey("delete"))},
		"credentials": {method: "PUT", path: "/v1/routers/" + missing + "/credentials", body: `{"username":"u"}`, headers: write(rkey("cred"))},
		"check":       {method: "POST", path: "/v1/routers/" + missing + "/check", headers: write(rkey("check"))},
		"accept":      {method: "POST", path: "/v1/routers/" + missing + "/host-key/accept", body: jsonOf(t, map[string]any{"fingerprint": "SHA256:" + strings.Repeat("A", 43)}), headers: write(rkey("accept"))},
	} {
		if r := f.do(t, c); r.status != 404 || r.json(t)["code"] != "router_not_found" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	if f.rt.server().Connections() != 0 {
		t.Fatal("подключения к роутеру для несуществующего id")
	}
}

func TestRouters_CheckOK(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.20", rtGoodPW)
	r := f.rcheck(t, id)
	if r.status != 200 {
		t.Fatalf("проверка: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["outcome"] != "ok" || m["state"] != "ok" || m["identity"] != "router-example-1" || m["model"] != "RB750Gr3" ||
		m["ros_version"] != "7.14.3 (stable)" || m["uptime_seconds"] != float64(3*86400+4*3600+5*60+6) || m["error_code"] != nil {
		t.Fatalf("ответ: %s", r.body)
	}
	fp := f.rt.server().HostKeyFingerprint()
	if m["fingerprint"] != fp {
		t.Fatalf("отпечаток в ответе: %v", m["fingerprint"])
	}
	got := f.rget(t, id)
	if got["state"] != "ok" || got["host_key_fingerprint"] != fp || got["last_ok_at"] == nil || got["last_attempt_at"] == nil || got["identity"] != "router-example-1" {
		t.Fatalf("роутер после проверки: %v", got)
	}
	// Ровно три команды чтения, одна парольная попытка.
	if strings.Join(f.rt.commands(), "|") != "/system identity print|/system resource print|/system routerboard print" {
		t.Fatalf("команды: %q", f.rt.commands())
	}
	if am := f.rt.server().AuthMethods(); len(am) != 1 || am[0] != "password" {
		t.Fatalf("попытки входа: %v", am)
	}
	// Аудит: проверка и запоминание отпечатка, без значений.
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=20"})
	acts := auditActions(t, audit)
	for _, want := range []string{"router_create:ok", "router_check:ok", "router_host_key_pinned:ok"} {
		if !strings.Contains(acts, want) {
			t.Errorf("в аудите нет %s: %s", want, acts)
		}
	}
	// Минимальный интервал: сразу повторить нельзя.
	too := f.rcheck(t, id)
	wantProblem(t, too, 429, "too_soon")
	if secs, err := strconv.Atoi(too.header.Get("Retry-After")); err != nil || secs < 1 || secs > 60 {
		t.Fatalf("Retry-After = %q", too.header.Get("Retry-After"))
	}
	if f.rt.server().Connections() != 1 {
		t.Fatalf("при too_soon было подключение: %d", f.rt.server().Connections())
	}
	f.rt.advance(61 * time.Second)
	if r := f.rcheck(t, id); r.status != 200 {
		t.Fatalf("после интервала: %d %s", r.status, r.body)
	}
}

func auditActions(t *testing.T, r reply) string {
	t.Helper()
	var parts []string
	for _, it := range r.json(t)["items"].([]any) {
		e := it.(map[string]any)
		parts = append(parts, fmt.Sprintf("%v:%v", e["action"], e["result"]))
	}
	return strings.Join(parts, ",")
}

func TestRouters_CheckIdempotentReplay(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.21", rtGoodPW)
	key := rkey("check")
	first := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/check", headers: write(key)})
	second := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/check", headers: write(key)})
	if first.status != 200 || second.status != 200 || string(first.body) != string(second.body) {
		t.Fatalf("повтор: %d/%d", first.status, second.status)
	}
	if f.rt.server().Connections() != 1 {
		t.Fatalf("повтор с тем же ключом снова подключался: %d", f.rt.server().Connections())
	}
}

func TestRouters_NoPasswordNeverConnects(t *testing.T) {
	f := newFixture(t)
	for _, pw := range []string{"", "a", "abc"} {
		id := f.rcreate(t, "198.51.100."+strconv.Itoa(30+len(pw)), pw)
		m := f.rget(t, id)
		if m["state"] != "no_password" || m["password_state"] != "none" {
			t.Fatalf("пароль %q: %v", pw, m)
		}
		wantProblem(t, f.rcheck(t, id), 409, "router_no_password")
	}
	if f.rt.server().Connections() != 0 || len(f.rt.commands()) != 0 {
		t.Fatal("к роутерам без пароля подключались")
	}
}

func TestRouters_WrongPasswordPausesAndCredentialsUnpause(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.40", rtOtherPW)
	r := f.rcheck(t, id)
	if r.status != 200 {
		t.Fatalf("проверка: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["outcome"] != "failed" || m["error_code"] != "auth_failed" || m["state"] != "paused" {
		t.Fatalf("итог: %s", r.body)
	}
	got := f.rget(t, id)
	if got["state"] != "paused" || got["paused_reason"] != "auth_failed" || got["host_key_fingerprint"] != nil {
		t.Fatalf("роутер: %v", got)
	}
	// Ровно одна парольная попытка за всё время.
	if am := f.rt.server().AuthMethods(); len(am) != 1 {
		t.Fatalf("попыток входа %d", len(am))
	}
	for i := 0; i < 3; i++ {
		f.rt.advance(time.Hour)
		wantProblem(t, f.rcheck(t, id), 409, "router_paused")
	}
	if f.rt.server().Connections() != 1 {
		t.Fatalf("на паузе подключались: %d", f.rt.server().Connections())
	}
	// Смена пароля снимает паузу.
	put := f.do(t, call{method: "PUT", path: "/v1/routers/" + id + "/credentials", body: jsonOf(t, map[string]any{"password": rtGoodPW}), headers: write(rkey("cred"))})
	if put.status != 200 || put.json(t)["state"] != "unchecked" || put.json(t)["password_state"] != "set" || strings.Contains(string(put.body), rtGoodPW) {
		t.Fatalf("смена пароля: %d %s", put.status, put.body)
	}
	if r := f.rcheck(t, id); r.status != 200 || r.json(t)["outcome"] != "ok" {
		t.Fatalf("проверка с новым паролем: %d %s", r.status, r.body)
	}
}

func TestRouters_HostKeyMismatchAndAccept(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.50", rtGoodPW)
	if r := f.rcheck(t, id); r.status != 200 || r.json(t)["outcome"] != "ok" {
		t.Fatalf("первая проверка: %d %s", r.status, r.body)
	}
	oldFP := f.rt.server().HostKeyFingerprint()
	f.rt.swapHostKey()
	newFP := f.rt.server().HostKeyFingerprint()
	f.rt.advance(2 * time.Minute)
	r := f.rcheck(t, id)
	m := r.json(t)
	if r.status != 200 || m["outcome"] != "failed" || m["error_code"] != "host_key_mismatch" || m["state"] != "paused" || m["fingerprint"] != newFP {
		t.Fatalf("несовпадение: %d %s", r.status, r.body)
	}
	got := f.rget(t, id)
	if got["paused_reason"] != "host_key_mismatch" || got["host_key_fingerprint"] != oldFP || got["host_key_pending"] != newFP {
		t.Fatalf("роутер: %v", got)
	}
	// Пароль на роутер с другим ключом не отправлялся.
	if am := f.rt.server().AuthMethods(); len(am) != 0 {
		t.Fatalf("пароль отправлен на хост с другим ключом: %v", am)
	}
	f.rt.advance(time.Hour)
	wantProblem(t, f.rcheck(t, id), 409, "router_paused")

	accept := func(fp string) reply {
		return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/host-key/accept", body: jsonOf(t, map[string]any{"fingerprint": fp}), headers: write(rkey("accept"))})
	}
	wantProblem(t, accept("SHA256:"+strings.Repeat("A", 43)), 400, "validation_failed")
	wantProblem(t, accept("not-a-fingerprint"), 400, "validation_failed")
	if f.rget(t, id)["state"] != "paused" {
		t.Fatal("пауза снята без принятия")
	}
	ok := accept(newFP)
	if ok.status != 200 || ok.json(t)["state"] != "unchecked" || ok.json(t)["host_key_fingerprint"] != newFP || ok.json(t)["host_key_pending"] != nil {
		t.Fatalf("принятие: %d %s", ok.status, ok.body)
	}
	wantProblem(t, accept(newFP), 409, "conflict")
	if r := f.rcheck(t, id); r.status != 200 || r.json(t)["outcome"] != "ok" {
		t.Fatalf("проверка после принятия: %d %s", r.status, r.body)
	}
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=50"}))
	for _, want := range []string{"router_host_key_accept:ok", "router_check:error"} {
		if !strings.Contains(acts, want) {
			t.Errorf("в аудите нет %s: %s", want, acts)
		}
	}
}

func TestRouters_CheckTimeout(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.60", rtGoodPW)
	f.rt.setOutput("/system resource print", sshxtest.Reply{Hang: true})
	r := f.rcheck(t, id)
	wantProblem(t, r, 504, "ssh_timeout")
	got := f.rget(t, id)
	if got["state"] != "unreachable" || got["last_error_code"] != "timeout" {
		t.Fatalf("после таймаута: %v", got)
	}
	// Таймаут не ставит роутер на паузу: после интервала можно повторить.
	f.rt.setOutput("/system resource print", sshxtest.Reply{Stdout: []byte(rtResourceOut)})
	f.rt.advance(2 * time.Minute)
	if r := f.rcheck(t, id); r.status != 200 || r.json(t)["outcome"] != "ok" {
		t.Fatalf("после таймаута: %d %s", r.status, r.body)
	}
}

func TestRouters_CommandFailureIsResult(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.61", rtGoodPW)
	f.rt.setOutput("/system identity print", sshxtest.Reply{Exit: 1})
	r := f.rcheck(t, id)
	if r.status != 200 || r.json(t)["outcome"] != "failed" || r.json(t)["error_code"] != "command_failed" || r.json(t)["state"] != "unreachable" {
		t.Fatalf("итог: %d %s", r.status, r.body)
	}
}

func TestRouters_Credentials(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.70", rtGoodPW)
	put := func(body map[string]any) reply {
		return f.do(t, call{method: "PUT", path: "/v1/routers/" + id + "/credentials", body: jsonOf(t, body), headers: write(rkey("cred"))})
	}
	// Только логин — пароль остаётся.
	r := put(map[string]any{"username": "new-user-example"})
	if r.status != 200 || r.json(t)["username"] != "new-user-example" || r.json(t)["password_state"] != "set" {
		t.Fatalf("логин: %d %s", r.status, r.body)
	}
	// Пустой пароль стирает старый.
	r = put(map[string]any{"password": ""})
	if r.status != 200 || r.json(t)["state"] != "no_password" || r.json(t)["password_state"] != "none" {
		t.Fatalf("очистка: %d %s", r.status, r.body)
	}
	wantProblem(t, f.rcheck(t, id), 409, "router_no_password")
	// Заглушка — то же самое.
	r = put(map[string]any{"password": "xyz"})
	if r.status != 200 || r.json(t)["state"] != "no_password" {
		t.Fatalf("заглушка: %d %s", r.status, r.body)
	}
	// Недопустимое.
	for name, body := range map[string]map[string]any{
		"пустое тело":      {},
		"длинный пароль":   {"password": strings.Repeat("x", 129)},
		"логин с пробелом": {"username": "a b"},
	} {
		if r := put(body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Новый годный пароль возвращает роутер в работу.
	r = put(map[string]any{"password": rtGoodPW})
	if r.status != 200 || r.json(t)["state"] != "unchecked" {
		t.Fatalf("новый пароль: %d %s", r.status, r.body)
	}
	if r := f.rcheck(t, id); r.status != 200 || r.json(t)["outcome"] != "ok" {
		t.Fatalf("проверка: %d %s", r.status, r.body)
	}
}

func TestRouters_NoSecretKey(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noSecretKey: true})
	body := jsonOf(t, map[string]any{"name": rtName, "host": "198.51.100.80", "password": rtGoodPW})
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers", body: body, headers: write(rkey("create"))}), 503, "secrets_not_configured")
	if items := f.do(t, call{method: "GET", path: "/v1/routers"}).json(t)["items"].([]any); len(items) != 0 {
		t.Fatal("роутер создан без возможности сохранить пароль")
	}
	// Без пароля ключ не нужен; пароль потом задать нельзя.
	id := f.rcreate(t, "198.51.100.80", "")
	put := f.do(t, call{method: "PUT", path: "/v1/routers/" + id + "/credentials", body: jsonOf(t, map[string]any{"password": rtGoodPW}), headers: write(rkey("cred"))})
	wantProblem(t, put, 503, "secrets_not_configured")
	if got := f.rget(t, id); got["state"] != "no_password" {
		t.Fatalf("роутер: %v", got)
	}
	// Очистка и смена логина работают и без ключа.
	if r := f.do(t, call{method: "PUT", path: "/v1/routers/" + id + "/credentials", body: `{"username":"u2"}`, headers: write(rkey("cred"))}); r.status != 200 {
		t.Fatalf("логин без ключа: %d %s", r.status, r.body)
	}
}

func TestRouters_Patch(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.90", rtGoodPW)
	other := f.rcreate(t, "198.51.100.91", "")
	patch := func(rid string, body map[string]any) reply {
		return f.do(t, call{method: "PATCH", path: "/v1/routers/" + rid, body: jsonOf(t, body), headers: write(rkey("patch"))})
	}
	r := patch(id, map[string]any{"name": "Новое название", "legacy_ssh": true, "port": 2200})
	m := r.json(t)
	if r.status != 200 || m["name"] != "Новое название" || m["legacy_ssh"] != true || m["port"] != float64(2200) || m["host"] != "198.51.100.90" {
		t.Fatalf("правка: %d %s", r.status, r.body)
	}
	if r := patch(id, map[string]any{"host": "198.51.100.77"}); r.status != 200 || r.json(t)["host"] != "198.51.100.77" {
		t.Fatalf("смена адреса: %d %s", r.status, r.body)
	}
	wantProblem(t, patch(id, map[string]any{}), 400, "validation_failed")
	wantProblem(t, patch(id, map[string]any{"host": "169.254.169.254"}), 400, "validation_failed")
	wantProblem(t, patch(id, map[string]any{"port": 0}), 400, "validation_failed")
	wantProblem(t, patch(id, map[string]any{"name": ""}), 400, "validation_failed")
	// Занятая пара.
	wantProblem(t, patch(other, map[string]any{"host": "198.51.100.77", "port": 2200}), 409, "duplicate_router")
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=50"}))
	if !strings.Contains(acts, "router_update:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestRouters_Delete(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.95", rtGoodPW)
	key := rkey("delete")
	del := f.do(t, call{method: "DELETE", path: "/v1/routers/" + id, headers: write(key)})
	if del.status != 204 || len(del.body) != 0 {
		t.Fatalf("удаление: %d %s", del.status, del.body)
	}
	if again := f.do(t, call{method: "DELETE", path: "/v1/routers/" + id, headers: write(key)}); again.status != 204 {
		t.Fatalf("повтор с тем же ключом: %d", again.status)
	}
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id}), 404, "router_not_found")
	wantProblem(t, f.do(t, call{method: "DELETE", path: "/v1/routers/" + id, headers: write(rkey("delete"))}), 404, "router_not_found")
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=50"}))
	if !strings.Contains(acts, "router_delete:ok") || !strings.Contains(acts, "router_create:ok") {
		t.Fatalf("аудит: %s", acts)
	}
	// Адрес освободился.
	f.rcreate(t, "198.51.100.95", "")
	if f.rt.server().Connections() != 0 {
		t.Fatal("удаление подключалось к роутеру")
	}
}

func TestRouters_Batch(t *testing.T) {
	f := newFixture(t)
	fresh := f.rcreate(t, "198.51.100.101", rtGoodPW)
	noPw := f.rcreate(t, "198.51.100.102", "")
	paused := f.rcreate(t, "198.51.100.103", rtOtherPW)
	recent := f.rcreate(t, "198.51.100.104", rtGoodPW)
	if r := f.rcheck(t, paused); r.json(t)["state"] != "paused" {
		t.Fatalf("не на паузе: %s", r.body)
	}
	if r := f.rcheck(t, recent); r.status != 200 {
		t.Fatalf("проверка: %s", r.body)
	}
	before := f.rt.server().Connections()
	r := f.rbatch(t, fresh, noPw, paused, recent)
	if r.status != 202 {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["accepted"] != float64(1) || m["skipped_paused"] != float64(1) || m["skipped_no_password"] != float64(1) || m["skipped_too_soon"] != float64(1) {
		t.Fatalf("приём: %s", r.body)
	}
	st := f.waitBatch(t)
	if st["total"] != float64(1) || st["checked"] != float64(1) || st["ok"] != float64(1) || st["failed"] != float64(0) || st["stopped_reason"] != nil || st["finished_at"] == nil {
		t.Fatalf("итог пачки: %v", st)
	}
	if f.rt.server().Connections() != before+1 {
		t.Fatalf("подключений в пачке: %d", f.rt.server().Connections()-before)
	}
	if got := f.rget(t, fresh); got["state"] != "ok" {
		t.Fatalf("роутер из пачки: %v", got)
	}
}

func TestRouters_BatchStopsAfterTwoAuthFailures(t *testing.T) {
	f := newFixture(t)
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = f.rcreate(t, "198.51.100."+strconv.Itoa(110+i), rtOtherPW)
	}
	if r := f.rbatch(t, ids...); r.status != 202 || r.json(t)["accepted"] != float64(4) {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	st := f.waitBatch(t)
	if st["stopped_reason"] != "auth_failed_twice" || st["checked"] != float64(2) || st["failed"] != float64(2) || st["skipped"] != float64(2) {
		t.Fatalf("итог: %v", st)
	}
	if am := f.rt.server().AuthMethods(); len(am) != 2 {
		t.Fatalf("парольных попыток %d, ожидалось 2", len(am))
	}
	paused := 0
	for _, id := range ids {
		if f.rget(t, id)["state"] == "paused" {
			paused++
		}
	}
	if paused != 2 {
		t.Fatalf("на паузе %d, ожидалось 2", paused)
	}
	// Повторная пачка: двое на паузе пропускаются, остальным можно, но они снова неверны — и снова остановка.
	r := f.rbatch(t, ids...)
	if r.status != 202 || r.json(t)["skipped_paused"] != float64(2) || r.json(t)["accepted"] != float64(2) {
		t.Fatalf("повторная пачка: %s", r.body)
	}
	f.waitBatch(t)
}

func TestRouters_BatchValidationAndConflict(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.120", rtGoodPW)
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("01900000-0000-7000-8000-%012d", i+1)
	}
	wantProblem(t, f.rbatch(t), 400, "validation_failed")
	wantProblem(t, f.rbatch(t, many...), 400, "validation_failed")
	wantProblem(t, f.rbatch(t, id, id), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers/check", body: `{"ids":["not-a-uuid"]}`, headers: write(rkey("batch"))}), 400, "validation_failed")
	wantProblem(t, f.rbatch(t, id, "01900000-0000-7000-8000-000000000001"), 404, "router_not_found")
	if f.rt.server().Connections() != 0 {
		t.Fatal("пачка с неизвестным id подключалась")
	}
	// Идёт пачка — вторая отклоняется.
	f.rt.setOutput("/system resource print", sshxtest.Reply{Hang: true})
	if r := f.rbatch(t, id); r.status != 202 {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	wantProblem(t, f.rbatch(t, id), 409, "batch_in_progress")
	if st := f.do(t, call{method: "GET", path: "/v1/routers/check"}).json(t); st["running"] != true {
		t.Fatalf("состояние: %v", st)
	}
	f.waitBatch(t)
}

func TestRouters_ChecksDisabled(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noRouters: true})
	id := f.rcreate(t, "198.51.100.130", rtGoodPW)
	r := f.rcheck(t, id)
	wantProblem(t, r, 501, "not_implemented")
	if r := f.rbatch(t, id); r.status != 501 {
		t.Fatalf("пачка: %d", r.status)
	}
	if st := f.do(t, call{method: "GET", path: "/v1/routers/check"}); st.status != 200 || st.json(t)["running"] != false {
		t.Fatalf("состояние: %d %s", st.status, st.body)
	}
}

// --- импорт ---

func importCSV(f *fixture, t *testing.T, query, csv, key string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/import" + query, body: csv, contentType: "text/csv", headers: write(key)})
}

// Книга Excel приходит в том же теле text/csv: разбор определяет её по сигнатуре zip.
func TestRouters_ImportXLSX(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{maxBody: 256 << 10})
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	cell := func(ref, v string) string { return `<c r="` + ref + `" t="inlineStr"><is><t>` + v + `</t></is></c>` }
	sheet := `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1">` + cell("A1", "Адрес") + cell("B1", "ip") + cell("C1", "Пароль") + `</row>` +
		`<row r="2">` + cell("A2", "Объект example 1") + cell("B2", "198.51.100.151:2200") + cell("C2", rtGoodPW) + `</row>` +
		`</sheetData></worksheet>`
	if _, err := w.Write([]byte(sheet)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	dry := importCSV(f, t, "?dry_run=true", buf.String(), rkey("import-xlsx"))
	if dry.status != 200 {
		t.Fatalf("пробный прогон: %d %s", dry.status, dry.body)
	}
	d := dry.json(t)
	if d["rows"] != float64(1) || d["created"] != float64(1) || len(d["errors"].([]any)) != 0 {
		t.Fatalf("отчёт: %s", dry.body)
	}
	for _, leak := range []string{rtGoodPW, "198.51.100.151", "Объект example"} {
		if strings.Contains(string(dry.body), leak) {
			t.Errorf("в отчёте есть %q", leak)
		}
	}
}

func TestRouters_Import(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{maxBody: 256 << 10})
	csv := "\ufeffАдрес;ip;Пароль;Статус\n" +
		"Объект example 1;198.51.100.141;" + rtGoodPW + ";работает\n" +
		"Объект example 2;198.51.100.142:2222;;\n" +
		"Объект example 3;198.51.100.143;ab;\n" +
		";198.51.100.144;" + rtGoodPW + ";\n" +
		"Объект example 5;router.example;" + rtGoodPW + ";\n" +
		"Объект example 6;198.51.100.141;" + rtGoodPW + ";\n"

	dry := importCSV(f, t, "?dry_run=true", csv, rkey("import"))
	if dry.status != 200 {
		t.Fatalf("пробный прогон: %d %s", dry.status, dry.body)
	}
	d := dry.json(t)
	if d["dry_run"] != true || d["rows"] != float64(6) || d["created"] != float64(3) || d["skipped"] != float64(0) || d["updated"] != float64(0) {
		t.Fatalf("отчёт: %s", dry.body)
	}
	errs := d["errors"].([]any)
	codes := map[float64]string{}
	for _, e := range errs {
		em := e.(map[string]any)
		codes[em["line"].(float64)] = em["code"].(string)
	}
	if len(codes) != 3 || codes[5] != "name_required" || codes[6] != "host_invalid" || codes[7] != "duplicate_in_file" {
		t.Fatalf("ошибки: %v", codes)
	}
	// В отчёте нет значений из файла.
	for _, leak := range []string{rtGoodPW, "198.51.100.14", "router.example", "Объект example"} {
		if strings.Contains(string(dry.body), leak) {
			t.Errorf("в отчёте есть %q", leak)
		}
	}
	if items := f.do(t, call{method: "GET", path: "/v1/routers"}).json(t)["items"].([]any); len(items) != 0 {
		t.Fatalf("пробный прогон записал %d роутеров", len(items))
	}
	if acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?limit=50"})); strings.Contains(acts, "router_import") {
		t.Fatalf("пробный прогон попал в аудит: %s", acts)
	}

	key := rkey("import")
	real := importCSV(f, t, "", csv, key)
	if real.status != 200 || real.json(t)["created"] != float64(3) || real.json(t)["dry_run"] != false {
		t.Fatalf("импорт: %d %s", real.status, real.body)
	}
	items := f.do(t, call{method: "GET", path: "/v1/routers"}).json(t)["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("в реестре %d роутеров", len(items))
	}
	states := map[string]int{}
	for _, it := range items {
		m := it.(map[string]any)
		states[m["state"].(string)]++
		if m["username"] != "admin" || strings.Contains(fmt.Sprint(m), rtGoodPW) {
			t.Fatalf("роутер из импорта: %v", m)
		}
	}
	if states["unchecked"] != 1 || states["no_password"] != 2 {
		t.Fatalf("состояния: %v", states)
	}
	// Повтор с тем же ключом — тот же ответ без повторной записи; новый ключ — всё пропущено.
	if again := importCSV(f, t, "", csv, key); again.status != 200 || string(again.body) != string(real.body) {
		t.Fatalf("повтор: %d %s", again.status, again.body)
	}
	skip := importCSV(f, t, "", csv, rkey("import"))
	if skip.json(t)["created"] != float64(0) || skip.json(t)["skipped"] != float64(3) {
		t.Fatalf("повторный импорт: %s", skip.body)
	}
	// С update обновляются названия; заглушка пароля существующий пароль не стирает.
	upd := importCSV(f, t, "?update=true", csv, rkey("import"))
	if upd.json(t)["updated"] != float64(3) || upd.json(t)["created"] != float64(0) {
		t.Fatalf("импорт с update: %s", upd.body)
	}
	// Подключений к роутерам импорт не делает.
	if f.rt.server().Connections() != 0 {
		t.Fatal("импорт подключался к роутерам")
	}
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}))
	if !strings.Contains(acts, "router_import:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestRouters_ImportLimitsAndFormat(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{maxBody: 256 << 10})
	rows := func(n int) string {
		var b strings.Builder
		b.WriteString("name,host\n")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "O%d,10.%d.%d.1\n", i, i/250, i%250)
		}
		return b.String()
	}
	if r := importCSV(f, t, "?dry_run=true", rows(500), rkey("import")); r.status != 200 || r.json(t)["rows"] != float64(500) {
		t.Fatalf("500 строк: %d %s", r.status, r.body)
	}
	wantProblem(t, importCSV(f, t, "?dry_run=true", rows(501), rkey("import")), 400, "validation_failed")
	wantProblem(t, importCSV(f, t, "", "", rkey("import")), 400, "validation_failed")
	wantProblem(t, importCSV(f, t, "", "Адрес;Пароль\nОбъект;x\n", rkey("import")), 400, "validation_failed")
	huge := "name,host\n" + strings.Repeat("O,10.0.0.1\n", 30000)
	if r := importCSV(f, t, "", huge, rkey("import")); r.status != 413 || r.json(t)["code"] != "payload_too_large" {
		t.Fatalf("большой файл: %d", r.status)
	}
	// Заголовки и разделители: запятая, регистр, пробелы.
	if r := importCSV(f, t, "", " Name , Host , Username \nОбъект,198.51.100.150,user-example\n", rkey("import")); r.status != 200 || r.json(t)["created"] != float64(1) {
		t.Fatalf("запятая: %d %s", r.status, r.body)
	}
	if got := f.do(t, call{method: "GET", path: "/v1/routers?q=198.51.100.150"}).json(t)["items"].([]any); len(got) != 1 || got[0].(map[string]any)["username"] != "user-example" {
		t.Fatalf("логин из файла: %v", got)
	}
	noActor := f.do(t, call{method: "POST", path: "/v1/routers/import", body: "name,host\nO,10.9.9.9\n", contentType: "text/csv", headers: map[string]string{"Idempotency-Key": rkey("import")}})
	if noActor.status != 400 {
		t.Fatalf("без X-Actor: %d", noActor.status)
	}
}

func TestRouters_ImportNeedsSecretKeyOnlyForPasswords(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{maxBody: 256 << 10, noSecretKey: true})
	withPw := "name,host,password\nОбъект," + "198.51.100.160," + rtGoodPW + "\n"
	wantProblem(t, importCSV(f, t, "", withPw, rkey("import")), 503, "secrets_not_configured")
	if items := f.do(t, call{method: "GET", path: "/v1/routers"}).json(t)["items"].([]any); len(items) != 0 {
		t.Fatalf("создано %d роутеров", len(items))
	}
	if r := importCSV(f, t, "?dry_run=true", withPw, rkey("import")); r.status != 200 || r.json(t)["created"] != float64(1) {
		t.Fatalf("пробный прогон без ключа: %d %s", r.status, r.body)
	}
	if r := importCSV(f, t, "", "name,host\nОбъект,198.51.100.161\n", rkey("import")); r.status != 200 || r.json(t)["created"] != float64(1) {
		t.Fatalf("без паролей: %d %s", r.status, r.body)
	}
}

// TestRouters_NothingSensitiveLeaks — пароль не попадает ни в ответы, ни в журнал, ни в метрики, ни в аудит; адреса,
// названия и логины — ни в журнал, ни в метрики, ни в аудит.
func TestRouters_NothingSensitiveLeaks(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{maxBody: 256 << 10})
	var bodies []string
	keep := func(r reply) reply { bodies = append(bodies, string(r.body)); return r }

	good := f.rcreate(t, "198.51.100.170", rtGoodPW)
	bad := f.rcreate(t, "198.51.100.171", rtOtherPW)
	keep(f.rcheck(t, good))
	keep(f.rcheck(t, bad))
	keep(f.rcheck(t, bad)) // 409 router_paused
	keep(f.do(t, call{method: "PUT", path: "/v1/routers/" + bad + "/credentials", body: jsonOf(t, map[string]any{"password": rtGoodPW}), headers: write(rkey("cred"))}))
	keep(f.do(t, call{method: "GET", path: "/v1/routers?limit=100"}))
	keep(f.do(t, call{method: "GET", path: "/v1/routers/" + good}))
	keep(importCSV(f, t, "", "name,host,password\n"+rtName+",198.51.100.172,"+rtGoodPW+"\n", rkey("import")))
	keep(f.do(t, call{method: "POST", path: "/v1/routers", body: jsonOf(t, map[string]any{"name": rtName, "host": "198.51.100.170", "password": rtGoodPW}), headers: write(rkey("create"))}))
	keep(f.do(t, call{method: "POST", path: "/v1/routers", body: jsonOf(t, map[string]any{"name": rtName, "host": "169.254.169.254", "password": rtGoodPW}), headers: write(rkey("create"))}))
	keep(f.rbatch(t, good, bad))
	f.waitBatch(t)

	for _, b := range bodies {
		for _, pw := range []string{rtGoodPW, rtOtherPW} {
			if strings.Contains(b, pw) {
				t.Errorf("пароль в ответе: %.200s", b)
			}
		}
	}
	var all strings.Builder
	all.WriteString(f.logs.String())
	all.WriteString(string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body))
	all.WriteString(string(f.do(t, call{method: "GET", path: "/v1/audit?limit=500"}).body))
	text := all.String()
	for _, secret := range []string{rtGoodPW, rtOtherPW, "198.51.100.17", rtName, rtUser} {
		if strings.Contains(text, secret) {
			i := strings.Index(text, secret)
			lo, hi := max(0, i-80), min(len(text), i+80)
			t.Errorf("в журнале, метриках или аудите есть %q: …%s…", secret, text[lo:hi])
		}
	}
	// Метрика проверок есть, и в ней только коды результата.
	metricsText := string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body)
	if !strings.Contains(metricsText, `pc_admin_router_checks_total{result="ok"}`) || !strings.Contains(metricsText, `pc_admin_router_checks_total{result="auth_failed"}`) {
		t.Errorf("нет метрики проверок роутеров")
	}
}
