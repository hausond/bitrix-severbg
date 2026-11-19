package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func maintRouterFixture(t *testing.T) (*Store, string) {
	t.Helper()
	s := openAt(t, filepath.Join(t.TempDir(), "pc-admin.db"), testBox(t))
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	return s, "r1"
}

func backupOf(reason string, body string) domain.BackupSave {
	return domain.BackupSave{Reason: reason, Content: []byte(body), SHA256: strings.Repeat("a", 64), Keep: 2}
}

func TestBackupsAreEncryptedAndLimited(t *testing.T) {
	ctx := context.Background()
	s, id := maintRouterFixture(t)
	for i := 0; i < 3; i++ {
		if _, err := s.SaveBackup(ctx, id, backupOf(domain.BackupManual, "секретный-бэкап-example-"+string(rune('a'+i))), t0.Add(time.Duration(i)*time.Minute), domain.AuditRecord{}); err != nil {
			t.Fatal(err)
		}
	}
	// pre-update не вытесняются обычными и ограничены двумя.
	for i := 0; i < 3; i++ {
		if _, err := s.SaveBackup(ctx, id, backupOf(domain.BackupPreUpdate, "pre-"+string(rune('a'+i))), t0.Add(time.Hour+time.Duration(i)*time.Minute), domain.AuditRecord{}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListBackups(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var manual, pre int
	for _, b := range list {
		if b.Content != nil {
			t.Fatal("в списке есть содержимое")
		}
		if b.Reason == domain.BackupPreUpdate {
			pre++
		} else {
			manual++
		}
	}
	if manual != 2 || pre != 2 {
		t.Fatalf("обычных %d, pre-update %d", manual, pre)
	}
	// Открытого текста нет ни в одном столбце.
	rows, err := s.db.Query("SELECT content_enc, sha256 FROM router_backups")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var enc, sum string
		if err := rows.Scan(&enc, &sum); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "секрет") || strings.Contains(enc, "pre-") {
			t.Fatalf("содержимое в базе: %.20s…", enc)
		}
		n++
	}
	if n != 4 {
		t.Fatalf("строк %d", n)
	}
	got, err := s.GetBackup(ctx, id, list[0].ID)
	if err != nil || len(got.Content) == 0 {
		t.Fatalf("GetBackup: %v", err)
	}
	// Чужой роутер и несуществующий номер.
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), rtPwOne)
	if _, err := s.GetBackup(ctx, "r2", list[0].ID); err != ErrBackupNotFound {
		t.Fatalf("бэкап чужого роутера: %v", err)
	}
	if err := s.DeleteBackup(ctx, "r2", list[0].ID, t0, domain.AuditRecord{Actor: "t", Action: domain.ActionRouterBackupDelete, Result: domain.ResultOK}); err != ErrBackupNotFound {
		t.Fatalf("удаление чужого: %v", err)
	}
	if err := s.DeleteBackup(ctx, id, list[0].ID, t0, domain.AuditRecord{Actor: "t", Action: domain.ActionRouterBackupDelete, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	// Удаление роутера уносит бэкапы.
	if _, err := s.db.Exec("DELETE FROM routers WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	var left int
	_ = s.db.QueryRow("SELECT count(*) FROM router_backups").Scan(&left)
	if left != 0 {
		t.Fatalf("бэкапы остались после удаления роутера: %d", left)
	}
}

func TestMaintenanceLifecycleAndEvents(t *testing.T) {
	ctx := context.Background()
	s, id := maintRouterFixture(t)
	if _, err := s.SaveRouterCheck(ctx, id, okOutcome(), t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	rec := routerRec(domain.ActionRouterReboot)
	opID, err := s.StartMaintenance(ctx, domain.MaintenanceOp{RouterID: id, Kind: domain.MaintReboot, VersionBefore: "7.14.3", Actor: "u"}, t0, rec)
	if err != nil || opID == 0 {
		t.Fatalf("%d %v", opID, err)
	}
	if _, err := s.StartMaintenance(ctx, domain.MaintenanceOp{RouterID: id, Kind: domain.MaintReboot}, t0, domain.AuditRecord{}); err != ErrMaintRunning {
		t.Fatalf("вторая операция: %v", err)
	}
	if busy, _ := s.AnyMaintenanceRunning(ctx); !busy {
		t.Fatal("нет running")
	}
	d := int64(95)
	op, err := s.FinishMaintenance(ctx, opID, MaintFinish{State: domain.MaintNotReturned, Downtime: &d}, t0.Add(time.Hour), rec)
	if err != nil || op.State != domain.MaintNotReturned || op.FinishedAt == nil {
		t.Fatalf("%+v %v", op, err)
	}
	if open, _ := s.HasOpenEvent(ctx, id, domain.EventMaintAttention); !open {
		t.Fatal("нет события «ожидает осмотра»")
	}
	if end, _ := s.LastMaintenanceEnd(ctx, id); end == nil || !end.Equal(t0.Add(time.Hour)) {
		t.Fatalf("конец: %v", end)
	}
	// Перезапуск посреди операции.
	id2, err := s.StartMaintenance(ctx, domain.MaintenanceOp{RouterID: id, Kind: domain.MaintUpdate}, t0.Add(2*time.Hour), domain.AuditRecord{})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.InterruptRunningMaintenance(ctx, t0.Add(3*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("прервано %d: %v", n, err)
	}
	got, _ := s.LatestMaintenance(ctx, id)
	if got.ID != id2 || got.State != domain.MaintInterrupted || got.Code != domain.MaintCodeServiceRestarted {
		t.Fatalf("%+v", got)
	}
	// Тихий запуск без аудита не пишет запись аудита.
	items, _ := s.ListAudit(ctx, AuditFilter{MachineID: id, Limit: 100})
	for _, it := range items {
		if strings.Contains(it.Detail, "7.14.3") || strings.Contains(it.Detail, "203.0.113") {
			t.Fatalf("в аудите значения: %+v", it)
		}
	}
}

func TestApprovedVersionsAndUpdateInfo(t *testing.T) {
	ctx := context.Background()
	s, id := maintRouterFixture(t)
	rec := routerRec(domain.ActionRouterUpdateApprove)
	if _, err := s.SetApprovedVersion(ctx, 7, "7.15.1", "admin1", t0, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetApprovedVersion(ctx, 7, "7.15.2", "admin2", t0.Add(time.Hour), rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetApprovedVersion(ctx, 6, "6.49.10", "admin1", t0, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetApprovedVersion(ctx, 8, "8.1", "admin1", t0, rec); err == nil {
		t.Fatal("линейка 8 принята")
	}
	list, err := s.ListApprovedVersions(ctx)
	if err != nil || len(list) != 2 || list[0].Major != 6 || list[1].Version != "7.15.2" || list[1].ApprovedBy != "admin2" {
		t.Fatalf("%+v %v", list, err)
	}
	free := int64(50 << 20)
	u := domain.UpdateInfo{CheckedAt: t0, Channel: "stable", Installed: "7.14.3", Latest: "7.15.2", StatusText: "New version is available",
		FirmwareCurrent: "6.1", FirmwareUpgrade: "6.2", Architecture: "arm", FreeSpace: &free}
	if err := s.SaveUpdateInfo(ctx, id, u, domain.AuditRecord{}, t0); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetUpdateInfo(ctx, id)
	if err != nil || got == nil || got.Latest != "7.15.2" || got.FreeSpace == nil || *got.FreeSpace != free {
		t.Fatalf("%+v %v", got, err)
	}
	rows, err := s.ListUpdateRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].Update == nil || rows[0].Update.Channel != "stable" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestMaintenanceAccessFlagAndBackupDue(t *testing.T) {
	ctx := context.Background()
	s, id := maintRouterFixture(t)
	if _, err := s.SaveRouterCheck(ctx, id, okOutcome(), t0, routerRec(domain.ActionRouterCheck)); err != nil {
		t.Fatal(err)
	}
	f := false
	if _, err := s.UpdateRouter(ctx, id, domain.RouterPatch{ReadOnly: &f}, t0, routerRec(domain.ActionRouterUpdate)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveRouterAccess(ctx, id, domain.RouterAccess{Username: "pcadmin", KeyType: "ed25519", Fingerprint: "SHA256:x", InstalledAt: t0}, false, t0, routerRec(domain.ActionRouterInstallAccess)); err != nil {
		t.Fatal(err)
	}
	r, _ := s.GetRouter(ctx, id)
	if r.Access == nil || r.Access.Maintenance {
		t.Fatalf("по умолчанию права обслуживания включены: %+v", r.Access)
	}
	if due, _ := s.ListBackupDue(ctx, time.Hour, time.Hour, t0.Add(48*time.Hour)); len(due) != 0 {
		t.Fatalf("пора без прав обслуживания: %v", due)
	}
	r, err := s.SetMaintenanceAccess(ctx, id, true, t0, routerRec(domain.ActionRouterMaintAccess))
	if err != nil || r.Access == nil || !r.Access.Maintenance {
		t.Fatalf("%+v %v", r.Access, err)
	}
	if due, _ := s.ListBackupDue(ctx, time.Hour, time.Hour, t0.Add(48*time.Hour)); len(due) != 1 {
		t.Fatalf("не пора: %v", due)
	}
	// Свежая попытка — не пора; после неудачи — через retry.
	if err := s.MarkBackupAttempt(ctx, id, t0.Add(47*time.Hour), "fetch_failed"); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.ListBackupDue(ctx, 24*time.Hour, 3*time.Hour, t0.Add(48*time.Hour)); len(due) != 0 {
		t.Fatalf("повтор до срока: %v", due)
	}
	if due, _ := s.ListBackupDue(ctx, 24*time.Hour, 3*time.Hour, t0.Add(51*time.Hour)); len(due) != 1 {
		t.Fatalf("повтор не наступил: %v", due)
	}
	// Идёт операция — не пора.
	if _, err := s.StartMaintenance(ctx, domain.MaintenanceOp{RouterID: id, Kind: domain.MaintReboot}, t0, domain.AuditRecord{}); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.ListBackupDue(ctx, time.Hour, time.Hour, t0.Add(100*time.Hour)); len(due) != 0 {
		t.Fatalf("бэкап во время операции: %v", due)
	}
}
