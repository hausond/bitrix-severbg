package domain

import (
	"reflect"
	"testing"
	"time"
)

func v(a, b, c, d int) OneCVersion { return OneCVersion{a, b, c, d} }

func TestOneCVersion_CompareIsNumeric(t *testing.T) {
	cases := []struct {
		a, b OneCVersion
		want int
	}{
		{v(8, 3, 9, 100), v(8, 3, 10, 1), -1}, // строкой «9» > «10», числом — наоборот
		{v(8, 3, 27, 2342), v(8, 3, 27, 2342), 0},
		{v(8, 3, 27, 2342), v(8, 3, 27, 999), 1},
		{v(8, 4, 1, 1), v(8, 3, 99, 9999), 1},
	}
	for _, c := range cases {
		if got := c.a.Compare(c.b); got != c.want {
			t.Errorf("%v.Compare(%v) = %d, ожидалось %d", c.a, c.b, got, c.want)
		}
	}
	if s := v(8, 3, 27, 2342).String(); s != "8.3.27.2342" {
		t.Errorf("String: %q", s)
	}
}

func TestParseOneCVersion(t *testing.T) {
	ok := map[string]OneCVersion{"8.3.22.1923": v(8, 3, 22, 1923), " 8.3.9.5 ": v(8, 3, 9, 5), "8.2.19.130": v(8, 2, 19, 130)}
	for in, want := range ok {
		if got, good := ParseOneCVersion(in); !good || got != want {
			t.Errorf("%q: %v %v", in, got, good)
		}
	}
	for _, bad := range []string{"", "8.3", "8.3.22", "8.3.22.1923.1", "8.3.x.1", "8..3.4", "7.3.22.1923", "2023.2.5.1", "8.3.22.-1", "8.3.22.1234567"} {
		if _, good := ParseOneCVersion(bad); good {
			t.Errorf("%q не должна разбираться", bad)
		}
	}
}

func TestOneCVersionFromName(t *testing.T) {
	ok := map[string]OneCVersion{
		"8.3.24.1667":                   v(8, 3, 24, 1667),
		"8_3_24_1667":                   v(8, 3, 24, 1667),
		"windows64full_8_3_24_1667.rar": v(8, 3, 24, 1667),
		"setuptc64_8_3_27_2342.rar":     v(8, 3, 27, 2342), // «64» — разрядность, не версия
		"1c_8.3.9.2033_x64.zip":         v(8, 3, 9, 2033),
		"8.3.10.2561":                   v(8, 3, 10, 2561),
		"Платформа 8_3_25_1445 (новая)": v(8, 3, 25, 1445),
	}
	for in, want := range ok {
		if got, good := OneCVersionFromName(in); !good || got != want {
			t.Errorf("%q: %v %v", in, got, good)
		}
	}
	for _, bad := range []string{"", "readme.txt", "Архив", "2026.11.9.10", "18.3.24.1667", "8.3.24", "8_3_24", "setup64.exe", "8.3.24.16670000"} {
		if got, good := OneCVersionFromName(bad); good {
			t.Errorf("%q не должно давать версию, дало %v", bad, got)
		}
	}
	// Числовое сравнение найденных версий.
	a, _ := OneCVersionFromName("8_3_9_2033")
	b, _ := OneCVersionFromName("8_3_10_2561")
	if a.Compare(b) >= 0 {
		t.Error("8.3.9.x должна быть меньше 8.3.10.x")
	}
}

func TestIsOneCPlatformName(t *testing.T) {
	yes := []string{
		"1С:Предприятие 8.3 (8.3.22.1923)", // кириллическая С
		"1C:Предприятие 8.3 (8.3.22.1923)", // латинская C
		"1C:Enterprise 8.3 (x86-64)",
		"1c:enterprise 8.3",
		"1С:ПРЕДПРИЯТИЕ 8.3",
		"  1С : Предприятие 8.3 (8.3.25.1445)",
		"1С:Предприятие 8.3 (x86-64) (8.3.25.1445)",
	}
	for _, n := range yes {
		if !IsOneCPlatformName(n) {
			t.Errorf("%q должна считаться платформой", n)
		}
	}
	no := []string{
		"Microsoft Office", "1C:Enterprise Development Tools", "1С:Бухгалтерия 8", "Предприятие 1С", "Notepad++", "",
		"7-Zip 23.01", "Visual C++ 2015-2022 Redistributable (x64) - 14.38.33135",
	}
	for _, n := range no {
		if IsOneCPlatformName(n) {
			t.Errorf("%q не платформа 1С", n)
		}
	}
}

