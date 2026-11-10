package httpapi

import (
	"context"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Установка платформы 1С с нуля (шаг 10.16c): вид задачи определяет сервер по состоянию машины.

func (f *fixture) setOS(name string) {
	f.ssh.mu.Lock()
	f.ssh.osName = name
	f.ssh.mu.Unlock()
}

func (f *fixture) setFacts(facts string) {
	f.ssh.mu.Lock()
	f.ssh.onecFacts = facts
	f.ssh.mu.Unlock()
}

// noOneCMachine создаёт машину без 1С со свежими списком ПО и состоянием (ОС — по умолчанию Windows 11 Pro).
func (f *fixture) noOneCMachine(t *testing.T, ip string) string {
	t.Helper()
	id := f.addMachine(t, ip)
	f.ssh.setSoftware(swJSON(`{"name":"7-Zip","version":"23","arch":64}`), nil)
	if r := f.refreshSoftware(t, id); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := f.refresh(t, id); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return id
}

func installFixture(t *testing.T, o fixtureOpts) *fixture {
	t.Helper()
	o.withOneC, o.withUpdate = true, true
	if o.writeMode == "" {
		o.writeMode = domain.WriteAll
	}
	f := newFixtureOpts(t, o)
	f.seedOnecReady(t)
	return f
}

func (f *fixture) preflight(t *testing.T, id, query string) map[string]any {
	t.Helper()
	p := "/v1/machines/" + id + "/onec/preflight"
	if query != "" {
		p += "?" + query
	}
	r := f.do(t, call{method: "GET", path: p})
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return r.json(t)
}

func failedChecks(b map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, c := range b["checks"].([]any) {
		m := c.(map[string]any)
		if m["ok"] == false {
			out[m["code"].(string)] = true
		}
	}
	return out
}

func (f *fixture) lastKind() string {
	f.ssh.mu.Lock()
	defer f.ssh.mu.Unlock()
	return f.ssh.onecKind
}

func TestOnecInstall_KindIsChosenByServer(t *testing.T) {
	f := installFixture(t, fixtureOpts{})
	none := f.noOneCMachine(t, "11.100.0.80")
	old := f.addMachine(t, "11.100.0.81")
	f.setInstalled(t, old, "8.3.24.1667")
	if b := f.preflight(t, none, ""); b["kind"] != "install" || b["ready"] != true {
		t.Errorf("none → install: %v", b)
	}
	if k := f.lastKind(); k != "install" {
		t.Errorf("kind для скрипта: %q", k)
	}
	if b := f.preflight(t, old, ""); b["kind"] != "update" || b["ready"] != true {
		t.Errorf("outdated → update: %v", b)
	}
	if k := f.lastKind(); k != "" {
		t.Errorf("для update kind не передаётся: %q", k)
	}
	// Заданный вид, не совпадающий с определённым, не проходит; неверный вид — 400.
	if b := f.preflight(t, none, "kind=update"); b["ready"] != false || !failedChecks(b)["kind_mismatch"] {
		t.Errorf("kind=update на машине без 1С: %v", b)
	}
	if b := f.preflight(t, old, "kind=install"); b["ready"] != false || !failedChecks(b)["kind_mismatch"] {
		t.Errorf("kind=install на машине с 1С: %v", b)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/" + none + "/onec/preflight?kind=foo"}); r.status != 400 {
		t.Errorf("kind=foo: %d", r.status)
	}
	// no_data (машину не опрашивали) не даёт install.
	nd := f.addMachine(t, "11.100.0.82")
	if b := f.preflight(t, nd, ""); b["kind"] != "update" {
		t.Errorf("no_data: %v", b)
	}
}

func TestOnecInstall_PostAcceptedWithKindAndAudit(t *testing.T) {
	f := installFixture(t, fixtureOpts{})
	id := f.noOneCMachine(t, "11.100.0.83")
	// Вид и версию клиент не задаёт.
	for _, body := range []string{`{"kind":"install"}`, `{"kind":"update","stage_only":true}`, `{"version":"8.3.1.1"}`} {
		if r := f.postUpdate(t, id, body); r.status != 400 {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	r := f.postUpdate(t, id, `{"stage_only":true}`)
	if r.status != 202 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	b := r.json(t)
	if b["kind"] != "install" || b["mode"] != "stage_only" || b["version"] != updVersion {
		t.Errorf("задача: %s", r.body)
	}
	a := string(f.do(t, call{method: "GET", path: "/v1/audit?limit=50&actor=admin.test"}).body)
	if !strings.Contains(a, "вид install") || strings.Contains(a, onecPass) || strings.Contains(a, onecUser) {
		t.Errorf("аудит: %s", a)
	}
	g := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/update"})
	if g.status != 200 || g.json(t)["kind"] != "install" {
		t.Errorf("GET: %d %s", g.status, g.body)
	}
	l := f.do(t, call{method: "GET", path: "/v1/onec/updates"}).json(t)["items"].([]any)
	if len(l) != 1 || l[0].(map[string]any)["kind"] != "install" {
		t.Errorf("список: %v", l)
	}
}

func TestOnecInstall_AlreadyPresentOnPC(t *testing.T) {
	f := installFixture(t, fixtureOpts{})
	id := f.noOneCMachine(t, "11.100.0.84")
	f.setFacts(`{"os_build":22631,"os64":true,"smb_mapping":true,"free_bytes":107374182400,"onec_present":true}`)
	if b := f.preflight(t, id, ""); b["ready"] != false || !failedChecks(b)["onec_already_present"] {
		t.Errorf("preflight: %v", b)
	}
	r := f.postUpdate(t, id, `{}`)
	if r.status != 409 || r.json(t)["code"] != "onec_already_present" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if !strings.Contains(string(r.body), "обновите список ПО") {
		t.Errorf("пояснение: %s", r.body)
	}
	if n, _ := f.st.CountActiveJobs(context.Background()); n != 0 {
		t.Errorf("задача не должна создаваться: %d", n)
	}
	// И «только подготовить» не начинается, пока 1С найдена.
	if r := f.postUpdate(t, id, `{"stage_only":true}`); r.status != 409 {
		t.Errorf("stage_only: %d %s", r.status, r.body)
	}
}

func onecRow(t *testing.T, f *fixture, query, name string) map[string]any {
	t.Helper()
	for _, it := range f.onecMachines(t, query)["items"].([]any) {
		if m := it.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("строки %s нет в %s", name, query)
	return nil
}

func TestOnecInstall_ServerAndUnknownOS(t *testing.T) {
	f := installFixture(t, fixtureOpts{})
	f.setOS("Microsoft Windows Server 2019 Standard")
	srv := f.noOneCMachine(t, "11.100.0.85")
	r := f.postUpdate(t, srv, `{}`)
	if r.status != 409 || r.json(t)["code"] != "server_os" {
		t.Fatalf("серверная ОС: %d %s", r.status, r.body)
	}
	row := onecRow(t, f, "status=none", "PC-11.100.0.85")
	if row["os_family"] != "server" || row["os_caption"] != "Windows Server 2019 Standard" || row["install_blocked_reason"] != "server_os" {
		t.Errorf("строка: %v", row)
	}
	// ОС неизвестна (состояние не опрашивали): установка заблокирована.
	unk := f.addMachine(t, "11.100.0.86")
	f.ssh.setSoftware(swJSON(`{"name":"7-Zip","version":"23","arch":64}`), nil)
	if rr := f.refreshSoftware(t, unk); rr.status != 200 {
		t.Fatal(rr.status)
	}
	r = f.postUpdate(t, unk, `{}`)
	if r.status != 409 || r.json(t)["code"] != "os_unknown" {
		t.Fatalf("ОС неизвестна: %d %s", r.status, r.body)
	}
	row = onecRow(t, f, "status=none", "PC-11.100.0.86")
	if row["os_family"] != "unknown" || row["os_caption"] != nil || row["install_blocked_reason"] != "os_unknown" {
		t.Errorf("строка: %v", row)
	}
	// Переключатель разрешает серверную ОС.
	f2 := installFixture(t, fixtureOpts{allowServerOS: true})
	f2.setOS("Microsoft Windows Server 2019 Standard")
	id := f2.noOneCMachine(t, "11.100.0.87")
	if r := f2.postUpdate(t, id, `{}`); r.status != 202 || r.json(t)["kind"] != "install" {
		t.Errorf("переключатель включён: %d %s", r.status, r.body)
	}
}

func TestOnecInstall_BlockedReasons(t *testing.T) {
	// Защита записи выключена.
	f := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true, writeMode: domain.WriteOff})
	f.seedOnecReady(t)
	f.noOneCMachine(t, "11.100.0.88")
	if row := onecRow(t, f, "status=none", "PC-11.100.0.88"); row["install_blocked_reason"] != "write_mode_off" {
		t.Errorf("write_mode_off: %v", row)
	}
	// Эталон не определён.
	f2 := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true, writeMode: domain.WriteAll})
	f2.noOneCMachine(t, "11.100.0.89")
	if row := onecRow(t, f2, "status=none", "PC-11.100.0.89"); row["install_blocked_reason"] != "reference_unknown" {
		t.Errorf("reference_unknown: %v", row)
	}
	// Доступная машина — null; для не-none причина не считается.
	f3 := installFixture(t, fixtureOpts{})
	f3.noOneCMachine(t, "11.100.0.90")
	old := f3.addMachine(t, "11.100.0.91")
	f3.setInstalled(t, old, "8.3.24.1667")
	if row := onecRow(t, f3, "status=none", "PC-11.100.0.90"); row["install_blocked_reason"] != nil || row["os_family"] != "client" ||
		row["os_caption"] != "Windows 11 Pro" {
		t.Errorf("доступна: %v", row)
	}
	if row := onecRow(t, f3, "", "PC-11.100.0.91"); row["install_blocked_reason"] != nil {
		t.Errorf("не none: %v", row)
	}
}

