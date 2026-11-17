package httpapi

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
)

// Выдуманные значения: ни в аудит, ни в журнал, ни в метрики они попадать не должны.
const (
	wrLeaseAddr = "192.0.2.10"
	wrLeaseMAC  = "AA:BB:CC:00:00:01"
	wrFinger    = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	wrNoID      = "0192c3a4-5b6c-7d8e-9f00-112233445566"
)

// fakeRouterWriter — исполнитель записи с заданным итогом: проверяет слой HTTP (разбор, идемпотентность, ответы).
type fakeRouterWriter struct {
	mu    sync.Mutex
	calls int
	out   routers.WriteOutcome
	err   error
	batch routers.BatchAccepted
}

func (w *fakeRouterWriter) call() (routers.WriteOutcome, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return w.out, w.err
}

func (w *fakeRouterWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

func (w *fakeRouterWriter) DHCPLease(context.Context, routers.Who, string, domain.DHCPLeaseRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) NATForward(context.Context, routers.Who, string, domain.NATForwardRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) FilterRule(context.Context, routers.Who, string, domain.FilterRuleRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) AddressEntry(context.Context, routers.Who, string, domain.AddrEntryRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) DisableServices(context.Context, routers.Who, string, domain.DisableServicesRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) InstallAccess(context.Context, routers.Who, string) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) RestrictSSH(context.Context, routers.Who, string, string, bool) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) ConfirmRestrictSSH(context.Context, routers.Who, string) (routers.WriteOutcome, error) {
	return w.call()
}

func (w *fakeRouterWriter) StartInstallBatch(context.Context, routers.Who, []string) (routers.BatchAccepted, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return w.batch, w.err
}

func (w *fakeRouterWriter) InstallBatchStatus() routers.BatchStatus {
	return routers.BatchStatus{Kind: "install", Total: 2, Checked: 2, OK: 1, Failed: 1, StoppedReason: "install_failed"}
}

func leaseBody(t *testing.T) string {
	return jsonOf(t, map[string]any{"action": "make_static", "address": wrLeaseAddr, "mac_address": wrLeaseMAC})
}

func (f *fixture) lease(t *testing.T, id, body, key string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/dhcp/lease-action", body: body, headers: write(key)})
}

// auditN — сколько записей аудита по роутеру с действием action (и результатом, если он задан).
func (f *fixture) auditN(t *testing.T, id, action, result string) int {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=100"})
	n := 0
	for _, it := range r.json(t)["items"].([]any) {
		e := it.(map[string]any)
		if e["action"] == action && (result == "" || e["result"] == result) {
			n++
		}
	}
	return n
}

func TestRouterWrite_GuardOffDoesNotConnect(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.101", rtGoodPW)
	wantProblem(t, f.lease(t, id, leaseBody(t), rkey("lease")), 403, "forbidden_by_guard")
	if n := f.rt.server().Connections(); n != 0 {
		t.Fatalf("отказ защиты записи подключался к роутеру: %d", n)
	}
	if n := f.auditN(t, id, "router_dhcp_lease", "denied"); n != 1 {
		t.Fatalf("записей аудита об отказе: %d, ожидалась одна", n)
	}
	// Состояние роутера в ответе: запись защищена по умолчанию, доступ — по паролю.
	m := f.rget(t, id)
	if m["read_only"] != true || m["access_mode"] != "password" || m["restrict_ssh"] != "none" || m["access_fingerprint"] != nil {
		t.Fatalf("поля записи у нового роутера: %v", m)
	}
}

func TestRouterWrite_ReadOnlyThenCommandRejected(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{routerWriteAll: true})
	id := f.rcreate(t, "198.51.100.102", rtGoodPW)
	// Режим all, но роутер защищён (read_only по умолчанию).
	wantProblem(t, f.lease(t, id, leaseBody(t), rkey("lease")), 403, "forbidden_by_guard")

	r := f.do(t, call{method: "PATCH", path: "/v1/routers/" + id, body: jsonOf(t, map[string]any{"read_only": false}), headers: write(rkey("patch"))})
	if r.status != 200 || r.json(t)["read_only"] != false {
		t.Fatalf("снятие защиты: %d %s", r.status, r.body)
	}
	if n := f.auditN(t, id, "router_update", "ok"); n != 1 {
		t.Fatalf("аудит правки: %d", n)
	}
	// Поддельный роутер не знает команд проверки: отказ команды — 502, запись не выполнена; аудит ровно один.
	r = f.lease(t, id, leaseBody(t), rkey("lease"))
	if r.status != 502 {
		t.Fatalf("отказ команды роутера: %d %s", r.status, r.body)
	}
	if n := f.auditN(t, id, "router_dhcp_lease", ""); n != 2 { // denied от первой попытки + итог этой
		t.Fatalf("записей аудита: %d, ожидалось две (отказ защиты и итог)", n)
	}
	for _, b := range []string{rtGoodPW, "198.51.100.102"} {
		if strings.Contains(string(r.body), b) {
			t.Fatalf("ответ содержит значение, которого в нём быть не должно")
		}
	}
}

