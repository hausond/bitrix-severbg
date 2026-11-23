package httpapi

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
)

// fakeMaintainer — обслуживание с заданным итогом: проверяет слой HTTP (разбор, идемпотентность, ответы, коды ошибок).
type fakeMaintainer struct {
	mu    sync.Mutex
	calls int
	reqs  []routers.MaintRequest
	err   error
}

func (m *fakeMaintainer) hit() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return m.err
}

func (m *fakeMaintainer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *fakeMaintainer) SetMaintenanceAccess(context.Context, routers.Who, string, bool, string, bool) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{Status: domain.WriteApplied}, m.hit()
}

func (m *fakeMaintainer) CreateBackup(context.Context, routers.Who, string, string, bool) (routers.BackupOutcome, error) {
	b := domain.RouterBackup{ID: 5, TakenAt: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC), Reason: domain.BackupManual, Size: 21, SHA256: strings.Repeat("a", 64)}
	return routers.BackupOutcome{Status: domain.WriteApplied, Backup: &b}, m.hit()
}

func (m *fakeMaintainer) CheckUpdates(context.Context, routers.Who, string) (routers.UpdateOutcome, error) {
	return routers.UpdateOutcome{Info: domain.UpdateInfo{CheckedAt: time.Now(), Latest: "7.15.1", Installed: "7.14.3"}, State: domain.UpdateOutdated}, m.hit()
}

func (m *fakeMaintainer) ApproveVersion(_ context.Context, who routers.Who, major int, v string) (domain.ApprovedVersion, error) {
	return domain.ApprovedVersion{Major: major, Version: v, ApprovedAt: time.Now(), ApprovedBy: who.Actor}, m.hit()
}

func (m *fakeMaintainer) UpdatesStatus(context.Context) (routers.FleetUpdates, error) {
	return routers.FleetUpdates{Counts: map[string]int{"current": 0, "outdated": 0, "ahead": 0, "unknown": 0}, WriteMode: domain.WriteOff}, m.hit()
}

func (m *fakeMaintainer) MaintenanceStatus(context.Context, string) (routers.MaintStatus, error) {
	return routers.MaintStatus{WriteMode: domain.WriteOff, Config: routers.MaintConfig{RebootWait: 5 * time.Minute, UpdateWait: 15 * time.Minute}}, m.hit()
}

func (m *fakeMaintainer) StartMaintenance(_ context.Context, _ routers.Who, _ string, req routers.MaintRequest) (routers.MaintOutcome, error) {
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	m.mu.Unlock()
	op := domain.MaintenanceOp{ID: 9, Kind: req.Kind, State: domain.MaintRunning, StartedAt: time.Now()}
	st := "started"
	if req.DryRun {
		st = domain.WriteDryRun
	}
	return routers.MaintOutcome{Status: st, Op: &op, Preview: routers.MaintPreview{Kind: req.Kind, Version: "7.14.3 (stable)", Wait: 5 * time.Minute, NoRollback: true}}, m.hit()
}

func rebootBody(t *testing.T) string {
	return jsonOf(t, map[string]any{"confirm": "Объект", "fallback_access": true})
}

func (f *fixture) maintPost(t *testing.T, id, path, body, key string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + path, body: body, headers: write(key)})
}

func TestRouterMaint_DisabledAnswers501(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.150", rtGoodPW)
	wantProblem(t, f.maintPost(t, id, "/reboot", rebootBody(t), rkey("reboot")), 501, "not_implemented")
	wantProblem(t, f.maintPost(t, id, "/updates/check", "", rkey("check")), 501, "not_implemented")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/maintenance", headers: map[string]string{"X-Actor": "admin.test"}}), 501, "not_implemented")
}