func TestOneCInstalls(t *testing.T) {
	items := []SoftwareItem{
		{Name: "1С:Предприятие 8.3 (8.3.22.1923)", Version: "8.3.22.1923", Arch: 64},
		{Name: "1С:Предприятие 8.3 (8.3.9.2033)", Version: "", Arch: 32},           // версия из скобок
		{Name: "1C:Enterprise 8.3 (x86-64)", Version: "8.3.25.1445", Arch: 64},     // версия из поля
		{Name: "1C:Enterprise 8.3 (x86-64)", Version: "8.3.25.1445", Arch: 64},     // дубль
		{Name: "1C:Enterprise 8.3 (8.3.26.1540)", Version: "8.3", Arch: 64},        // поле не из четырёх чисел — скобки
		{Name: "1C:Enterprise 8.3 (x86)", Version: "восемь", Arch: 32},             // версию не определить — пропуск
		{Name: "1C:Enterprise Development Tools", Version: "2023.2.5.1", Arch: 64}, // не платформа
		{Name: "Microsoft Office", Version: "16.0.1", Arch: 64},
	}
	got := OneCInstalls(items)
	want := []OneCInstall{
		{v(8, 3, 26, 1540), 64}, {v(8, 3, 25, 1445), 64}, {v(8, 3, 22, 1923), 64}, {v(8, 3, 9, 2033), 32},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("установлено: %v, ожидалось %v", got, want)
	}
	if got := OneCInstalls(nil); len(got) != 0 {
		t.Errorf("пустой список: %v", got)
	}
}

func TestClassifyOneC(t *testing.T) {
	ref := v(8, 3, 27, 2342)
	at := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	inst := func(vs ...OneCVersion) []OneCInstall {
		var out []OneCInstall
		for _, x := range vs {
			out = append(out, OneCInstall{x, 64})
		}
		return out
	}
	cases := []struct {
		name      string
		ref       *OneCVersion
		installed []OneCInstall
		collected *time.Time
		swErr     string
		want      OneCClass
	}{
		{"текущая", &ref, inst(ref), &at, "", OneCClass{Status: OneCCurrent}},
		{"текущая среди старых", &ref, inst(ref, v(8, 3, 9, 100)), &at, "", OneCClass{Status: OneCCurrent}},
		{"текущая при более новой рядом", &ref, inst(v(8, 3, 28, 1), ref), &at, "", OneCClass{Status: OneCCurrent}},
		{"устарела", &ref, inst(v(8, 3, 9, 2033), v(8, 3, 22, 1923)), &at, "", OneCClass{Status: OneCOutdated}},
		{"устарела: 8.3.9 меньше 8.3.10", &ref, inst(v(8, 3, 9, 9999)), &at, "", OneCClass{Status: OneCOutdated}},
		{"новее эталона", &ref, inst(v(8, 3, 28, 1), v(8, 3, 9, 1)), &at, "", OneCClass{Status: OneCAhead}},
		{"нет 1С", &ref, nil, &at, "", OneCClass{Status: OneCNone}},
		{"нет 1С, эталон неизвестен", nil, nil, &at, "", OneCClass{Status: OneCNone}},
		{"эталон неизвестен", nil, inst(ref), &at, "", OneCClass{OneCNoData, OneCReasonReferenceUnknown}},
		{"нет снимка", &ref, nil, nil, "", OneCClass{OneCNoData, OneCReasonNoSnapshot}},
		{"опрос не удался", &ref, inst(ref), &at, "ssh_unreachable", OneCClass{OneCNoData, "ssh_unreachable"}},
		{"опрос не удался, снимка не было", &ref, nil, nil, "ssh_auth_failed", OneCClass{OneCNoData, "ssh_auth_failed"}},
	}
	for _, c := range cases {
		if got := ClassifyOneC(c.ref, c.installed, c.collected, c.swErr); got != c.want {
			t.Errorf("%s: %+v, ожидалось %+v", c.name, got, c.want)
		}
	}
}

func TestOneCSummary_Add(t *testing.T) {
	var s OneCSummary
	for _, st := range []OneCStatus{OneCCurrent, OneCCurrent, OneCOutdated, OneCAhead, OneCNoData, OneCNone, OneCNone} {
		s.Add(st)
	}
	want := OneCSummary{Total: 5, Current: 2, Outdated: 1, Ahead: 1, NoData: 1, None: 2}
	if s != want {
		t.Errorf("%+v, ожидалось %+v", s, want)
	}
}

func TestValidOneCStatus(t *testing.T) {
	for _, s := range []string{"current", "outdated", "ahead", "no_data", "none"} {
		if !ValidOneCStatus(s) {
			t.Errorf("%q должен быть допустим", s)
		}
	}
	if ValidOneCStatus("") || ValidOneCStatus("old") {
		t.Error("лишние значения")
	}
}