func TestRouterWrite_Validation(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.103", rtGoodPW)
	for name, body := range map[string]string{
		"без адреса": jsonOf(t, map[string]any{"action": "delete", "mac_address": wrLeaseMAC}),
		"без MAC":    jsonOf(t, map[string]any{"action": "delete", "address": wrLeaseAddr}),
		"неизвестное действие": jsonOf(t, map[string]any{"action": "wipe", "address": wrLeaseAddr, "mac_address": wrLeaseMAC}),
		"add без параметров":   jsonOf(t, map[string]any{"action": "add"}),
		"кавычка в сервере":    jsonOf(t, map[string]any{"action": "add", "address": "192.168.1.10", "mac_address": "AA:BB:CC:DD:EE:FF", "server": "a\"b"}),
	} {
		if r := f.lease(t, id, body, rkey("lease")); r.status != 400 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	nat := func(body map[string]any) reply {
		return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/nat/forward", body: jsonOf(t, body), headers: write(rkey("nat"))})
	}
	// Порт управления роутером (и порт SSH из реестра) пробрасывать нельзя — до всякой защиты и без подключения.
	wantProblem(t, nat(map[string]any{"action": "add", "protocol": "tcp", "dst_port": "22", "to_address": "192.168.1.10"}), 400, "validation_failed")
	wantProblem(t, nat(map[string]any{"action": "add", "protocol": "tcp", "dst_port": "8000-8300", "to_address": "192.168.1.10"}), 400, "validation_failed")
	wantProblem(t, nat(map[string]any{"action": "add", "protocol": "tcp", "dst_port": "8080", "to_address": "8.8.8.8"}), 400, "validation_failed")
	wantProblem(t, nat(map[string]any{"action": "add", "protocol": "tcp", "dst_port": "abc", "to_address": "192.168.1.10"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/services/disable", body: jsonOf(t, map[string]any{"services": []string{"ssh"}}),
		headers: write(rkey("svc"))}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/access/restrict-ssh", body: jsonOf(t, map[string]any{"confirm": "yes"}),
		headers: write(rkey("restrict"))}), 400, "validation_failed")
	// Без Idempotency-Key.
	r := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/dhcp/lease-action", body: leaseBody(t), headers: map[string]string{"X-Actor": "admin"}})
	if r.status != 400 {
		t.Fatalf("без ключа идемпотентности: %d %s", r.status, r.body)
	}
	if n := f.rt.server().Connections(); n != 0 {
		t.Fatalf("проверка запроса подключалась к роутеру: %d", n)
	}
}

func TestRouterWrite_ResultsAndErrors(t *testing.T) {
	cases := []struct {
		name   string
		out    routers.WriteOutcome
		err    error
		status int
		code   string
		audit  int // записей аудита, которые добавляет слой HTTP (исполнитель в тесте ничего не пишет)
	}{
		{"не найдено, аудит не записан", routers.WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotFound, Detail: "аренды нет"}, 409, "write_refused_not_found", 1},
		{"не найдено, аудит уже есть", routers.WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotOwned, Detail: "чужое правило", Audited: true}, 409, "write_refused_not_owned", 0},
		{"снимок", routers.WriteOutcome{}, &routeros.SnapshotError{Err: errors.New("x")}, 502, "snapshot_failed", 0},
		{"проверка", routers.WriteOutcome{}, &routeros.VerifyError{}, 502, "verify_failed", 0},
		{"вход по ключу", routers.WriteOutcome{}, &routers.AccessVerifyError{Cleaned: true}, 502, "access_login_failed", 0},
		{"вход после ограничения", routers.WriteOutcome{}, &routers.RestrictVerifyError{}, 502, "restrict_login_failed", 0},
		{"нет ключей", routers.WriteOutcome{}, routers.ErrKeysNotConfigured, 503, "router_keys_not_configured", 1},
		{"запись не подключена", routers.WriteOutcome{}, routers.ErrWriteDisabled, 501, "not_implemented", 1},
		{"отказ входа", routers.WriteOutcome{}, &routeros.Error{Code: routeros.CodeAuthFailed}, 502, "ssh_auth_failed", 0},
		{"отказ команды", routers.WriteOutcome{}, &routeros.Error{Code: routeros.CodeCommandFailed}, 502, "router_command_failed", 0},
		{"запрет защитой", routers.WriteOutcome{}, &domain.GuardError{Reason: "x"}, 403, "forbidden_by_guard", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := &fakeRouterWriter{out: c.out, err: c.err}
			f := newFixtureOpts(t, fixtureOpts{routerWriter: w})
			r := f.lease(t, wrNoID, leaseBody(t), rkey("lease"))
			wantProblem(t, r, c.status, c.code)
			if n := f.auditN(t, wrNoID, "router_dhcp_lease", ""); n != c.audit {
				t.Fatalf("записей аудита от слоя HTTP: %d, ожидалось %d", n, c.audit)
			}
		})
	}
}

