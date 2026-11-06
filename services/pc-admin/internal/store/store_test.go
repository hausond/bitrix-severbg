package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

var t0 = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

// open — база с ключом шифрования паролей (как в рабочей установке).
func open(t *testing.T) *Store {
	return openAt(t, filepath.Join(t.TempDir(), "pc-admin.db"), testBox(t))
}

// openAt открывает базу по пути; box == nil — без ключа шифрования.
func openAt(t *testing.T, path string, box *secretbox.Box) *Store {
	t.Helper()
	var opts []Option
	if box != nil {
		opts = append(opts, WithSecretBox(box))
	}
	s, err := Open(context.Background(), path, func() time.Time { return t0 }, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func testBox(t *testing.T) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func machine(id, ip string) domain.Machine {
	return domain.Machine{ID: id, Name: "PC-" + id, IP: ip, CreatedAt: t0, UpdatedAt: t0}
}

func rec(action string) domain.AuditRecord {
	return domain.AuditRecord{Actor: "admin.test", Caller: "panel", Action: action, Result: domain.ResultOK, RequestID: "req-1"}
}

func TestStore_MachineLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	group, assignee := "Кабинет 5", "Тестов Т. Т."
	m := machine("0001", "11.100.0.1")
	m.Group, m.Assignee, m.ReadOnly = &group, &assignee, true
	if err := s.CreateMachine(ctx, m, rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMachine(ctx, "0001")
	if err != nil {
		t.Fatal(err)
	}
	if got.IP != "11.100.0.1" || *got.Group != group || *got.Assignee != assignee || !got.ReadOnly ||
		got.Online != nil || got.LastSeenAt != nil || !got.CreatedAt.Equal(t0) {
		t.Errorf("прочитано: %+v", got)
	}

	newName, reset := "PC-new", ""
	later := t0.Add(time.Hour)
	upd, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Name: &newName, Group: &reset}, later, rec(domain.ActionMachineUpdate))
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != newName || upd.Group != nil || *upd.Assignee != assignee || !upd.UpdatedAt.Equal(later) {
		t.Errorf("после изменения: %+v", upd)
	}
	if err := s.DeleteMachine(ctx, "0001", later, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMachine(ctx, "0001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("после удаления: %v", err)
	}
	if err := s.DeleteMachine(ctx, "0001", later, rec(domain.ActionMachineDelete)); !errors.Is(err, ErrNotFound) {
		t.Errorf("повторное удаление: %v", err)
	}
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Name: &newName}, later, rec("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("изменение несуществующей: %v", err)
	}
}

func TestStore_IPIsUnique(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateMachine(ctx, machine("0002", "11.100.0.1"), rec("a")); !errors.Is(err, ErrIPTaken) {
		t.Errorf("дубль IP при создании: %v", err)
	}
	if err := s.CreateMachine(ctx, machine("0003", "11.100.0.3"), rec("a")); err != nil {
		t.Fatal(err)
	}
	ip := "11.100.0.1"
	if _, err := s.UpdateMachine(ctx, "0003", domain.MachinePatch{IP: &ip}, t0, rec("a")); !errors.Is(err, ErrIPTaken) {
		t.Errorf("дубль IP при изменении: %v", err)
	}
	// Неудачная операция не оставляет записи аудита (транзакция откатилась).
	entries, err := s.ListAudit(ctx, AuditFilter{Limit: 50})
	if err != nil || len(entries) != 2 {
		t.Errorf("аудит: %d записей, %v", len(entries), err)
	}
}

