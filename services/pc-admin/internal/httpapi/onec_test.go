package httpapi

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Выдуманные учётные данные обменки: тесты проверяют, что их нет ни в ответах, ни в журнале, ни в метриках.
const (
	onecUser = "example-smb-user"
	onecPass = "example-smb-secret-77"
)

func onecFile(name string) smbshare.Entry {
	return smbshare.Entry{Name: name, Size: 141230450, ModTime: time.Date(2026, 11, 8, 14, 50, 0, 0, time.UTC)}
}

var onecKeySeq int

func (f *fixture) onecCheck(t *testing.T, key string) reply {
	t.Helper()
	if key == "" {
		onecKeySeq++
		key = fmt.Sprintf("panel:onec:ref:check:%d", onecKeySeq)
	}
	return f.do(t, call{method: "POST", path: "/v1/onec/check", headers: write(key)})
}

func (f *fixture) onecInfo(t *testing.T) map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/onec"})
	if r.status != 200 {
		t.Fatalf("GET /v1/onec: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func (f *fixture) onecMachines(t *testing.T, query string) map[string]any {
	t.Helper()
	path := "/v1/onec/machines"
	if query != "" {
		path += "?" + query
	}
	r := f.do(t, call{method: "GET", path: path})
	if r.status != 200 {
		t.Fatalf("GET %s: %d %s", path, r.status, r.body)
	}
	return r.json(t)
}

func onecItemStatuses(m map[string]any) map[string]string {
	out := map[string]string{}
	items, _ := m["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		out[fmt.Sprint(e["name"])] = fmt.Sprint(e["status"])
	}
	return out
}

func swJSON(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }

func swPlatform(version string, arch int) string {
	return fmt.Sprintf(`{"name":"1С:Предприятие 8.3 (%s)","version":"%s","publisher":"1С","arch":%d}`, version, version, arch)
}

func TestOnec_NotConfigured(t *testing.T) {
	f := newFixture(t) // OneC не подключён
	info := f.onecInfo(t)
	if info["configured"] != false || info["check_interval_seconds"] != float64(0) || info["auto_check_paused_reason"] != nil {
		t.Errorf("info: %v", info)
	}
	if _, has := info["reference"]; has {
		t.Errorf("без настройки эталона нет: %v", info)
	}
	sum, _ := info["summary"].(map[string]any)
	if sum["total"] != float64(0) {
		t.Errorf("сводка: %v", sum)
	}
	r := f.onecCheck(t, "")
	if r.status != 409 || r.json(t)["code"] != "conflict" {
		t.Errorf("проверка без настроек: %d %s", r.status, r.body)
	}
}

func TestOnec_CheckRequiresActorAndKey(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	if r := f.do(t, call{method: "POST", path: "/v1/onec/check", headers: map[string]string{"X-Actor": "admin.test"}}); r.status != 400 {
		t.Errorf("без ключа идемпотентности: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/onec/check", headers: map[string]string{"Idempotency-Key": "panel:onec:ref:check:x"}}); r.status != 400 {
		t.Errorf("без X-Actor: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/onec/check", auth: "none", headers: write("panel:onec:ref:check:y")}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}
	if f.share.Dials() != 0 {
		t.Error("отклонённые запросы не должны ходить на обменку")
	}
}

func TestOnec_CheckSuccessAuditAndIdempotency(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	f.share.Set(onecFile("setuptc64_8_3_27_2342.rar"))
	r := f.onecCheck(t, "panel:onec:ref:check:1")
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	body := r.json(t)
	ref, _ := body["reference"].(map[string]any)
	if body["ok"] != true || body["error_code"] != nil || ref["version"] != "8.3.27.2342" || ref["source_rel_path"] != "setuptc64_8_3_27_2342.rar" ||
		ref["source_kind"] != "file" || ref["stale"] != false || ref["error_code"] != nil || ref["previous_version"] != nil {
		t.Errorf("ответ: %s", r.body)
	}
	// Эталон виден в GET /v1/onec, который по SMB уже не ходит.
	dials := f.share.Dials()
	info := f.onecInfo(t)
	got, _ := info["reference"].(map[string]any)
	if info["configured"] != true || info["check_interval_seconds"] != float64(3600) || got["version"] != "8.3.27.2342" {
		t.Errorf("info: %v", info)
	}
	if f.share.Dials() != dials {
		t.Error("GET /v1/onec не должен ходить на обменку")
	}
	// Аудит: проверка оператором (ok) и смена эталона (актор system).
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}).json(t)
	var check, change map[string]any
	for _, it := range audit["items"].([]any) {
		e := it.(map[string]any)
		switch e["action"] {
		case "onec.check":
			check = e
		case "onec.reference_change":
			change = e
		}
	}
	if check == nil || check["actor"] != "admin.test" || check["result"] != "ok" {
		t.Errorf("аудит проверки: %v", check)
	}
	if change == nil || change["actor"] != "system" || !strings.Contains(fmt.Sprint(change["detail"]), "8.3.27.2342") {
		t.Errorf("аудит смены эталона: %v", change)
	}

	// Повтор с тем же ключом — сохранённый ответ, обмен не читается.
	dials = f.share.Dials()
	again := f.onecCheck(t, "panel:onec:ref:check:1")
	if again.status != 200 || string(again.body) != string(r.body) || f.share.Dials() != dials {
		t.Errorf("повтор: %d, обращений к обменке %d → %d", again.status, dials, f.share.Dials())
	}
	// Тот же эталон без смены — аудита смены нет.
	f.onecCheck(t, "")
	audit = f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}).json(t)
	changes := 0
	for _, it := range audit["items"].([]any) {
		if it.(map[string]any)["action"] == "onec.reference_change" {
			changes++
		}
	}
	if changes != 1 {
		t.Errorf("записей о смене эталона: %d", changes)
	}
}