// Кандидаты none: сначала онлайн, потом по имени; поиск и курсор работают.
func TestOnecInstall_NoneListOrderSearchPaging(t *testing.T) {
	f := installFixture(t, fixtureOpts{})
	// Машина .92 без опроса состояния (online неизвестен), .93 и .94 — онлайн.
	a := f.addMachine(t, "11.100.0.92")
	f.ssh.setSoftware(swJSON(`{"name":"7-Zip","version":"23","arch":64}`), nil)
	if r := f.refreshSoftware(t, a); r.status != 200 {
		t.Fatal(r.status)
	}
	f.noOneCMachine(t, "11.100.0.94")
	f.noOneCMachine(t, "11.100.0.93")
	var names []string
	for _, it := range f.onecMachines(t, "status=none")["items"].([]any) {
		names = append(names, it.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "PC-11.100.0.93,PC-11.100.0.94,PC-11.100.0.92" {
		t.Errorf("порядок: %v", names)
	}
	if q := f.onecMachines(t, "status=none&q=0.94")["items"].([]any); len(q) != 1 {
		t.Errorf("поиск: %v", q)
	}
	p1 := f.onecMachines(t, "status=none&limit=2")
	if len(p1["items"].([]any)) != 2 || p1["next_cursor"] == nil {
		t.Fatalf("страница: %v", p1)
	}
	p2 := f.onecMachines(t, "status=none&limit=2&cursor="+p1["next_cursor"].(string))
	if len(p2["items"].([]any)) != 1 || p2["next_cursor"] != nil {
		t.Errorf("вторая страница: %v", p2)
	}
	if sum := f.onecInfo(t)["summary"].(map[string]any); sum["none"] != float64(3) {
		t.Errorf("сводка: %v", sum)
	}
}
