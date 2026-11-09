package httpapi

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const updVersion = "8.3.27.2342"

var updKeySeq atomic.Int64

func updKey(id string) string {
	return fmt.Sprintf("panel:machine:%s:onec-update:%d", id, updKeySeq.Add(1))
}

// seedOnecReady записывает эталон и готовый манифест (обменку не читает).
func (f *fixture) seedOnecReady(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	v, _ := domain.ParseOneCVersion(updVersion)
	mt := time.Date(2026, 11, 8, 14, 50, 0, 0, time.UTC)
	res := domain.OneCCheckResult{Version: v, SourceRelPath: updVersion, SourceKind: domain.OneCSourceDir, MTime: mt}
	if _, err := f.st.SaveOneCCheck(ctx, res, mt, "", domain.AuditRecord{Actor: domain.ActorSystem, Action: domain.ActionOneCReference,
		Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.BeginManifest(ctx, updVersion, &mt); err != nil {
		t.Fatal(err)
	}
	files := []domain.ManifestFile{
		{RelPath: "1049.mst", Size: 100, SHA256: strings.Repeat("b", 64)},
		{RelPath: "1CEnterprise 8 (x86-64).msi", Size: 5000, SHA256: strings.Repeat("a", 64)},
	}
	if err := f.st.SaveManifestReady(ctx, updVersion, files, mt); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) setInstalled(t *testing.T, id, version string) {
	t.Helper()
	items := []domain.SoftwareItem{{Name: "1С:Предприятие 8.3 (" + version + ")", Version: version, Publisher: "1С", Arch: 64}}
	if err := f.st.ReplaceSoftware(context.Background(), id, time.Now().UTC(), domain.SoftwareInventory{Items: items}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) postUpdate(t *testing.T, id, body string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/update", body: body, headers: write(updKey(id))})
}

func updFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true, writeMode: domain.WriteAll})
	f.seedOnecReady(t)
	id := f.addMachine(t, "11.100.0.71")
	f.setInstalled(t, id, "8.3.24.1667")
	return f, id
}

func TestOnecPreflight_Endpoint(t *testing.T) {
	f, id := updFixture(t)
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/preflight"})
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	b := r.json(t)
	if b["ready"] != true || b["already_current"] != false || b["version"] != updVersion || b["machine_id"] != id ||
		b["distribution_bytes"] != float64(5100) || b["required_free_bytes"] != float64(2<<30) || b["free_bytes"] != float64(107374182400) {
		t.Errorf("ответ: %s", r.body)
	}
	checks, _ := b["checks"].([]any)
	if len(checks) < 10 {
		t.Errorf("проверок: %d", len(checks))
	}
	for _, c := range checks {
		if c.(map[string]any)["ok"] != true {
			t.Errorf("проверка не пройдена: %v", c)
		}
	}
	// Просмотр ничего не записывает: ни задач, ни записей аудита обновления.
	if n, _ := f.st.CountActiveJobs(context.Background()); n != 0 {
		t.Errorf("задач: %d", n)
	}
	if got := f.do(t, call{method: "GET", path: "/v1/audit?limit=100"}); strings.Contains(string(got.body), "onec.update") {
		t.Error("предпроверка не пишет в аудит обновления")
	}
}