func TestRouterMaint_RebootAcceptedIdempotentAndValidated(t *testing.T) {
	m := &fakeMaintainer{}
	f := newFixtureOpts(t, fixtureOpts{routerMaint: m})
	id := f.rcreate(t, "198.51.100.151", rtGoodPW)
	key := rkey("reboot")
	r := f.maintPost(t, id, "/reboot", rebootBody(t), key)
	if r.status != 202 {
		t.Fatalf("статус %d: %s", r.status, r.body)
	}
	body := r.json(t)
	op, _ := body["operation"].(map[string]any)
	if body["status"] != "started" || op["kind"] != "reboot" || op["state"] != "running" || body["preview"] == nil {
		t.Fatalf("тело: %s", r.body)
	}
	// Повтор с тем же ключом — тот же ответ, действие не выполняется.
	r2 := f.maintPost(t, id, "/reboot", rebootBody(t), key)
	if r2.status != 202 || string(r2.body) != string(r.body) || m.count() != 1 {
		t.Fatalf("повтор: %d, вызовов %d", r2.status, m.count())
	}
	// Тот же ключ с другим телом — конфликт.
	wantProblem(t, f.maintPost(t, id, "/reboot", jsonOf(t, map[string]any{"confirm": "Другое", "fallback_access": true}), key), 409, "conflict")
	// dry_run — предпросмотр.
	rd := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/reboot?dry_run=true", body: rebootBody(t), headers: write(rkey("reboot"))})
	if rd.status != 202 || rd.json(t)["status"] != "dry_run" || !m.reqs[len(m.reqs)-1].DryRun {
		t.Fatalf("dry_run: %d %s", rd.status, rd.body)
	}
	// Нет тела, нет X-Actor, нет ключа.
	wantProblem(t, f.maintPost(t, id, "/reboot", "", rkey("reboot")), 400, "validation_failed")
	nok := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/reboot", body: rebootBody(t), headers: map[string]string{"Idempotency-Key": rkey("reboot")}})
	if nok.status != 400 {
		t.Fatalf("без X-Actor: %d", nok.status)
	}
	if m.count() != 2 {
		t.Fatalf("вызовов %d", m.count())
	}
}

func TestRouterMaint_ErrorsMapToCodes(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"защита", &domain.GuardError{Reason: "off"}, 403, "forbidden_by_guard"},
		{"замок парка", &domain.MaintRefusal{Code: domain.RefuseMaintBusy}, 409, "maintenance_in_progress"},
		{"версия не утверждена", &domain.MaintRefusal{Code: domain.RefuseNotApproved}, 409, "version_not_approved"},
		{"смена мажора", &domain.MaintRefusal{Code: domain.RefuseMajorUpgrade}, 409, "major_upgrade_not_supported"},
		{"не готов", &domain.MaintRefusal{Code: domain.RefuseNotReady}, 409, "router_not_ready"},
		{"места нет", &domain.MaintRefusal{Code: domain.RefuseInsufficientSpace}, 409, "insufficient_space"},
		{"кулдаун", &domain.MaintRefusal{Code: domain.RefuseRebootCooldown}, 409, "reboot_cooldown"},
		{"недоступен", &domain.MaintRefusal{Code: domain.RefuseUnreachableOpen}, 409, "unreachable_open"},
		{"бэкап невозможен", &routeros.FetchError{Unsupported: true}, 409, "backup_unavailable"},
		{"прошивка не подтверждена", &routeros.FirmwareUnconfirmedError{}, 502, "firmware_unconfirmed"},
		{"обрыв после отправки", &routeros.UnknownOutcomeError{Err: context.Canceled}, 504, "outcome_unknown"},
		{"роутер занят", routers.ErrRefreshInProgress, 409, "refresh_in_progress"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeMaintainer{err: tc.err}
			f := newFixtureOpts(t, fixtureOpts{routerMaint: m})
			id := f.rcreate(t, "198.51.100.152", rtGoodPW)
			wantProblem(t, f.maintPost(t, id, "/updates/install", rebootBody(t), rkey("install")), tc.status, tc.code)
		})
	}
}

