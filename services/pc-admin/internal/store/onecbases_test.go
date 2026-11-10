package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func srvBase(source, name, srvr, ref string, profiles int) domain.OneCBase {
	return domain.OneCBase{Source: source, Name: name, Kind: domain.BaseKindServer, Srvr: srvr, Ref: ref, Profiles: profiles, GUID: "4b9e2c7a-1111-2222-3333-444455556666"}
}

func TestStore_OneCBases_ReplaceKeepsOldOnError(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	if st, err := s.GetOneCBasesState(ctx, "0001"); err != nil || st.CollectedAt != nil || st.Count != 0 || st.AttemptedAt != nil {
		t.Fatalf("до сбора: %+v %v", st, err)
	}
	col := domain.OneCBasesCollected{
		Bases:                []domain.OneCBase{srvBase("common", "Бух", "srv", "buh", 1), srvBase("user", "Бух", "srv", "buh", 2)},
		UserProfilesWithList: 2, CommonListsFound: 1, UnsupportedCommonPaths: 1, DroppedSensitiveKeys: 4,
	}
	if err := s.ReplaceOneCBases(ctx, "0001", t0, col); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetOneCBasesState(ctx, "0001")
	if st.CollectedAt == nil || !st.CollectedAt.Equal(t0) || st.Count != 2 || st.UserProfilesWithList != 2 || st.DroppedSensitiveKeys != 4 ||
		st.CommonListsFound != 1 || st.UnsupportedCommonPaths != 1 || st.ErrorCode != "" {
		t.Errorf("состояние: %+v", st)
	}
	items, err := s.ListMachineOneCBases(ctx, "0001")
	if err != nil || len(items) != 2 || items[0].Source != "common" || items[1].Profiles != 2 {
		t.Fatalf("снимок: %+v %v", items, err)
	}

	// Неудача: снимок и счётчики остаются, причина и время попытки записываются.
	later := t0.Add(time.Hour)
	if err := s.MarkOneCBasesError(ctx, "0001", later, "ssh_unreachable"); err != nil {
		t.Fatal(err)
	}
	st, _ = s.GetOneCBasesState(ctx, "0001")
	if st.ErrorCode != "ssh_unreachable" || st.Count != 2 || !st.CollectedAt.Equal(t0) || !st.AttemptedAt.Equal(later) {
		t.Errorf("после неудачи: %+v", st)
	}
	if items, _ := s.ListMachineOneCBases(ctx, "0001"); len(items) != 2 {
		t.Errorf("прежний снимок должен остаться: %+v", items)
	}

	// Удача заменяет снимок целиком и снимает ошибку.
	if err := s.ReplaceOneCBases(ctx, "0001", later, domain.OneCBasesCollected{Bases: []domain.OneCBase{srvBase("user", "ЗУП", "srv", "zup", 1)}}); err != nil {
		t.Fatal(err)
	}
	st, _ = s.GetOneCBasesState(ctx, "0001")
	items, _ = s.ListMachineOneCBases(ctx, "0001")
	if st.ErrorCode != "" || st.Count != 1 || len(items) != 1 || items[0].Ref != "zup" {
		t.Errorf("после замены: %+v %+v", st, items)
	}
}

func TestStore_OneCBases_NoMachineAndCascade(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.ReplaceOneCBases(ctx, "nope", t0, domain.OneCBasesCollected{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("замена для несуществующей машины: %v", err)
	}
	if err := s.MarkOneCBasesError(ctx, "nope", t0, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ошибка для несуществующей машины: %v", err)
	}
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec(domain.ActionMachineCreate)); err != nil {
		t.Fatal(err)
	}
	_ = s.ReplaceOneCBases(ctx, "0001", t0, domain.OneCBasesCollected{Bases: []domain.OneCBase{srvBase("user", "Бух", "srv", "buh", 1)}})
	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.ListAllOneCBases(ctx); len(rows) != 0 {
		t.Errorf("снимок должен удаляться вместе с машиной: %+v", rows)
	}
}

func TestStore_OneCBases_SummaryAndMachines(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i, ip := range []string{"11.100.0.1", "11.100.0.2", "11.100.0.3"} {
		if err := s.CreateMachine(ctx, machine(fmt.Sprintf("000%d", i+1), ip), rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
	}
	buh := srvBase("user", "Бух", "SRV", "BUH", 1)
	_ = s.ReplaceOneCBases(ctx, "0001", t0, domain.OneCBasesCollected{Bases: []domain.OneCBase{buh, srvBase("common", "Бух", "srv", "buh", 1)}})
	_ = s.ReplaceOneCBases(ctx, "0002", t0.Add(time.Minute), domain.OneCBasesCollected{Bases: []domain.OneCBase{buh}})
	_ = s.MarkOneCBasesError(ctx, "0003", t0, "ssh_unreachable")

	sum, err := s.OneCBasesCollectionSummary(ctx)
	if err != nil || sum.Total != 3 || sum.OK != 2 || sum.Error != 1 || sum.LastCollectedAt == nil || !sum.LastCollectedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("итог: %+v %v", sum, err)
	}
	counts, _ := s.OneCBaseMachineCounts(ctx)
	if counts[domain.ServerBaseKey("srv", "buh")] != 2 {
		t.Errorf("число машин: %v", counts)
	}
	ms, err := s.FoundBaseMachines(ctx, domain.ServerBaseKey("srv", "buh"))
	if err != nil || len(ms) != 2 || len(ms[0].Sources) != 2 || len(ms[1].Sources) != 1 {
		t.Errorf("машины с базой: %+v %v", ms, err)
	}
}