func TestOnecPreflight_FailingChecksAndErrors(t *testing.T) {
	f, id := updFixture(t)
	f.ssh.mu.Lock()
	f.ssh.onecFacts = `{"os_build":19045,"os64":true,"smb_mapping":true,"free_bytes":1048576,"client_running":true,"server_running":false,` +
		`"reboot_pending":true,"msi_busy":false}`
	f.ssh.mu.Unlock()
	b := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/preflight"}).json(t)
	if b["ready"] != false {
		t.Fatalf("готовность: %v", b)
	}
	failed := map[string]bool{}
	for _, c := range b["checks"].([]any) {
		m := c.(map[string]any)
		if m["ok"] == false {
			failed[m["code"].(string)] = true
		}
	}
	for _, want := range []string{"application_running", "reboot_pending", "disk_space"} {
		if !failed[want] {
			t.Errorf("не отмечена проверка %s: %v", want, failed)
		}
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/not-a-uuid/onec/preflight"}); r.status != 400 {
		t.Errorf("неверный id: %d", r.status)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/0190a000-0000-7000-8000-0000000000ff/onec/preflight"}); r.status != 404 {
		t.Errorf("нет машины: %d", r.status)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/preflight", auth: "none"}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}
}

func TestOnecPreflight_NotConfigured(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{})
	id := f.addMachine(t, "11.100.0.72")
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/preflight"})
	if r.status != 200 || r.json(t)["ready"] != false {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if p := f.postUpdate(t, id, `{}`); p.status != 403 && p.status != 409 {
		t.Errorf("без настройки обновление не начинается: %d %s", p.status, p.body)
	}
}

func TestOnecUpdate_Validation(t *testing.T) {
	f, id := updFixture(t)
	for name, c := range map[string]call{
		"без ключа":   {method: "POST", path: "/v1/machines/" + id + "/onec/update", body: `{}`, headers: map[string]string{"X-Actor": "admin.test"}},
		"без актора":  {method: "POST", path: "/v1/machines/" + id + "/onec/update", body: `{}`, headers: map[string]string{"Idempotency-Key": updKey(id)}},
		"без тела":    {method: "POST", path: "/v1/machines/" + id + "/onec/update", headers: write(updKey(id))},
		"не JSON":     {method: "POST", path: "/v1/machines/" + id + "/onec/update", body: `{`, headers: write(updKey(id))},
		"неверный id": {method: "POST", path: "/v1/machines/zzz/onec/update", body: `{}`, headers: write(updKey("zzz"))},
	} {
		if r := f.do(t, c); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Версию, пути, ссылки и учётные данные вызывающий не задаёт: любое лишнее поле — 400.
	for _, body := range []string{`{"version":"8.3.1.1"}`, `{"stage_only":true,"source":"\\\\evil\\share"}`, `{"path":"C:\\x"}`,
		`{"url":"http://evil.example/x.msi"}`, `{"user":"u","password":"p"}`} {
		r := f.postUpdate(t, id, body)
		if r.status != 400 || r.json(t)["code"] != "validation_failed" {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/update", body: `{}`, auth: "none", headers: write(updKey(id))}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}
	if n, _ := f.st.CountActiveJobs(context.Background()); n != 0 {
		t.Errorf("отклонённые запросы не создают задач: %d", n)
	}
	if f.ssh.onecRuns.Load() != 0 {
		t.Error("отклонённые запросы не ходят на машину")
	}
}

func TestOnecUpdate_WriteGuard(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true}) // режим записи off
	f.seedOnecReady(t)
	id := f.addMachine(t, "11.100.0.73")
	r := f.postUpdate(t, id, `{}`)
	if r.status != 403 || r.json(t)["code"] != "forbidden_by_guard" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if n, _ := f.st.CountActiveJobs(context.Background()); n != 0 || f.ssh.onecRuns.Load() != 0 {
		t.Error("при выключенной записи ни задачи, ни обращения к машине")
	}
	if a := f.do(t, call{method: "GET", path: "/v1/audit?limit=20"}); !strings.Contains(string(a.body), `"denied"`) {
		t.Errorf("отказ защиты записывается в аудит: %s", a.body)
	}
}

func TestOnecUpdate_AcceptedAndIdempotent(t *testing.T) {
	f, id := updFixture(t)
	key := "panel:machine:" + id + ":onec-update:fixed"
	post := func() reply {
		return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/update", body: `{}`, headers: write(key)})
	}
	r := post()
	if r.status != 202 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	b := r.json(t)
	if b["state"] != "queued" || b["phase"] != "queued" || b["mode"] != "install" || b["version"] != updVersion || b["machine_id"] != id ||
		b["actor"] != "admin.test" || b["reboot_required"] != false || b["error_code"] != nil || len(fmt.Sprint(b["id"])) != 32 {
		t.Errorf("задача: %s", r.body)
	}
	// Повтор с тем же ключом: тот же ответ, вторая задача не создаётся, на машину не ходят.
	runs := f.ssh.onecRuns.Load()
	again := post()
	if again.status != 202 || again.json(t)["id"] != b["id"] {
		t.Errorf("повтор: %d %s", again.status, again.body)
	}
	if n, _ := f.st.CountActiveJobs(context.Background()); n != 1 || f.ssh.onecRuns.Load() != runs {
		t.Errorf("повтор не должен выполнять действие: задач %d", n)
	}
	// Другой ключ, пока задача активна, — 409 update_in_progress.
	c := f.postUpdate(t, id, `{}`)
	if c.status != 409 || c.json(t)["code"] != "update_in_progress" {
		t.Errorf("вторая задача: %d %s", c.status, c.body)
	}
	// Аудит: «начато» с актором и вызывающим, без путей и учётных данных.
	a := string(f.do(t, call{method: "GET", path: "/v1/audit?limit=50&actor=admin.test"}).body)
	if !strings.Contains(a, "onec.update") || strings.Contains(a, onecPass) || strings.Contains(a, onecUser) {
		t.Errorf("аудит: %s", a)
	}
	// Состояние читается и по машине, и списком.
	g := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/update"})
	if g.status != 200 || g.json(t)["id"] != b["id"] {
		t.Errorf("GET по машине: %d %s", g.status, g.body)
	}
	l := f.do(t, call{method: "GET", path: "/v1/onec/updates?state=queued"})
	items, _ := l.json(t)["items"].([]any)
	if l.status != 200 || len(items) != 1 {
		t.Errorf("список: %d %s", l.status, l.body)
	}
	m := f.onecMachines(t, "include_none=true")
	row := m["items"].([]any)[0].(map[string]any)
	if lu, _ := row["last_update"].(map[string]any); lu["id"] != b["id"] {
		t.Errorf("last_update в списке машин: %v", row["last_update"])
	}
	info := f.onecInfo(t)
	man, _ := info["manifest"].(map[string]any)
	if info["active_updates"] != float64(1) || man["state"] != "ready" || man["files"] != float64(2) || man["bytes"] != float64(5100) {
		t.Errorf("GET /v1/onec: %v", info)
	}
}

func TestOnecUpdate_StageOnlyAndCurrent(t *testing.T) {
	f, id := updFixture(t)
	r := f.postUpdate(t, id, `{"stage_only":true}`)
	if r.status != 202 || r.json(t)["mode"] != "stage_only" {
		t.Fatalf("%d %s", r.status, r.body)
	}

	f2 := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true, writeMode: domain.WriteAll})
	f2.seedOnecReady(t)
	id2 := f2.addMachine(t, "11.100.0.74")
	f2.setInstalled(t, id2, updVersion)
	cur := f2.postUpdate(t, id2, `{}`)
	if cur.status != 200 || cur.json(t)["status"] != "already_current" || cur.json(t)["version"] != updVersion {
		t.Fatalf("%d %s", cur.status, cur.body)
	}
	if n, _ := f2.st.CountActiveJobs(context.Background()); n != 0 || f2.ssh.onecRuns.Load() != 0 {
		t.Error("при уже стоящей версии задач и обращений к машине нет")
	}
}