func TestRouterMaint_BackupsListDownloadDelete(t *testing.T) {
	m := &fakeMaintainer{}
	f := newFixtureOpts(t, fixtureOpts{routerMaint: m})
	id := f.rcreate(t, "198.51.100.153", rtGoodPW)
	content := []byte("секрет-example-бэкап\x00\x01\x02")
	b, err := f.st.SaveBackup(context.Background(), id, domain.BackupSave{Reason: domain.BackupManual, Content: content, SHA256: strings.Repeat("b", 64), Keep: 4}, time.Now(), domain.AuditRecord{})
	if err != nil {
		t.Fatal(err)
	}
	actor := map[string]string{"X-Actor": "admin.test"}
	list := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/backups", headers: actor})
	if list.status != 200 || strings.Contains(string(list.body), "секрет") || strings.Contains(string(list.body), "content") {
		t.Fatalf("список: %d %s", list.status, list.body)
	}
	path := "/v1/routers/" + id + "/backups/" + strconv.FormatInt(b.ID, 10)
	dl := f.do(t, call{method: "GET", path: path + "/download", headers: actor})
	if dl.status != 200 || string(dl.body) != string(content) || dl.header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("скачивание: %d %q", dl.status, dl.header.Get("Content-Type"))
	}
	cd := dl.header.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") || !strings.HasSuffix(cd, `.backup"`) || strings.Contains(cd, "198.51") || strings.Contains(cd, rtName) {
		t.Fatalf("имя вложения: %s", cd)
	}
	if n := f.auditN(t, id, "router_backup_download", "ok"); n != 1 {
		t.Fatalf("аудит скачивания: %d", n)
	}
	// Журнал сервиса не содержит содержимого.
	if strings.Contains(f.logs.String(), "секрет") {
		t.Fatal("содержимое бэкапа в журнале")
	}
	// Чужой/несуществующий номер — 404; удаление — 204 и аудит.
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/backups/999/download", headers: actor}), 404, "router_backup_not_found")
	del := f.do(t, call{method: "DELETE", path: path, headers: actor})
	if del.status != 204 || f.auditN(t, id, "router_backup_delete", "ok") != 1 {
		t.Fatalf("удаление: %d", del.status)
	}
	wantProblem(t, f.do(t, call{method: "GET", path: path + "/download", headers: actor}), 404, "router_backup_not_found")
}

func TestRouterMaint_ApproveValidatesVersion(t *testing.T) {
	m := &fakeMaintainer{}
	f := newFixtureOpts(t, fixtureOpts{routerMaint: m})
	put := func(major, version string) reply {
		return f.do(t, call{method: "PUT", path: "/v1/routers/updates/approved/" + major, body: jsonOf(t, map[string]any{"version": version}), headers: write(rkey("approve"))})
	}
	r := put("7", "7.15.1")
	if r.status != 200 || r.json(t)["version"] != "7.15.1" || r.json(t)["major"].(float64) != 7 {
		t.Fatalf("утверждение: %d %s", r.status, r.body)
	}
	for _, bad := range []string{"7.15rc1", "7.15.1; /system reset", "6.49", "7.15.1 (stable)", "", "7.15\n"} {
		if r := put("7", bad); r.status != 400 {
			t.Errorf("версия %q: %d", bad, r.status)
		}
	}
	if r := put("8", "8.1"); r.status != 400 && r.status != 422 {
		t.Errorf("линейка 8: %d", r.status)
	}
	if m.count() != 1 {
		t.Fatalf("вызовов %d", m.count())
	}
}

func TestRouterMaint_StatusAndFleet(t *testing.T) {
	m := &fakeMaintainer{}
	f := newFixtureOpts(t, fixtureOpts{routerMaint: m})
	id := f.rcreate(t, "198.51.100.154", rtGoodPW)
	actor := map[string]string{"X-Actor": "admin.test"}
	st := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/maintenance", headers: actor})
	j := st.json(t)
	if st.status != 200 || j["write_mode"] != "off" || j["wait_reboot_seconds"].(float64) != 300 {
		t.Fatalf("состояние: %d %s", st.status, st.body)
	}
	fl := f.do(t, call{method: "GET", path: "/v1/routers/updates/status", headers: actor})
	if fl.status != 200 || fl.json(t)["counts"] == nil {
		t.Fatalf("сводка: %d %s", fl.status, fl.body)
	}
	ck := f.maintPost(t, id, "/updates/check", "", rkey("check"))
	if ck.status != 200 || ck.json(t)["state"] != "outdated" {
		t.Fatalf("проверка: %d %s", ck.status, ck.body)
	}
	bk := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/backups", headers: write(rkey("backup"))})
	if bk.status != 200 || bk.json(t)["backup"] == nil || strings.Contains(string(bk.body), "content") {
		t.Fatalf("бэкап: %d %s", bk.status, bk.body)
	}
	ma := f.maintPost(t, id, "/access/maintenance", jsonOf(t, map[string]any{"enable": true, "confirm": "maintenance"}), rkey("macc"))
	if ma.status != 200 {
		t.Fatalf("права обслуживания: %d %s", ma.status, ma.body)
	}
	wantProblem(t, f.maintPost(t, id, "/access/maintenance", jsonOf(t, map[string]any{"enable": true, "confirm": "да"}), rkey("macc")), 400, "validation_failed")
}