func TestOnec_CheckFailureIsAudited(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	f.share.Set(onecFile("setup_8_3_27_2342.rar"))
	f.onecCheck(t, "")
	f.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth))
	r := f.onecCheck(t, "")
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	body := r.json(t)
	ref, _ := body["reference"].(map[string]any)
	if body["ok"] != false || body["error_code"] != "smb_auth_failed" || ref["stale"] != true || ref["version"] != "8.3.27.2342" {
		t.Errorf("ответ: %s", r.body)
	}
	info := f.onecInfo(t)
	if info["auto_check_paused_reason"] != "smb_auth_failed" {
		t.Errorf("пауза автопроверок: %v", info)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}).json(t)
	found := false
	for _, it := range audit["items"].([]any) {
		e := it.(map[string]any)
		if e["action"] == "onec.check" && e["result"] == "error" && e["detail"] == "smb_auth_failed" {
			found = true
		}
	}
	if !found {
		t.Errorf("аудит неудачной проверки не найден: %s", fmt.Sprint(audit))
	}
}

func TestOnec_MachinesStatusesAndFilters(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	f.share.Set(onecFile("setuptc64_8_3_27_2342.rar"))
	f.onecCheck(t, "")

	cur := f.addMachine(t, "11.100.0.10")
	old := f.addMachine(t, "11.100.0.11")
	none := f.addMachine(t, "11.100.0.12")
	_ = f.addMachine(t, "11.100.0.13") // не опрашивалась
	f.ssh.setSoftware(swJSON(swPlatform("8.3.27.2342", 64), `{"name":"Example","version":"1","arch":64}`), nil)
	if r := f.refreshSoftware(t, cur); r.status != 200 {
		t.Fatal(r.status, string(r.body))
	}
	f.ssh.setSoftware(swJSON(swPlatform("8.3.9.2033", 32), swPlatform("8.3.22.1923", 64)), nil)
	if r := f.refreshSoftware(t, old); r.status != 200 {
		t.Fatal(r.status, string(r.body))
	}
	f.ssh.setSoftware(swJSON(`{"name":"7-Zip","version":"23","arch":64}`), nil)
	if r := f.refreshSoftware(t, none); r.status != 200 {
		t.Fatal(r.status, string(r.body))
	}

	got := onecItemStatuses(f.onecMachines(t, ""))
	want := map[string]string{"PC-11.100.0.10": "current", "PC-11.100.0.11": "outdated", "PC-11.100.0.13": "no_data"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("по умолчанию (без none):\n got  %v\n want %v", got, want)
	}
	if all := onecItemStatuses(f.onecMachines(t, "include_none=true")); len(all) != 4 || all["PC-11.100.0.12"] != "none" {
		t.Errorf("include_none: %v", all)
	}
	if o := onecItemStatuses(f.onecMachines(t, "status=outdated")); len(o) != 1 || o["PC-11.100.0.11"] != "outdated" {
		t.Errorf("status=outdated: %v", o)
	}
	if q := onecItemStatuses(f.onecMachines(t, "q=0.13")); len(q) != 1 {
		t.Errorf("q: %v", q)
	}
	// Устаревшие идут первыми; у машины две платформы, от новых к старым.
	items := f.onecMachines(t, "")["items"].([]any)
	first := items[0].(map[string]any)
	if first["status"] != "outdated" {
		t.Errorf("первой должна идти устаревшая: %v", first)
	}
	inst := first["installed"].([]any)
	if len(inst) != 2 || inst[0].(map[string]any)["version"] != "8.3.22.1923" || inst[1].(map[string]any)["arch"] != float64(32) {
		t.Errorf("установленные версии: %v", inst)
	}
	// Сводка.
	sum := f.onecInfo(t)["summary"].(map[string]any)
	if sum["total"] != float64(3) || sum["current"] != float64(1) || sum["outdated"] != float64(1) || sum["no_data"] != float64(1) || sum["none"] != float64(1) {
		t.Errorf("сводка: %v", sum)
	}
}