func TestOnecUpdate_RefusalCodes(t *testing.T) {
	cases := map[string]struct {
		setup func(f *fixture, id string)
		code  string
	}{
		"клиент 1С": {func(f *fixture, _ string) {
			f.ssh.mu.Lock()
			f.ssh.onecFacts = `{"os_build":1,"os64":true,"smb_mapping":true,"free_bytes":107374182400,"client_running":true,"server_running":false,"reboot_pending":false,"msi_busy":false}`
			f.ssh.mu.Unlock()
		}, "application_running"},
		"сервер 1С": {func(f *fixture, _ string) {
			f.ssh.mu.Lock()
			f.ssh.onecFacts = `{"os_build":1,"os64":true,"smb_mapping":true,"free_bytes":107374182400,"client_running":false,"server_running":true,"reboot_pending":false,"msi_busy":false}`
			f.ssh.mu.Unlock()
		}, "onec_server_present"},
		"нет места": {func(f *fixture, _ string) {
			f.ssh.mu.Lock()
			f.ssh.onecFacts = `{"os_build":1,"os64":true,"smb_mapping":true,"free_bytes":100,"client_running":false,"server_running":false,"reboot_pending":false,"msi_busy":false}`
			f.ssh.mu.Unlock()
		}, "disk_space"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, id := updFixture(t)
			c.setup(f, id)
			r := f.postUpdate(t, id, `{}`)
			if r.status != 409 || r.json(t)["code"] != c.code {
				t.Fatalf("%d %s", r.status, r.body)
			}
			if n, _ := f.st.CountActiveJobs(context.Background()); n != 0 {
				t.Error("отказ не создаёт задачу")
			}
			// Отказ записан в аудит с причиной, ключ освобождён: после исправления тот же запрос проходит.
			if a := f.do(t, call{method: "GET", path: "/v1/audit?limit=20"}); !strings.Contains(string(a.body), c.code) {
				t.Errorf("причина отказа не в аудите: %s", a.body)
			}
		})
	}
}