func catItem(id, name, srvr, ref string) domain.OneCBaseCatalogItem {
	return domain.OneCBaseCatalogItem{ID: id, Name: name, Srvr: srvr, Ref: ref, Folder: "/F", OrderInList: 1,
		GUID: domain.StableBaseGUID(srvr, ref), Enabled: true, CreatedAt: t0, UpdatedAt: t0, CreatedBy: "admin.test"}
}

func TestStore_OneCBaseCatalog_CRUDAndUniqueness(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a := rec(domain.ActionOneCBaseCreate)
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a1", "Бухгалтерия", "srv:1541", "buh"), a); err != nil {
		t.Fatal(err)
	}
	// Тот же сервер и имя (иной регистр, в том числе кириллицы) — конфликт; то же название — конфликт.
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a2", "Другая", "SRV:1541", "BUH"), a); !errors.Is(err, ErrBaseKeyTaken) {
		t.Errorf("повтор ключа: %v", err)
	}
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a2", "бухгалтерия", "srv:1541", "zup"), a); !errors.Is(err, ErrBaseNameTaken) {
		t.Errorf("повтор названия: %v", err)
	}
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a3", "Кириллица", "srv", "База"), a); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a4", "Кириллица 2", "srv", "БАЗА"), a); !errors.Is(err, ErrBaseKeyTaken) {
		t.Errorf("кириллица в ref без учёта регистра: %v", err)
	}

	newName, newRef := "Бух 2", "buh2"
	got, err := s.UpdateOneCBaseCatalog(ctx, "a1", domain.OneCBasePatch{Name: &newName, Ref: &newRef}, t0.Add(time.Hour), rec(domain.ActionOneCBaseUpdate))
	if err != nil || got.Name != newName || got.Ref != newRef || got.GUID != domain.StableBaseGUID("srv:1541", "buh2") || !got.UpdatedAt.After(t0) {
		t.Fatalf("правка: %+v %v", got, err)
	}
	clash := "База"
	if _, err := s.UpdateOneCBaseCatalog(ctx, "a1", domain.OneCBasePatch{Srvr: strPtr("srv"), Ref: &clash}, t0, rec(domain.ActionOneCBaseUpdate)); !errors.Is(err, ErrBaseKeyTaken) {
		t.Errorf("правка в занятый ключ: %v", err)
	}
	if _, err := s.UpdateOneCBaseCatalog(ctx, "zz", domain.OneCBasePatch{Name: &newName}, t0, rec(domain.ActionOneCBaseUpdate)); !errors.Is(err, ErrBaseNotFound) {
		t.Errorf("правка несуществующей: %v", err)
	}
	if err := s.DeleteOneCBaseCatalog(ctx, "a3", t0, rec(domain.ActionOneCBaseDelete)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteOneCBaseCatalog(ctx, "a3", t0, rec(domain.ActionOneCBaseDelete)); !errors.Is(err, ErrBaseNotFound) {
		t.Errorf("повторное удаление: %v", err)
	}
	items, err := s.ListOneCBaseCatalog(ctx)
	if err != nil || len(items) != 1 || items[0].ID != "a1" {
		t.Errorf("список: %+v %v", items, err)
	}
}

func strPtr(s string) *string { return &s }

func TestStore_OneCBaseCatalog_Limit(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i := range domain.MaxOneCBaseCatalog {
		c := catItem(fmt.Sprintf("id%03d", i), fmt.Sprintf("База %d", i), "srv", fmt.Sprintf("b%d", i))
		if err := s.CreateOneCBaseCatalog(ctx, c, rec(domain.ActionOneCBaseCreate)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateOneCBaseCatalog(ctx, catItem("extra", "Лишняя", "srv", "extra"), rec(domain.ActionOneCBaseCreate)); !errors.Is(err, ErrBaseCatalogFull) {
		t.Errorf("предел каталога: %v", err)
	}
}

func TestStore_OneCBaseCatalog_AuditWithoutValues(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a := rec(domain.ActionOneCBaseCreate)
	a.Detail = "id=a1 fields=name,srvr"
	if err := s.CreateOneCBaseCatalog(ctx, catItem("a1", "Секретная база", "srv-hidden", "ref-hidden"), a); err != nil {
		t.Fatal(err)
	}
	entries, err := s.ListAudit(ctx, AuditFilter{Limit: 10})
	if err != nil || len(entries) != 1 {
		t.Fatalf("аудит: %+v %v", entries, err)
	}
	dump := fmt.Sprintf("%+v", entries)
	for _, v := range []string{"Секретная база", "srv-hidden", "ref-hidden"} {
		if strings.Contains(dump, v) {
			t.Errorf("в аудите есть значение %q", v)
		}
	}
}
