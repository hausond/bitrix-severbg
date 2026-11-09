package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Выдуманные названия и издатели: вывод скрипта — чужие данные произвольной формы.
const softwareJSON = `noise before` + "\n" + `{"items":[` +
	`{"name":"Example Office","version":"16.0.1","publisher":"Example Corp","install_date":"2026-03-04","arch":64},` +
	`{"name":"Пример Офис","version":"1.2","publisher":"ООО Пример","arch":32},` +
	`{"name":"Пример Офис","version":"1.2","publisher":"ООО Пример","arch":32},` +
	`{"name":"","version":"1","arch":64},` +
	`{"name":"   ","version":"1","arch":64},` +
	`{"name":"Bad Arch","version":"1","arch":16},` +
	`{"name":"Bad Date","version":"2","install_date":"2026-13-45","arch":64},` +
	`{"name":"Ctrl\u0001Chars\u0007","version":" 3 ","publisher":"P","install_date":"20260304","arch":64},` +
	`{"name":"example office","version":"16.0.1","arch":64},` +
	`{"name":"Extra Fields","version":"1","arch":64,"uninstall_string":"C:\\secret\\x.exe","install_location":"C:\\Users\\someone"}` +
	`]}` + "\n"

func TestParseSoftwareInventory_Shape(t *testing.T) {
	inv, err := ParseSoftwareInventory([]byte(softwareJSON))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range inv.Items {
		names = append(names, fmt.Sprintf("%s|%s|%d", it.Name, it.Version, it.Arch))
	}
	// Пустые названия, неверная разрядность и дубль отброшены; порядок — без учёта регистра.
	want := []string{
		"Bad Date|2|64", "CtrlChars|3|64", "Example Office|16.0.1|64", "example office|16.0.1|64",
		"Extra Fields|1|64", "Пример Офис|1.2|32",
	}
	if strings.Join(names, ";") != strings.Join(want, ";") {
		t.Errorf("записи:\n got %q\nwant %q", names, want)
	}
	for _, it := range inv.Items {
		switch it.Name {
		case "Bad Date":
			if it.InstallDate != nil {
				t.Errorf("некорректная дата должна отбрасываться: %v", *it.InstallDate)
			}
		case "Example Office":
			if it.InstallDate == nil || *it.InstallDate != "2026-03-04" || it.Publisher != "Example Corp" {
				t.Errorf("Example Office: %+v", it)
			}
		case "CtrlChars":
			if it.InstallDate != nil {
				t.Errorf("дата без дефисов — не ISO, должна отбрасываться: %v", *it.InstallDate)
			}
		}
	}
	if inv.Truncated {
		t.Error("список не обрезан")
	}
}

