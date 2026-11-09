package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func okResult(v domain.OneCVersion, name string) domain.OneCCheckResult {
	return domain.OneCCheckResult{Version: v, SourceRelPath: name, SourceKind: domain.OneCSourceFile, Size: 100, MTime: t0}
}

func sysAudit() domain.AuditRecord {
	return domain.AuditRecord{Actor: domain.ActorSystem, Action: domain.ActionOneCReference, Result: domain.ResultOK, RequestID: "r"}
}

func countAudit(t *testing.T, s *Store, action string) int {
	t.Helper()
	items, err := s.ListAudit(context.Background(), AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items {
		if it.Action == action {
			n++
		}
	}
	return n
}

func TestStore_OneC_ReferenceLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, ok, err := s.GetOneCReference(ctx); err != nil || ok {
		t.Fatalf("до проверок: %v %v", ok, err)
	}

	// Первая проверка не удалась: запись без версии.
	if _, err := s.SaveOneCCheck(ctx, domain.OneCCheckResult{ErrorCode: domain.OneCErrUnreachable}, t0, "", sysAudit()); err != nil {
		t.Fatal(err)
	}
	ref, ok, _ := s.GetOneCReference(ctx)
	if !ok || ref.Version != "" || ref.Stale || ref.ErrorCode != domain.OneCErrUnreachable {
		t.Fatalf("после первой неудачи: %+v", ref)
	}

	// Удача: эталон определён, одна запись аудита.
	v1 := domain.OneCVersion{8, 3, 26, 1540}
	saved, err := s.SaveOneCCheck(ctx, okResult(v1, "a_8_3_26_1540.rar"), t0.Add(time.Hour), "", sysAudit())
	if err != nil || !saved.Changed || saved.Previous != "" || saved.Reference.Version != "8.3.26.1540" || saved.Reference.ErrorCode != "" {
		t.Fatalf("%+v %v", saved, err)
	}
	if n := countAudit(t, s, domain.ActionOneCReference); n != 1 {
		t.Errorf("аудит: %d", n)
	}

	// Повтор без смены: аудита нет, detected_at прежний.
	saved, _ = s.SaveOneCCheck(ctx, okResult(v1, "a_8_3_26_1540.rar"), t0.Add(2*time.Hour), "", sysAudit())
	if saved.Changed || countAudit(t, s, domain.ActionOneCReference) != 1 || !saved.Reference.DetectedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("повтор без смены: %+v", saved)
	}

	// Ошибка: эталон остаётся, stale; для отказа учётной записи сохраняется подпись.
	saved, _ = s.SaveOneCCheck(ctx, domain.OneCCheckResult{ErrorCode: domain.OneCErrAuthFailed}, t0.Add(3*time.Hour), "abcd", sysAudit())
	r := saved.Reference
	if r.Version != "8.3.26.1540" || !r.Stale || r.ErrorCode != domain.OneCErrAuthFailed || r.AuthFingerprint != "abcd" {
		t.Errorf("при ошибке: %+v", r)
	}
	// Другая ошибка подпись стирает.
	saved, _ = s.SaveOneCCheck(ctx, domain.OneCCheckResult{ErrorCode: domain.OneCErrUnreachable}, t0.Add(4*time.Hour), "abcd", sysAudit())
	if saved.Reference.AuthFingerprint != "" || !saved.Reference.Stale {
		t.Errorf("подпись только при отказе учётной записи: %+v", saved.Reference)
	}

	// Смена версии (в том числе вниз): одна запись «A → B», история хранит обе.
	v0 := domain.OneCVersion{8, 3, 9, 2033}
	saved, _ = s.SaveOneCCheck(ctx, okResult(v0, "old_8_3_9_2033.rar"), t0.Add(5*time.Hour), "", sysAudit())
	if !saved.Changed || saved.Previous != "8.3.26.1540" || saved.Reference.PreviousVersion != "8.3.26.1540" || saved.Reference.Stale {
		t.Errorf("смена: %+v", saved)
	}
	items, _ := s.ListAudit(ctx, AuditFilter{Limit: 10})
	if items[0].Detail != "эталон 1С: 8.3.26.1540 → 8.3.9.2033" {
		t.Errorf("текст аудита: %q", items[0].Detail)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM onec_reference_history").Scan(&n); err != nil || n != 2 {
		t.Errorf("история версий: %d %v", n, err)
	}
	// Возврат к прежней версии не затирает дату первого появления.
	_, _ = s.SaveOneCCheck(ctx, okResult(v1, "a_8_3_26_1540.rar"), t0.Add(6*time.Hour), "", sysAudit())
	var first string
	if err := s.db.QueryRowContext(ctx, "SELECT first_seen_at FROM onec_reference_history WHERE version = '8.3.26.1540'").Scan(&first); err != nil ||
		first != formatTime(t0.Add(time.Hour)) {
		t.Errorf("first_seen_at: %q %v", first, err)
	}
}

