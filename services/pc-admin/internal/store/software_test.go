package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func swItem(name, version string, arch int) domain.SoftwareItem {
	return domain.SoftwareItem{Name: name, Version: version, Publisher: "Example", Arch: arch}
}

func swInv(items ...domain.SoftwareItem) domain.SoftwareInventory {
	return domain.SoftwareInventory{Items: items}
}

func names(items []domain.SoftwareItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name+"@"+it.Version)
	}
	return out
}

func TestStore_Software_ReplaceAndState(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	// Опросов не было — пустое состояние.
	if st, err := s.GetSoftwareState(ctx, "0001"); err != nil || st.CollectedAt != nil || st.Count != 0 || st.ErrorCode != "" {
		t.Fatalf("до опроса: %+v %v", st, err)
	}
	date := "2026-03-04"
	first := swItem("Example Office", "16.0", 64)
	first.InstallDate = &date
	if err := s.ReplaceSoftware(ctx, "0001", t0, swInv(first, swItem("Пример", "1", 32))); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetSoftwareState(ctx, "0001")
	if st.CollectedAt == nil || !st.CollectedAt.Equal(t0) || st.Count != 2 || st.Truncated || st.ErrorCode != "" {
		t.Errorf("состояние: %+v", st)
	}
	items, err := s.ListSoftware(ctx, "0001")
	if err != nil || len(items) != 2 || items[0].Name != "Example Office" || *items[0].InstallDate != date ||
		items[1].InstallDate != nil || items[1].Arch != 32 {
		t.Fatalf("список: %+v %v", items, err)
	}

	// Новый список заменяет прежний целиком; обрезанный помечается.
	later := t0.Add(time.Hour)
	if err := s.ReplaceSoftware(ctx, "0001", later, domain.SoftwareInventory{Items: []domain.SoftwareItem{swItem("Only", "1", 64)}, Truncated: true}); err != nil {
		t.Fatal(err)
	}
	items, _ = s.ListSoftware(ctx, "0001")
	st, _ = s.GetSoftwareState(ctx, "0001")
	if len(items) != 1 || items[0].Name != "Only" || !st.Truncated || st.Count != 1 || !st.CollectedAt.Equal(later) {
		t.Errorf("после замены: %+v %+v", items, st)
	}
	// Пустой удачный список — тоже замена.
	if err := s.ReplaceSoftware(ctx, "0001", later, swInv()); err != nil {
		t.Fatal(err)
	}
	if items, _ = s.ListSoftware(ctx, "0001"); len(items) != 0 {
		t.Errorf("пустой список должен очищать: %+v", items)
	}
}

func TestStore_Software_ReplaceIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceSoftware(ctx, "0001", t0, swInv(swItem("Old A", "1", 64), swItem("Old B", "1", 64))); err != nil {
		t.Fatal(err)
	}
	// Дубль ключа в середине записи ломает транзакцию: прежний список и состояние должны уцелеть.
	bad := swInv(swItem("New", "1", 64), swItem("New", "1", 64), swItem("New 2", "1", 64))
	if err := s.ReplaceSoftware(ctx, "0001", t0.Add(time.Hour), bad); err == nil {
		t.Fatal("ожидалась ошибка записи")
	}
	items, _ := s.ListSoftware(ctx, "0001")
	st, _ := s.GetSoftwareState(ctx, "0001")
	if got := names(items); len(got) != 2 || got[0] != "Old A@1" || got[1] != "Old B@1" || st.Count != 2 || !st.CollectedAt.Equal(t0) {
		t.Errorf("прежний список должен остаться: %v %+v", got, st)
	}
}

func TestStore_Software_ErrorKeepsList(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	// Опроса ещё не было: состояние создаётся с причиной и без времени.
	if err := s.MarkSoftwareError(ctx, "0001", "unreachable"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetSoftwareState(ctx, "0001"); st.ErrorCode != "unreachable" || st.CollectedAt != nil || st.Count != 0 {
		t.Errorf("ошибка до первого опроса: %+v", st)
	}
	if err := s.ReplaceSoftware(ctx, "0001", t0, swInv(swItem("A", "1", 64))); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetSoftwareState(ctx, "0001"); st.ErrorCode != "" {
		t.Errorf("удачный опрос снимает причину: %+v", st)
	}
	if err := s.MarkSoftwareError(ctx, "0001", "auth_failed"); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetSoftwareState(ctx, "0001")
	items, _ := s.ListSoftware(ctx, "0001")
	if st.ErrorCode != "auth_failed" || st.Count != 1 || st.CollectedAt == nil || !st.CollectedAt.Equal(t0) || len(items) != 1 {
		t.Errorf("список должен остаться: %+v %+v", st, items)
	}
	// Нет машины — ErrNotFound в обоих путях.
	if err := s.MarkSoftwareError(ctx, "none", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("MarkSoftwareError: %v", err)
	}
	if err := s.ReplaceSoftware(ctx, "none", t0, swInv()); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceSoftware: %v", err)
	}
}

func TestStore_Software_CascadeAndAggregates(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	group := "Бухгалтерия"
	for i, id := range []string{"0001", "0002", "0003"} {
		m := machine(id, "11.100.0."+string(rune('1'+i)))
		if id == "0001" {
			m.Group = &group
		}
		if err := s.CreateMachine(ctx, m, rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
	}
	office16, office15 := swItem("Example Office", "16.0", 64), swItem("Example Office", "15.0", 32)
	_ = s.ReplaceSoftware(ctx, "0001", t0, swInv(office16, office15, swItem("Only 1", "1", 64)))
	_ = s.ReplaceSoftware(ctx, "0002", t0, swInv(office16))

	rows, byName, err := s.SoftwareVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.Name+"@"+r.Version] = r.Machines
	}
	if counts["Example Office@16.0"] != 2 || counts["Example Office@15.0"] != 1 || counts["Only 1@1"] != 1 || len(rows) != 3 {
		t.Errorf("версии: %v", counts)
	}
	if byName["Example Office"] != 2 || byName["Only 1"] != 1 {
		t.Errorf("машины по названию: %v", byName)
	}

	ms, err := s.SoftwareMachines(ctx, "Example Office", nil)
	if err != nil || len(ms) != 3 || ms[0].ID != "0001" || ms[0].Group == nil || *ms[0].Group != group || ms[2].ID != "0002" {
		t.Fatalf("машины: %+v %v", ms, err)
	}
	v := "15.0"
	if ms, _ = s.SoftwareMachines(ctx, "Example Office", &v); len(ms) != 1 || ms[0].Version != "15.0" {
		t.Errorf("с версией: %+v", ms)
	}
	// Название ищется точно: ни регистр, ни «%» не расширяют выборку.
	for _, name := range []string{"example office", "Example%", "Example Offic"} {
		if ms, _ = s.SoftwareMachines(ctx, name, nil); len(ms) != 0 {
			t.Errorf("название %q не должно находиться: %+v", name, ms)
		}
	}

	// Удаление машины каскадом убирает и список, и состояние.
	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if items, _ := s.ListSoftware(ctx, "0001"); len(items) != 0 {
		t.Errorf("список удалённой машины: %+v", items)
	}
	if st, _ := s.GetSoftwareState(ctx, "0001"); st.CollectedAt != nil || st.Count != 0 {
		t.Errorf("состояние удалённой машины: %+v", st)
	}
	_, byName, _ = s.SoftwareVersions(ctx)
	if byName["Example Office"] != 1 || byName["Only 1"] != 0 {
		t.Errorf("после удаления: %v", byName)
	}
}