func TestRouterWrite_UnknownOutcomeIsStoredNotRetried(t *testing.T) {
	w := &fakeRouterWriter{err: &routeros.UnknownOutcomeError{Err: errors.New("обрыв")}}
	f := newFixtureOpts(t, fixtureOpts{routerWriter: w})
	key := rkey("lease")
	wantProblem(t, f.lease(t, wrNoID, leaseBody(t), key), 504, "outcome_unknown")
	// Повтор под тем же ключом — тот же ответ, исполнитель второй раз не вызывается (слепого повтора нет).
	wantProblem(t, f.lease(t, wrNoID, leaseBody(t), key), 504, "outcome_unknown")
	if w.count() != 1 {
		t.Fatalf("исполнитель вызван %d раз, ожидался один", w.count())
	}
	if n := f.auditN(t, wrNoID, "router_dhcp_lease", ""); n != 0 {
		t.Fatalf("слой HTTP дописал аудит к итогу, который сервис уже записал: %d", n)
	}
}

func TestRouterWrite_SuccessShapes(t *testing.T) {
	w := &fakeRouterWriter{out: routers.WriteOutcome{Status: domain.WriteApplied, ObjectID: "*1F"}}
	f := newFixtureOpts(t, fixtureOpts{routerWriter: w})

	r := f.lease(t, wrNoID, leaseBody(t), rkey("lease"))
	m := r.json(t)
	if r.status != 200 || m["status"] != "applied" || m["object_id"] != "*1F" || m["router"] == nil {
		t.Fatalf("DHCP: %d %s", r.status, r.body)
	}
	// Повтор с тем же ключом — тот же ответ без вызова исполнителя.
	key := rkey("nat")
	nat := jsonOf(t, map[string]any{"action": "add", "protocol": "tcp", "dst_port": "8080", "to_address": "192.168.1.10", "to_port": 80})
	post := func() reply {
		return f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/nat/forward", body: nat, headers: write(key)})
	}
	first, second := post(), post()
	if first.status != 200 || string(first.body) != string(second.body) || w.count() != 2 {
		t.Fatalf("NAT и повтор: %d/%d, вызовов %d", first.status, second.status, w.count())
	}

	w.out = routers.WriteOutcome{Status: domain.WriteApplied, Items: map[string]string{"telnet": "applied", "ftp": "already_applied"}}
	r = f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/services/disable",
		body: jsonOf(t, map[string]any{"services": []string{"telnet", "ftp"}}), headers: write(rkey("svc"))})
	items, _ := r.json(t)["items"].(map[string]any)
	if r.status != 200 || items["telnet"] != "applied" || items["ftp"] != "already_applied" {
		t.Fatalf("сервисы: %d %s", r.status, r.body)
	}

	w.out = routers.WriteOutcome{Status: domain.WriteApplied, KeyType: "ed25519", Fingerprint: wrFinger, PasswordErased: true}
	r = f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/access/install", headers: write(rkey("install"))})
	m = r.json(t)
	if r.status != 200 || m["key_type"] != "ed25519" || m["fingerprint"] != wrFinger || m["password_erased"] != true {
		t.Fatalf("установка доступа: %d %s", r.status, r.body)
	}

	until := f.rt.clock().Add(5 * 60 * 1e9)
	w.out = routers.WriteOutcome{Status: domain.WritePending, RestrictUntil: &until}
	r = f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/access/restrict-ssh",
		body: jsonOf(t, map[string]any{"confirm": "restrict-ssh"}), headers: write(rkey("restrict"))})
	m = r.json(t)
	if r.status != 200 || m["status"] != "pending_confirmation" || m["restrict_until"] == nil {
		t.Fatalf("ограничение SSH: %d %s", r.status, r.body)
	}

	w.out = routers.WriteOutcome{Status: domain.WriteApplied}
	r = f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/access/restrict-ssh/confirm", headers: write(rkey("confirm"))})
	if r.status != 200 || r.json(t)["status"] != "applied" {
		t.Fatalf("подтверждение: %d %s", r.status, r.body)
	}
}