func TestOnecUpdate_ManifestNotReadyAndNoUpdates(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{withOneC: true, withUpdate: true, writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.75")
	if r := f.postUpdate(t, id, `{}`); r.status != 409 || r.json(t)["code"] != "reference_unknown" {
		t.Errorf("эталона нет: %d %s", r.status, r.body)
	}
	v, _ := domain.ParseOneCVersion(updVersion)
	mt := time.Date(2026, 11, 8, 14, 50, 0, 0, time.UTC)
	if _, err := f.st.SaveOneCCheck(context.Background(), domain.OneCCheckResult{Version: v, SourceRelPath: updVersion, SourceKind: "dir", MTime: mt},
		mt, "", domain.AuditRecord{Actor: domain.ActorSystem, Action: domain.ActionOneCReference, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	if r := f.postUpdate(t, id, `{}`); r.status != 409 || r.json(t)["code"] != "manifest_not_ready" {
		t.Errorf("манифеста нет: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/update"}); r.status != 404 || r.json(t)["code"] != "onec_update_not_found" {
		t.Errorf("задач нет: %d %s", r.status, r.body)
	}
}

func TestOnecUpdates_ListValidationAndPaging(t *testing.T) {
	f, id := updFixture(t)
	other := f.addMachine(t, "11.100.0.76")
	f.postUpdate(t, id, `{}`)
	f.postUpdate(t, other, `{"stage_only":true}`)
	for _, q := range []string{"state=old", "limit=0", "limit=501", "cursor=abc"} {
		if r := f.do(t, call{method: "GET", path: "/v1/onec/updates?" + q}); r.status != 400 {
			t.Errorf("%s: %d %s", q, r.status, r.body)
		}
	}
	p1 := f.do(t, call{method: "GET", path: "/v1/onec/updates?limit=1"}).json(t)
	if len(p1["items"].([]any)) != 1 || p1["next_cursor"] == nil {
		t.Fatalf("первая страница: %v", p1)
	}
	p2 := f.do(t, call{method: "GET", path: "/v1/onec/updates?limit=1&cursor=" + fmt.Sprint(p1["next_cursor"])}).json(t)
	if len(p2["items"].([]any)) != 1 || p2["next_cursor"] != nil {
		t.Fatalf("вторая страница: %v", p2)
	}
	if first, second := p1["items"].([]any)[0].(map[string]any)["id"], p2["items"].([]any)[0].(map[string]any)["id"]; first == second {
		t.Error("страницы не должны повторяться")
	}
}

func TestOnecUpdate_NoSecretsAnywhere(t *testing.T) {
	f, id := updFixture(t)
	f.postUpdate(t, id, `{}`)
	f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/preflight"})
	texts := map[string]string{
		"журнал":  f.logs.String(),
		"метрики": string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body),
		"аудит":   string(f.do(t, call{method: "GET", path: "/v1/audit?limit=100"}).body),
		"onec":    string(f.do(t, call{method: "GET", path: "/v1/onec"}).body),
		"задачи":  string(f.do(t, call{method: "GET", path: "/v1/onec/updates"}).body),
	}
	for name, text := range texts {
		for _, secret := range []string{onecPass, onecUser} {
			if strings.Contains(text, secret) {
				t.Errorf("%s содержит учётные данные обменки", name)
			}
		}
	}
}