func TestStore_ListMachinesPaging(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a, b := "A", "B"
	online := true
	for i, id := range []string{"0001", "0002", "0003", "0004"} {
		m := machine(id, "11.100.0."+string(rune('1'+i)))
		if i%2 == 0 {
			m.Group = &a
		} else {
			m.Group = &b
		}
		if err := s.CreateMachine(ctx, m, rec("a")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0004", CollectedAt: t0, Online: true}); err != nil {
		t.Fatal(err)
	}

	page, err := s.ListMachines(ctx, MachineFilter{Limit: 3})
	if err != nil || len(page) != 3 || page[0].ID != "0001" {
		t.Fatalf("первая страница: %v, %v", page, err)
	}
	page, err = s.ListMachines(ctx, MachineFilter{AfterID: "0003", Limit: 3})
	if err != nil || len(page) != 1 || page[0].ID != "0004" {
		t.Errorf("вторая страница: %v, %v", page, err)
	}
	page, err = s.ListMachines(ctx, MachineFilter{Group: &a, Limit: 10})
	if err != nil || len(page) != 2 {
		t.Errorf("фильтр по группе: %v, %v", page, err)
	}
	page, err = s.ListMachines(ctx, MachineFilter{Online: &online, Limit: 10})
	if err != nil || len(page) != 1 || page[0].Online == nil || !*page[0].Online {
		t.Errorf("фильтр online: %v, %v", page, err)
	}
}

func TestStore_ImportMachines(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec("a")); err != nil {
		t.Fatal(err)
	}
	batch := []domain.Machine{machine("0002", "11.100.0.1"), machine("0003", "11.100.0.3"), machine("0004", "11.100.0.4")}

	created, skipped, err := s.ImportMachines(ctx, batch, true, t0, rec(domain.ActionMachineImport))
	if err != nil || created != 2 || skipped != 1 {
		t.Fatalf("dry_run: %d/%d, %v", created, skipped, err)
	}
	all, _ := s.ListMachines(ctx, MachineFilter{Limit: 10})
	if len(all) != 1 {
		t.Errorf("dry_run записал машины: %d", len(all))
	}

	created, skipped, err = s.ImportMachines(ctx, batch, false, t0, rec(domain.ActionMachineImport))
	if err != nil || created != 2 || skipped != 1 {
		t.Fatalf("импорт: %d/%d, %v", created, skipped, err)
	}
	all, _ = s.ListMachines(ctx, MachineFilter{Limit: 10})
	if len(all) != 3 {
		t.Errorf("после импорта: %d машин", len(all))
	}
	entries, _ := s.ListAudit(ctx, AuditFilter{Limit: 10})
	if len(entries) != 2 || entries[0].Action != domain.ActionMachineImport || entries[0].Detail != "создано 2, пропущено 1" ||
		entries[0].MachineID != "" {
		t.Errorf("аудит импорта: %+v", entries)
	}
}

func TestStore_AuditFilterAndCursor(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i, actor := range []string{"admin.one", "admin.two", "admin.one"} {
		r := rec("machine.update")
		r.Actor, r.MachineID = actor, "m"+string(rune('1'+i%2))
		if err := s.AppendAudit(ctx, r, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListAudit(ctx, AuditFilter{Limit: 2})
	if err != nil || len(all) != 2 || all[0].ID != 3 || all[1].ID != 2 {
		t.Fatalf("от новых к старым: %+v, %v", all, err)
	}
	rest, _ := s.ListAudit(ctx, AuditFilter{BeforeID: 2, Limit: 10})
	if len(rest) != 1 || rest[0].ID != 1 {
		t.Errorf("курсор: %+v", rest)
	}
	byActor, _ := s.ListAudit(ctx, AuditFilter{Actor: "admin.two", Limit: 10})
	if len(byActor) != 1 || byActor[0].Actor != "admin.two" {
		t.Errorf("фильтр по администратору: %+v", byActor)
	}
	byMachine, _ := s.ListAudit(ctx, AuditFilter{MachineID: "m1", Limit: 10})
	if len(byMachine) != 2 {
		t.Errorf("фильтр по машине: %+v", byMachine)
	}
}

func TestStore_AuditSurvivesMachineDelete(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), func() domain.AuditRecord {
		r := rec(domain.ActionMachineCreate)
		r.MachineID = "0001"
		return r
	}()); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMachine(ctx, "0001", t0, func() domain.AuditRecord {
		r := rec(domain.ActionMachineDelete)
		r.MachineID = "0001"
		return r
	}()); err != nil {
		t.Fatal(err)
	}
	entries, _ := s.ListAudit(ctx, AuditFilter{MachineID: "0001", Limit: 10})
	if len(entries) != 2 {
		t.Errorf("записей об удалённой машине: %d, ждали 2", len(entries))
	}
}