func TestRouterWrite_InstallBatch(t *testing.T) {
	w := &fakeRouterWriter{batch: routers.BatchAccepted{Accepted: 2, SkippedInstalled: 1}}
	f := newFixtureOpts(t, fixtureOpts{routerWriter: w})
	ids := []string{"0192c3a4-5b6c-7d8e-9f00-000000000001", "0192c3a4-5b6c-7d8e-9f00-000000000002", "0192c3a4-5b6c-7d8e-9f00-000000000003"}
	r := f.do(t, call{method: "POST", path: "/v1/routers/access/install", body: jsonOf(t, map[string]any{"ids": ids}), headers: write(rkey("install-batch"))})
	m := r.json(t)
	if r.status != 202 || m["accepted"] != float64(2) || m["skipped_installed"] != float64(1) {
		t.Fatalf("пачка установки: %d %s", r.status, r.body)
	}
	// Больше десяти — отказ до исполнителя.
	var many []string
	for i := 0; i < 11; i++ {
		many = append(many, strings.Replace(wrNoID, "1122334455", "11223344"+string(rune('0'+i/10))+string(rune('0'+i%10)), 1))
	}
	r = f.do(t, call{method: "POST", path: "/v1/routers/access/install", body: jsonOf(t, map[string]any{"ids": many}), headers: write(rkey("install-batch"))})
	if r.status != 400 {
		t.Fatalf("11 роутеров в пачке: %d %s", r.status, r.body)
	}
	st := f.do(t, call{method: "GET", path: "/v1/routers/access/install"})
	sm := st.json(t)
	if st.status != 200 || sm["kind"] != "install" || sm["stopped_reason"] != "install_failed" {
		t.Fatalf("состояние пачки: %d %s", st.status, st.body)
	}
}

func TestRouterWrite_Disabled(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noRouters: true})
	wantProblem(t, f.lease(t, wrNoID, leaseBody(t), rkey("lease")), 501, "not_implemented")
}

func (w *fakeRouterWriter) SetClientComment(context.Context, routers.Who, string, domain.ClientCommentRequest) (routers.WriteOutcome, error) {
	return w.call()
}

func TestRouterWrite_ClientComment(t *testing.T) {
	w := &fakeRouterWriter{out: routers.WriteOutcome{Status: domain.WriteApplied, ObjectID: "*1A"}}
	f := newFixtureOpts(t, fixtureOpts{routerWriter: w})
	post := func(body map[string]any, key string) reply {
		return f.do(t, call{method: "POST", path: "/v1/routers/" + wrNoID + "/clients/comment", body: jsonOf(t, body), headers: write(key)})
	}
	ok := map[string]any{"mac": "aa:bb:cc:00:00:01", "comment": "Кв. 15 Подъезд 2"}
	r := post(ok, rkey("comment"))
	if m := r.json(t); r.status != 200 || m["status"] != "applied" || m["object_id"] != "*1A" || m["router"] == nil {
		t.Fatalf("итог: %d %s", r.status, r.body)
	}
	// Недопустимое название и MAC отклоняются до исполнителя.
	calls := w.count()
	for name, body := range map[string]map[string]any{
		"кавычка":    {"mac": "AA:BB:CC:00:00:01", "comment": `x"y`},
		"скобка":     {"mac": "AA:BB:CC:00:00:01", "comment": "x[y"},
		"длинное":    {"mac": "AA:BB:CC:00:00:01", "comment": strings.Repeat("я", 121)},
		"плохой MAC": {"mac": "AA:BB", "comment": "x"},
	} {
		wantProblem(t, post(body, rkey("bad")), 400, "validation_failed")
		_ = name
	}
	if w.count() != calls {
		t.Fatal("исполнитель вызван для недопустимого запроса")
	}
	// Отказ защиты роли и обрыв — штатные ответы; повтор под тем же ключом не пишет второй раз.
	w.err = &domain.GuardError{Reason: "роль dev"}
	wantProblem(t, post(ok, rkey("guard")), 403, "forbidden_by_guard")
	w.err = &routeros.UnknownOutcomeError{Err: errors.New("обрыв")}
	key := rkey("unknown")
	before := w.count()
	wantProblem(t, post(ok, key), 504, "outcome_unknown")
	wantProblem(t, post(ok, key), 504, "outcome_unknown")
	if w.count() != before+1 {
		t.Fatalf("слепой повтор записи: %d вызовов", w.count()-before)
	}
}
