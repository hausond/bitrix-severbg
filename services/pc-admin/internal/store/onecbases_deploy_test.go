package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func TestStore_BaseAssignments_SetBulkAndGuards(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for _, id := range []string{"0001", "0002"} {
		if err := s.CreateMachine(ctx, machine(id, "11.100.0."+id[3:]), rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
	}
	for i, n := range []string{"А", "Б", "В"} {
		c := catItem(fmt.Sprintf("b%d", i), "База "+n, "srv", fmt.Sprintf("r%d", i))
		if err := s.CreateOneCBaseCatalog(ctx, c, rec(domain.ActionOneCBaseCreate)); err != nil {
			t.Fatal(err)
		}
	}
	var rec1 domain.AuditRecord
	set := func(machine string, ids ...string) (int, int, error) {
		return s.SetMachineAssignments(ctx, machine, ids, "admin", t0, func(added, removed int) domain.AuditRecord {
			rec1 = rec(domain.ActionOneCBasesAssign)
			rec1.MachineID = machine
			rec1.Detail = fmt.Sprintf("+%d -%d", added, removed)
			return rec1
		})
	}
	if a, r, err := set("0001", "b0", "b1"); err != nil || a != 2 || r != 0 {
		t.Fatalf("первое назначение: %d %d %v", a, r, err)
	}
	// Идемпотентно: тот же набор — ни добавлений, ни снятий.
	if a, r, err := set("0001", "b1", "b0"); err != nil || a != 0 || r != 0 {
		t.Fatalf("повтор: %d %d %v", a, r, err)
	}
	if a, r, err := set("0001", "b1", "b2"); err != nil || a != 1 || r != 1 {
		t.Fatalf("замена: %d %d %v", a, r, err)
	}
	got, err := s.ListMachineAssignedBases(ctx, "0001")
	if err != nil || len(got) != 2 {
		t.Fatalf("набор: %+v %v", got, err)
	}
	// Неизвестные машина и база — отказ без частичных изменений.
	if _, _, err := set("9999", "b0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("неизвестная машина: %v", err)
	}
	if _, _, err := set("0001", "b0", "нет"); !errors.Is(err, ErrBaseNotFound) {
		t.Errorf("неизвестная база: %v", err)
	}
	if got, _ := s.ListMachineAssignedBases(ctx, "0001"); len(got) != 2 {
		t.Errorf("частичное изменение: %+v", got)
	}
	// Удалять назначенную запись каталога нельзя.
	if err := s.DeleteOneCBaseCatalog(ctx, "b1", t0, rec(domain.ActionOneCBaseDelete)); !errors.Is(err, ErrBaseAssigned) {
		t.Errorf("удаление назначенной: %v", err)
	}
	// Массовое: одна запись аудита на машину; отказ целиком при неизвестной машине.
	var n int
	res, err := s.BulkAssign(ctx, []string{"0001", "0002"}, []string{"b0"}, []string{"b1"}, "admin", t0, func(machineID string, added, removed int) domain.AuditRecord {
		n++
		r := rec(domain.ActionOneCBasesAssign)
		r.MachineID = machineID
		return r
	})
	if err != nil || res.Machines != 2 || res.Added != 2 || res.Removed != 1 || n != 2 {
		t.Fatalf("массовое: %+v %v, аудит %d", res, err, n)
	}
	if _, err := s.BulkAssign(ctx, []string{"0002", "9999"}, nil, []string{"b0"}, "admin", t0, func(string, int, int) domain.AuditRecord { return rec(domain.ActionOneCBasesAssign) }); !errors.Is(err, ErrNotFound) {
		t.Errorf("неизвестная машина: %v", err)
	}
	if got, _ := s.ListMachineAssignedBases(ctx, "0002"); len(got) != 1 {
		t.Errorf("частичное снятие: %+v", got)
	}
	all, err := s.ListAssignedBases(ctx)
	if err != nil || len(all["0001"]) != 2 || len(all["0002"]) != 1 {
		t.Errorf("все назначения: %v %v", all, err)
	}
	// Удаление машины убирает её назначения и состояние (каскад), записи каталога остаются.
	d := domain.BasesDeploy{MachineID: "0002", State: domain.DeployApplied, AppliedSetHash: "h", Verified: true}
	if err := s.SaveBasesDeploy(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMachine(ctx, "0002", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListAssignedBases(ctx); len(all["0002"]) != 0 {
		t.Errorf("назначения удалённой машины остались: %v", all["0002"])
	}
	if ds, _ := s.ListBasesDeploys(ctx); len(ds) != 0 {
		t.Errorf("состояние удалённой машины осталось: %v", ds)
	}
	if cat, _ := s.ListOneCBaseCatalog(ctx); len(cat) != 3 {
		t.Errorf("каталог: %d", len(cat))
	}
	// Состояние для неизвестной машины — ErrNotFound.
	if err := s.SaveBasesDeploy(ctx, domain.BasesDeploy{MachineID: "9999", State: domain.DeployNever}); !errors.Is(err, ErrNotFound) {
		t.Errorf("состояние неизвестной машины: %v", err)
	}
}

func TestStore_BasesDeploy_RoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	if d, err := s.GetBasesDeploy(ctx, "0001"); err != nil || d.State != domain.DeployNever || d.AppliedAt != nil || d.AppliedSetHash != "" {
		t.Fatalf("по умолчанию: %+v %v", d, err)
	}
	at := t0.Add(time.Minute)
	want := domain.BasesDeploy{MachineID: "0001", State: domain.DeployFailed, AppliedAt: &t0, AppliedSetHash: "abc", LastAttemptAt: &at, ErrorCode: "write_failed", Verified: false}
	if err := s.SaveBasesDeploy(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetBasesDeploy(ctx, "0001")
	if err != nil || got.State != want.State || got.AppliedAt == nil || !got.AppliedAt.Equal(t0) || got.LastAttemptAt == nil || !got.LastAttemptAt.Equal(at) ||
		got.AppliedSetHash != "abc" || got.ErrorCode != "write_failed" || got.Verified {
		t.Fatalf("круг: %+v %v", got, err)
	}
	want.State, want.ErrorCode, want.Verified = domain.DeployApplied, "", true
	if err := s.SaveBasesDeploy(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetBasesDeploy(ctx, "0001"); got.State != domain.DeployApplied || got.ErrorCode != "" || !got.Verified {
		t.Errorf("обновление: %+v", got)
	}
}
