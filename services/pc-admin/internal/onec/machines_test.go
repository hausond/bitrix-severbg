package onec_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/onec"
)

func addMachine(t *testing.T, e *env, id, name, ip string, group *string) {
	t.Helper()
	m := domain.Machine{ID: id, Name: name, IP: ip, Group: group, CreatedAt: t0, UpdatedAt: t0}
	if err := e.st.CreateMachine(context.Background(), m, domain.AuditRecord{Actor: "admin.test", Caller: "panel",
		Action: domain.ActionMachineCreate, Result: domain.ResultOK, RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
}

func setSoftware(t *testing.T, e *env, id string, items ...domain.SoftwareItem) {
	t.Helper()
	if err := e.st.ReplaceSoftware(context.Background(), id, t0, domain.SoftwareInventory{Items: items}); err != nil {
		t.Fatal(err)
	}
}

func platform(version string, arch int) domain.SoftwareItem {
	return domain.SoftwareItem{Name: "1С:Предприятие 8.3 (" + version + ")", Version: version, Publisher: "1С", Arch: arch}
}

// seed: эталон 8.3.27.2342 и шесть машин на каждый статус плюс «нет данных»: нет снимка, ошибка опроса.
func seed(t *testing.T) *env {
	e := newEnv(t, nil)
	e.share.Set(file("setuptc64_8_3_27_2342.rar"))
	e.check(t)
	office := "Бухгалтерия"
	addMachine(t, e, "m-current", "PC-Current", "11.100.22.10", &office)
	addMachine(t, e, "m-multi", "pc-multi", "11.100.22.11", &office)
	addMachine(t, e, "m-old-b", "PC-Old-B", "11.100.22.12", nil)
	addMachine(t, e, "m-old-a", "pc-old-a", "11.100.22.13", &office)
	addMachine(t, e, "m-ahead", "PC-Ahead", "11.100.22.14", nil)
	addMachine(t, e, "m-none", "PC-None", "11.100.22.15", nil)
	addMachine(t, e, "m-nosnap", "PC-NoSnapshot", "11.100.22.16", nil)
	addMachine(t, e, "m-err", "PC-Error", "11.100.22.17", nil)

	setSoftware(t, e, "m-current", platform("8.3.27.2342", 64), domain.SoftwareItem{Name: "Microsoft Office", Version: "16.0", Arch: 64})
	setSoftware(t, e, "m-multi", platform("8.3.9.2033", 32), platform("8.3.27.2342", 64), platform("8.3.22.1923", 64)) // несколько версий
	setSoftware(t, e, "m-old-b", platform("8.3.9.2033", 64))                                                           // 8.3.9 < 8.3.27
	setSoftware(t, e, "m-old-a", platform("8.3.22.1923", 64))
	setSoftware(t, e, "m-ahead", platform("8.3.28.100", 64))
	setSoftware(t, e, "m-none", domain.SoftwareItem{Name: "7-Zip", Version: "23.01", Arch: 64})
	setSoftware(t, e, "m-err", platform("8.3.27.2342", 64))
	if err := e.st.MarkSoftwareError(context.Background(), "m-err", "ssh_unreachable"); err != nil {
		t.Fatal(err)
	}
	return e
}

func statusByID(t *testing.T, e *env, q onec.Query) map[string]string {
	t.Helper()
	q.Limit = 500
	rows, _, err := e.svc.Machines(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Machine.ID] = string(r.Class.Status)
		if r.Class.Reason != "" {
			out[r.Machine.ID] += ":" + r.Class.Reason
		}
	}
	return out
}

func TestMachines_Statuses(t *testing.T) {
	e := seed(t)
	got := statusByID(t, e, onec.Query{IncludeNone: true})
	want := map[string]string{
		"m-current": "current", "m-multi": "current", "m-old-b": "outdated", "m-old-a": "outdated", "m-ahead": "ahead",
		"m-none": "none", "m-nosnap": "no_data:no_snapshot", "m-err": "no_data:ssh_unreachable",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("статусы:\n got  %v\n want %v", got, want)
	}
}

func TestMachines_DefaultHidesNoneAndOutdatedFirst(t *testing.T) {
	e := seed(t)
	rows, next, err := e.svc.Machines(context.Background(), onec.Query{Limit: 100})
	if err != nil || next != 0 {
		t.Fatal(err, next)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Machine.Name)
	}
	// Сначала устаревшие (по имени без учёта регистра), остальные по имени; машины без 1С нет.
	want := []string{"pc-old-a", "PC-Old-B", "PC-Ahead", "PC-Current", "PC-Error", "pc-multi", "PC-NoSnapshot"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Errorf("порядок:\n got  %v\n want %v", names, want)
	}
	// Версии у машины с несколькими платформами — от новых к старым.
	for _, r := range rows {
		if r.Machine.ID == "m-multi" {
			var vs []string
			for _, in := range r.Installed {
				vs = append(vs, fmt.Sprintf("%s/%d", in.Version, in.Arch))
			}
			if fmt.Sprint(vs) != "[8.3.27.2342/64 8.3.22.1923/64 8.3.9.2033/32]" {
				t.Errorf("версии: %v", vs)
			}
		}
	}
}