func TestStore_Idempotency(t *testing.T) {
	ctx := context.Background()
	now := t0
	s, err := Open(ctx, filepath.Join(t.TempDir(), "pc-admin.db"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ttl := 24 * time.Hour

	b, err := s.Begin(ctx, "panel", "panel:m:1", "h1", ttl)
	if err != nil || b.State != BeginNew {
		t.Fatalf("первый Begin: %+v, %v", b, err)
	}
	if b, _ = s.Begin(ctx, "panel", "panel:m:1", "h1", ttl); b.State != BeginConflict {
		t.Errorf("пока первая попытка идёт: %+v", b)
	}
	if err := s.Finish(ctx, "panel", "panel:m:1", Response{Status: 201, Body: []byte(`{"id":"x"}`)}, ttl); err != nil {
		t.Fatal(err)
	}
	b, _ = s.Begin(ctx, "panel", "panel:m:1", "h1", ttl)
	if b.State != BeginReplay || b.Response.Status != 201 || string(b.Response.Body) != `{"id":"x"}` {
		t.Errorf("повтор: %+v", b)
	}
	if b, _ = s.Begin(ctx, "panel", "panel:m:1", "h2", ttl); b.State != BeginConflict {
		t.Errorf("другое тело под тем же ключом: %+v", b)
	}
	if b, _ = s.Begin(ctx, "other", "panel:m:1", "h2", ttl); b.State != BeginNew {
		t.Errorf("ключ другого вызывающего: %+v", b)
	}

	if b, _ = s.Begin(ctx, "panel", "panel:m:2", "h", ttl); b.State != BeginNew {
		t.Fatal("новый ключ")
	}
	if err := s.Release(ctx, "panel", "panel:m:2"); err != nil {
		t.Fatal(err)
	}
	if b, _ = s.Begin(ctx, "panel", "panel:m:2", "h", ttl); b.State != BeginNew {
		t.Errorf("после Release ключ свободен: %+v", b)
	}

	now = t0.Add(25 * time.Hour)
	if b, _ = s.Begin(ctx, "panel", "panel:m:1", "h1", ttl); b.State != BeginNew {
		t.Errorf("ключ старше срока: %+v", b)
	}
}

func TestStore_Ping(t *testing.T) {
	s := open(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if err := s.Ping(context.Background()); err == nil {
		t.Error("Ping закрытой базы должен вернуть ошибку")
	}
}

func TestStore_MachinePassword(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	m := machine("0001", "11.100.0.1")
	m.SSHPassword = domain.Secret("example-store-machine-pw")
	if err := s.CreateMachine(ctx, m, rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMachine(ctx, "0001")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.RevealPassword(got.SSHPassword); err != nil || plain != "example-store-machine-pw" || got.LastErrorCode != nil {
		t.Errorf("пароль машины: %+v, %v", got, err)
	}
	if strings.Contains(got.SSHPassword.Reveal(), "example-store-machine-pw") {
		t.Error("из базы пароль пришёл открытым текстом")
	}

	// Смена пароля патчем, потом сброс пустым значением — видно как пустой Secret.
	pw := domain.Secret("example-own-pw-2")
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Password: &pw}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetMachine(ctx, "0001")
	if plain, err := s.RevealPassword(got.SSHPassword); err != nil || plain != "example-own-pw-2" {
		t.Errorf("после смены: %v", err)
	}
	clear := domain.Secret("")
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Password: &clear}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetMachine(ctx, "0001"); got.SSHPassword != "" {
		t.Errorf("после сброса: %+v", got.SSHPassword)
	}
}