func TestOnec_MachinesNoAssignee(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	f.share.Set(onecFile("setup_8_3_27_2342.rar"))
	f.onecCheck(t, "")
	r := f.create(t, "panel:m:onec-assignee", `{"name":"PC-A","ip":"11.100.0.50","assignee":"Тестов Тест Тестович","group":"Бухгалтерия"}`)
	if r.status != 201 {
		t.Fatal(r.status, string(r.body))
	}
	id, _ := r.json(t)["id"].(string)
	f.ssh.setSoftware(swJSON(swPlatform("8.3.27.2342", 64)), nil)
	f.refreshSoftware(t, id)
	rr := f.do(t, call{method: "GET", path: "/v1/onec/machines?include_none=true"})
	if rr.status != 200 || strings.Contains(string(rr.body), "Тестов") || strings.Contains(string(rr.body), "assignee") {
		t.Errorf("ответственный в выдаче: %s", rr.body)
	}
	if !strings.Contains(string(rr.body), `"group":"Бухгалтерия"`) {
		t.Errorf("группа должна быть в выдаче: %s", rr.body)
	}
	if g := onecItemStatuses(f.onecMachines(t, "group=%D0%9A%D0%B0%D0%B1")); len(g) != 0 {
		t.Errorf("группа ищется точным совпадением: %v", g)
	}
}

func TestOnec_MachinesValidation(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	for _, q := range []string{"status=old", "limit=0", "limit=501", "cursor=abc", "q=", "q=" + strings.Repeat("a", 101), "group=", "include_none=maybe"} {
		if r := f.do(t, call{method: "GET", path: "/v1/onec/machines?" + q}); r.status != 400 {
			t.Errorf("%s: %d %s", q, r.status, r.body)
		}
	}
}

func TestOnec_UpdateIsStub(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	id := f.addMachine(t, "11.100.0.70")
	r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/update", headers: write("panel:machine:" + id + ":onec-update:1")})
	if r.status != 501 || r.json(t)["code"] != "not_implemented" {
		t.Errorf("%d %s", r.status, r.body)
	}
}

func TestOnec_NoSecretsAnywhere(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true})
	f.share.Set(onecFile("setup_8_3_27_2342.rar"))
	f.onecCheck(t, "")
	f.share.FailDial(fmt.Errorf("%w", smbshare.ErrUnreachable))
	f.onecCheck(t, "")
	f.share.FailDial(fmt.Errorf("%w", smbshare.ErrAuth))
	f.onecCheck(t, "")
	texts := map[string]string{
		"журнал":  f.logs.String(),
		"метрики": string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body),
		"аудит":   string(f.do(t, call{method: "GET", path: "/v1/audit?limit=100"}).body),
		"onec":    string(f.do(t, call{method: "GET", path: "/v1/onec"}).body),
		"info":    string(f.do(t, call{method: "GET", path: "/v1/info"}).body),
		"список":  string(f.do(t, call{method: "GET", path: "/v1/onec/machines?include_none=true"}).body),
	}
	for name, text := range texts {
		for _, secret := range []string{onecPass, onecUser} {
			if strings.Contains(text, secret) {
				t.Errorf("%s содержит учётные данные обменки", name)
			}
		}
	}
	if !strings.Contains(texts["метрики"], "pc_admin_onec_checks_total") {
		t.Error("нет метрики проверок обменки")
	}
}