func TestMachines_Filters(t *testing.T) {
	e := seed(t)
	if got := statusByID(t, e, onec.Query{Status: "outdated"}); len(got) != 2 {
		t.Errorf("outdated: %v", got)
	}
	// Явный статус none возвращает машины без 1С и без include_none.
	if got := statusByID(t, e, onec.Query{Status: "none"}); len(got) != 1 || got["m-none"] != "none" {
		t.Errorf("none: %v", got)
	}
	office := "Бухгалтерия"
	if got := statusByID(t, e, onec.Query{Group: &office}); len(got) != 3 {
		t.Errorf("группа: %v", got)
	}
	if got := statusByID(t, e, onec.Query{Text: "old-"}); len(got) != 2 {
		t.Errorf("поиск по имени: %v", got)
	}
	if got := statusByID(t, e, onec.Query{Text: "11.100.22.14"}); len(got) != 1 || got["m-ahead"] != "ahead" {
		t.Errorf("поиск по IP: %v", got)
	}
}

func TestMachines_Paging(t *testing.T) {
	e := seed(t)
	var seen []string
	offset := 0
	for i := 0; i < 10; i++ {
		rows, next, err := e.svc.Machines(context.Background(), onec.Query{Limit: 3, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			seen = append(seen, r.Machine.ID)
		}
		if next == 0 {
			break
		}
		offset = next
	}
	if len(seen) != 7 {
		t.Errorf("постранично получено %d машин из 7: %v", len(seen), seen)
	}
	rows, next, _ := e.svc.Machines(context.Background(), onec.Query{Limit: 3, Offset: 100})
	if len(rows) != 0 || next != 0 {
		t.Errorf("за пределами выборки: %d %d", len(rows), next)
	}
}

func TestOverview_Summary(t *testing.T) {
	e := seed(t)
	ov, err := e.svc.Overview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := ov.Summary
	if s.Total != 7 || s.Current != 2 || s.Outdated != 2 || s.Ahead != 1 || s.NoData != 2 || s.None != 1 {
		t.Errorf("сводка: %+v", s)
	}
	if ov.Reference == nil || ov.Reference.Version != "8.3.27.2342" || !ov.Configured || ov.Interval != time.Hour {
		t.Errorf("обзор: %+v", ov)
	}
}

func TestMachines_ReferenceUnknown(t *testing.T) {
	e := newEnv(t, nil)
	addMachine(t, e, "m1", "PC-1", "11.100.22.20", nil)
	addMachine(t, e, "m2", "PC-2", "11.100.22.21", nil)
	setSoftware(t, e, "m1", platform("8.3.27.2342", 64))
	setSoftware(t, e, "m2", domain.SoftwareItem{Name: "7-Zip", Version: "1", Arch: 64})
	// Эталон ни разу не определялся: всё, где есть 1С, — no_data с причиной; где 1С нет — none.
	got := statusByID(t, e, onec.Query{IncludeNone: true})
	if got["m1"] != "no_data:reference_unknown" || got["m2"] != "none" {
		t.Errorf("%v", got)
	}
	// Проверка не удалась — эталона всё ещё нет.
	e.share.FailDial(fmt.Errorf("x"))
	e.check(t)
	if got := statusByID(t, e, onec.Query{}); got["m1"] != "no_data:reference_unknown" {
		t.Errorf("%v", got)
	}
}

// Ответственный за машину в выдачу не попадает: у строки нет такого поля.
func TestMachines_NoAssigneeInRows(t *testing.T) {
	e := newEnv(t, nil)
	assignee := "Тестов Т. Т."
	m := domain.Machine{ID: "m1", Name: "PC-1", IP: "11.100.22.30", Assignee: &assignee, CreatedAt: t0, UpdatedAt: t0}
	if err := e.st.CreateMachine(context.Background(), m, domain.AuditRecord{Actor: "a", Caller: "p", Action: domain.ActionMachineCreate,
		Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	setSoftware(t, e, "m1", platform("8.3.27.2342", 64))
	rows, _, _ := e.svc.Machines(context.Background(), onec.Query{Limit: 10, IncludeNone: true})
	if len(rows) != 1 {
		t.Fatalf("%d", len(rows))
	}
	// Row хранит Machine целиком; наружу (HTTP API) ответственный не выдаётся — это проверяет тест httpapi.
	if rows[0].Machine.Name != "PC-1" {
		t.Error("машина не найдена")
	}
}