func TestStore_OneC_SaltIsStable(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a, err := s.OneCSalt(ctx)
	if err != nil || len(a) != 32 {
		t.Fatalf("%v %d", err, len(a))
	}
	b, _ := s.OneCSalt(ctx)
	if string(a) != string(b) {
		t.Error("соль создаётся один раз")
	}
}

func TestStore_OneC_SoftwareSelections(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for _, id := range []string{"0001", "0002"} {
		if err := s.CreateMachine(ctx, machine(id, "11.100.0."+id[3:]), rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ReplaceSoftware(ctx, "0001", t0, swInv(swItem("1С:Предприятие 8.3 (8.3.22.1923)", "8.3.22.1923", 64), swItem("7-Zip", "23", 64))); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSoftwareError(ctx, "0002", "ssh_unreachable"); err != nil {
		t.Fatal(err)
	}
	states, err := s.ListSoftwareStates(ctx)
	if err != nil || len(states) != 2 || states["0001"].CollectedAt == nil || states["0002"].CollectedAt != nil || states["0002"].ErrorCode != "ssh_unreachable" {
		t.Fatalf("состояния: %+v %v", states, err)
	}
	items, err := s.ListOneCSoftware(ctx)
	if err != nil || len(items["0001"]) != 1 || items["0001"][0].Version != "8.3.22.1923" || len(items["0002"]) != 0 {
		t.Errorf("кандидаты в 1С: %+v %v", items, err)
	}
}

// Задачи без вида (записанные до миграции 0010) читаются как update; новая задача хранит свой вид.
func TestStore_Jobs_KindDefaultAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const mid = "0190a000-0000-7000-8000-000000000001"
	m := domain.Machine{ID: mid, Name: "pc-1", IP: "11.100.0.1", CreatedAt: t0, UpdatedAt: t0}
	if err := s.CreateMachine(ctx, m, domain.AuditRecord{Actor: "a.b", Caller: "panel", Action: domain.ActionMachineCreate, Result: domain.ResultOK, RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
	// Старая запись: без колонки kind.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO onec_update_jobs (id, machine_id, version, mode, state, phase, created_at, reboot_required, actor)
		VALUES (?, ?, '8.3.27.2342', 'install', 'succeeded', 'done', ?, 0, 'a.b')`, strings.Repeat("a", 32), mid, formatTime(t0)); err != nil {
		t.Fatal(err)
	}
	old, err := s.GetJob(ctx, strings.Repeat("a", 32))
	if err != nil || old.Kind != domain.KindUpdate {
		t.Fatalf("старая запись: %+v %v", old, err)
	}
	j := domain.Job{ID: strings.Repeat("b", 32), MachineID: mid, Kind: domain.KindInstall, Version: "8.3.27.2342", Mode: domain.ModeInstall, Actor: "a.b"}
	if err := s.CreateJob(ctx, j, domain.AuditRecord{Actor: "a.b", Caller: "panel", Action: domain.ActionOneCUpdate, MachineID: mid, Result: domain.ResultOK, RequestID: "r"}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetJob(ctx, j.ID)
	if err != nil || got.Kind != domain.KindInstall {
		t.Fatalf("новая запись: %+v %v", got, err)
	}
	names, err := s.ListMachineOSNames(ctx)
	if err != nil || len(names) != 0 {
		t.Errorf("без снимков названий ОС нет: %v %v", names, err)
	}
}