func TestParseSoftwareInventory_Truncates(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := range 6000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"A%04d","version":"1","arch":64}`, i)
	}
	b.WriteString(`]}`)
	inv, err := ParseSoftwareInventory([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Items) != MaxSoftwareItems || !inv.Truncated {
		t.Errorf("записей %d (ожидалось %d), truncated=%v", len(inv.Items), MaxSoftwareItems, inv.Truncated)
	}
	// Обрезка детерминирована: остаются первые по порядку названия.
	if inv.Items[0].Name != "A0000" || inv.Items[MaxSoftwareItems-1].Name != "A4999" {
		t.Errorf("границы обрезки: %q … %q", inv.Items[0].Name, inv.Items[MaxSoftwareItems-1].Name)
	}
}

func TestParseSoftwareInventory_EmptyListIsValid(t *testing.T) {
	inv, err := ParseSoftwareInventory([]byte(`{"items":[]}`))
	if err != nil || len(inv.Items) != 0 || inv.Truncated {
		t.Errorf("пустой список: %+v, %v", inv, err)
	}
}

func TestParseSoftwareInventory_Rejects(t *testing.T) {
	long := `{"items":[{"name":"` + strings.Repeat("я", 500) + `","version":"1","arch":64}]}`
	tests := map[string]string{
		"пусто":                 "",
		"только_пробелы":        " \n\r\n ",
		"не_json":               "this is not json with secret-value",
		"битый_json":            `{"items":[{"name":"x"`,
		"нет_списка":            `{"other":1}`,
		"список_null":           `{"items":null}`,
		"список_не_массив":      `{"items":"x"}`,
		"имя_число":             `{"items":[{"name":5,"version":"1","arch":64}]}`,
		"массив_вместо_объекта": `[{"name":"x","version":"1","arch":64}]`,
	}
	for name, out := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseSoftwareInventory([]byte(out))
			if !errors.Is(err, ErrBadSoftware) {
				t.Fatalf("ожидалась ErrBadSoftware, получено %v", err)
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Error("в тексте ошибки кусок вывода машины")
			}
		})
	}
	inv, err := ParseSoftwareInventory([]byte(long))
	if err != nil || len([]rune(inv.Items[0].Name)) != MaxSoftwareText {
		t.Errorf("длинное название должно обрезаться до %d рун: %v", MaxSoftwareText, err)
	}
}

func TestSoftwareQuery(t *testing.T) {
	s := func(v string) *string { return &v }
	if q, err := SoftwareQuery(nil); err != nil || q != "" {
		t.Errorf("без фильтра: %q %v", q, err)
	}
	if q, err := SoftwareQuery(s("  ПРИМЕР Офис ")); err != nil || q != "пример офис" {
		t.Errorf("нормализация: %q %v", q, err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 201)} {
		if _, err := SoftwareQuery(&bad); err == nil {
			t.Errorf("запрос %q должен отклоняться", bad)
		}
	}
}

func TestMatchSoftware_CaseAndSpecials(t *testing.T) {
	tests := []struct {
		name, q string
		want    bool
	}{
		{"Microsoft Office", "microsoft", true},
		{"Microsoft Office", "OFFICE"[:0] + "office", true},
		{"Пример Офис", "офис", true},
		{"Пример Офис", "ПРИМЕР"[:0] + "пример", true},
		{"100% Free_Tool", "%", true},
		{"100% Free_Tool", "_", true},
		{"100% Free_Tool", "0% f", true},
		{"Plain Name", "%", false},
		{"Plain Name", "_", false},
		{"Plain Name", "p_ain", false},
		{"Plain Name", "plain%name", false},
		{"Anything", "", true},
	}
	for _, tc := range tests {
		if got := MatchSoftware(tc.name, tc.q); got != tc.want {
			t.Errorf("MatchSoftware(%q, %q) = %v, ожидалось %v", tc.name, tc.q, got, tc.want)
		}
	}
}

func TestGroupSoftware(t *testing.T) {
	rows := []SoftwareVersionRow{
		{"Zip", "1", 2}, {"zlib", "2", 1}, {"Example Office", "16.0", 3}, {"Example Office", "15.0", 1},
		{"Пример", "1", 1}, {"100% Tool", "1", 1},
	}
	totals := map[string]int{"Zip": 2, "zlib": 1, "Example Office": 4, "Пример": 1, "100% Tool": 1}

	all := GroupSoftware(rows, totals, "")
	var names []string
	for _, g := range all {
		names = append(names, g.Name)
	}
	if strings.Join(names, "|") != "100% Tool|Example Office|Zip|zlib|Пример" {
		t.Errorf("порядок: %q", names)
	}
	office := GroupSoftware(rows, totals, "office")
	if len(office) != 1 || office[0].Machines != 4 || len(office[0].Versions) != 2 ||
		office[0].Versions[0].Version != "15.0" || office[0].Versions[1].Machines != 3 {
		t.Errorf("группа Example Office: %+v", office)
	}
	if got := GroupSoftware(rows, totals, "%"); len(got) != 1 || got[0].Name != "100% Tool" {
		t.Errorf("«%%» ищется как символ: %+v", got)
	}
	if got := GroupSoftware(rows, totals, "пример"); len(got) != 1 {
		t.Errorf("поиск по кириллице без учёта регистра: %+v", got)
	}
	if got := GroupSoftware(nil, nil, ""); got == nil || len(got) != 0 {
		t.Errorf("пустая выборка должна быть пустым списком: %#v", got)
	}
}

func TestSoftwareName_And_OffsetCursor(t *testing.T) {
	if SoftwareName("Example Office") != nil {
		t.Error("обычное название отклонено")
	}
	for _, bad := range []string{"", "  ", strings.Repeat("a", 201)} {
		if SoftwareName(bad) == nil {
			t.Errorf("название %q должно отклоняться", bad)
		}
	}
	s := func(v string) *string { return &v }
	if n, err := OffsetCursor(nil); err != nil || n != 0 {
		t.Errorf("первая страница: %d %v", n, err)
	}
	if n, err := OffsetCursor(s("50")); err != nil || n != 50 {
		t.Errorf("курсор 50: %d %v", n, err)
	}
	for _, bad := range []string{"0", "-1", "abc", "1.5"} {
		if _, err := OffsetCursor(s(bad)); err == nil {
			t.Errorf("курсор %q должен отклоняться", bad)
		}
	}
}
