package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func baseJSON(entries ...string) []byte {
	return []byte(`{"bases":[` + strings.Join(entries, ",") + `],"user_profiles_with_list":2,"common_lists_found":1,` +
		`"unsupported_common_paths":1,"dropped_sensitive_keys":3}`)
}

func entry(source, name, srvr, ref string, extra string) string {
	return fmt.Sprintf(`{"source":%q,"name":%q,"srvr":%q,"ref":%q,"file":"","ws":"","folder":"","guid":"","order_in_list":0,"app":"","version":""%s}`,
		source, name, srvr, ref, extra)
}

func TestParseOneCBases_KindsAndCleaning(t *testing.T) {
	out := baseJSON(
		entry("common", "Бухгалтерия", "srv-1c:1541", "buh_main", `,"guid":"4B9E2C7A-1111-2222-3333-444455556666","order_in_list":5,"folder":"/Бух","app":"ThinClient","version":"8.3"`),
		`{"source":"user","name":"Файловая","srvr":"","ref":"","file":"D:\\Bases\\Demo\\","ws":"","folder":"","guid":"not-a-guid","order_in_list":0,"app":"","version":""}`,
		`{"source":"user","name":"Веб","srvr":"","ref":"","file":"","ws":"http://example.org/base","folder":"","guid":"","order_in_list":0,"app":"","version":""}`,
		`{"source":"user","name":"Пустая","srvr":"srv","ref":"","file":"","ws":"","folder":"","guid":"","order_in_list":0,"app":"","version":""}`,
		`{"source":"user","name":"","srvr":"","ref":"","file":"","ws":"","folder":"","guid":"","order_in_list":0,"app":"","version":""}`,
		`{"source":"other","name":"X","srvr":"a","ref":"b"}`,
	)
	col, err := ParseOneCBases(append([]byte("шум\n"), out...))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, b := range col.Bases {
		kinds[b.Name] = b.Kind
	}
	want := map[string]string{"Бухгалтерия": BaseKindServer, "Файловая": BaseKindFile, "Веб": BaseKindWeb, "Пустая": BaseKindOther}
	if len(kinds) != len(want) {
		t.Fatalf("базы: %v", kinds)
	}
	for n, k := range want {
		if kinds[n] != k {
			t.Errorf("%s: %q, ожидалось %q", n, kinds[n], k)
		}
	}
	for _, b := range col.Bases {
		switch b.Name {
		case "Бухгалтерия":
			if b.GUID != "4b9e2c7a-1111-2222-3333-444455556666" || b.OrderInList != 5 || b.App != "ThinClient" || b.Folder != "/Бух" {
				t.Errorf("поля: %+v", b)
			}
		case "Файловая":
			if b.GUID != "" {
				t.Errorf("не GUID должен отбрасываться: %q", b.GUID)
			}
		}
	}
	if col.UserProfilesWithList != 2 || col.CommonListsFound != 1 || col.UnsupportedCommonPaths != 1 || col.DroppedSensitiveKeys != 3 {
		t.Errorf("счётчики: %+v", col)
	}
}

func TestParseOneCBases_CollapsesDuplicates(t *testing.T) {
	col, err := ParseOneCBases(baseJSON(
		entry("user", "Бух", "SRV:1541", "Buh", `,"folder":"/A"`),
		entry("user", "Альфа", "srv:1541", "BUH", ""),
		entry("user", "Бух", "srv:1541", "buh", ""),
		entry("common", "Бух", "srv:1541", "buh", ""),
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(col.Bases) != 2 {
		t.Fatalf("ожидалось 2 записи (common и user), получено %+v", col.Bases)
	}
	var user, common OneCBase
	for _, b := range col.Bases {
		if b.Source == BaseSourceUser {
			user = b
		} else {
			common = b
		}
	}
	if user.Profiles != 3 || common.Profiles != 1 {
		t.Errorf("число профилей: user=%d common=%d", user.Profiles, common.Profiles)
	}
	if user.Name != "Альфа" || user.Folder != "/A" {
		t.Errorf("название — наименьшее, папка — первая непустая: %+v", user)
	}
	if user.Key() != common.Key() {
		t.Errorf("ключи должны совпасть без учёта регистра: %q %q", user.Key(), common.Key())
	}
}

func TestParseOneCBases_Errors(t *testing.T) {
	for _, in := range []string{"", "not json", `{"bases":null}`, `{}`} {
		if _, err := ParseOneCBases([]byte(in)); !errors.Is(err, ErrBadOneCBases) {
			t.Errorf("%q: ожидалась ErrBadOneCBases, получено %v", in, err)
		}
	}
	if col, err := ParseOneCBases([]byte(`{"bases":[]}`)); err != nil || len(col.Bases) != 0 {
		t.Errorf("пустой список допустим: %+v %v", col, err)
	}
}

func TestParseOneCBases_Truncates(t *testing.T) {
	var es []string
	for i := range MaxOneCBases + 5 {
		es = append(es, entry("common", fmt.Sprintf("Б%d", i), "srv", fmt.Sprintf("base%04d", i), ""))
	}
	col, err := ParseOneCBases(baseJSON(es...))
	if err != nil || len(col.Bases) != MaxOneCBases || !col.Truncated {
		t.Fatalf("%d %v %v", len(col.Bases), col.Truncated, err)
	}
}

func TestParseOneCBases_DropsUnknownFields(t *testing.T) {
	// Лишние поля (логин, пароль, имя профиля) при разборе отбрасываются: в структуре для них нет места.
	col, err := ParseOneCBases([]byte(`{"bases":[{"source":"user","name":"A","srvr":"s","ref":"r","login":"x","profile":"Иванов","pwd":"y"}]}`))
	if err != nil || len(col.Bases) != 1 {
		t.Fatal(err)
	}
	dump := fmt.Sprintf("%+v", col)
	for _, s := range []string{"Иванов", "login", "pwd"} {
		if strings.Contains(dump, s) {
			t.Errorf("в результате есть %q", s)
		}
	}
}

func TestGroupFoundBases(t *testing.T) {
	mk := func(machine, name, srvr, ref, source string) FoundRow {
		b := OneCBase{Source: source, Name: name, Srvr: srvr, Ref: ref, Kind: BaseKindServer, Profiles: 1}
		return FoundRow{MachineID: machine, Base: b}
	}
	rows := []FoundRow{
		mk("m1", "Бух", "srv:1541", "buh", "common"),
		mk("m2", "Бух", "SRV:1541", "BUH", "user"),
		mk("m3", "Бухгалтерия", "srv:1541", "buh", "user"),
		mk("m3", "Бухгалтерия", "srv:1541", "buh", "common"),
		mk("m1", "ЗУП", "srv:1541", "zup", "user"),
		{MachineID: "m4", Base: OneCBase{Source: "user", Name: "Локальная", Kind: BaseKindFile, FilePath: `D:\Bases\X\`, Profiles: 1}},
		{MachineID: "m5", Base: OneCBase{Source: "user", Name: "Локальная", Kind: BaseKindFile, FilePath: `d:\bases\x`, Profiles: 1}},
	}
	got := GroupFoundBases(rows, "", "")
	if len(got) != 3 {
		t.Fatalf("группы: %+v", got)
	}
	// Сортировка: по числу машин (3, 2, 1), затем по ключу.
	if got[0].Key != "server|srv:1541|buh" || got[0].Machines != 3 || got[1].Kind != BaseKindFile || got[1].Machines != 2 || got[2].Machines != 1 {
		t.Errorf("порядок: %+v", got)
	}
	names := got[0].Names
	if len(names) != 2 || names[0].Name != "Бух" || names[0].Machines != 2 || names[1].Name != "Бухгалтерия" || names[1].Machines != 1 {
		t.Errorf("варианты названий: %+v", names)
	}
	if strings.Join(got[0].Sources, ",") != "common,user" || !got[0].ClientServer() || got[1].ClientServer() {
		t.Errorf("источники/тип: %+v", got[0])
	}
	if only := GroupFoundBases(rows, BaseKindFile, ""); len(only) != 1 {
		t.Errorf("фильтр по типу: %+v", only)
	}
	if q := GroupFoundBases(rows, "", "бухгалт"); len(q) != 1 || q[0].Ref != "buh" {
		t.Errorf("поиск по названию: %+v", q)
	}
	if q := GroupFoundBases(rows, "", "zup"); len(q) != 1 {
		t.Errorf("поиск по имени базы: %+v", q)
	}
}

func TestBaseValidation(t *testing.T) {
	good := []struct{ srvr, ref string }{
		{"srv-1c", "buh"}, {"srv-1c:1541", "Бухгалтерия_2024"}, {"a.b.c:1541,d.e", "zup 3.1-main"}, {"10.0.0.5", "base"},
	}
	for _, g := range good {
		if _, err := NewOneCBaseSpec("Имя", g.srvr, g.ref, "/Папка", 1, true); err != nil {
			t.Errorf("%q/%q должно быть допустимо: %v", g.srvr, g.ref, err)
		}
	}
	bad := []struct{ name, srvr, ref, folder string }{
		{"", "s", "r", ""},
		{"Имя", "", "r", ""},
		{"Имя", `srv"1`, "r", ""},
		{"Имя", "srv;x", "r", ""},
		{"Имя", "srv\n", "r", ""},
		{"Имя", "srv:port", "r", ""},
		{"Имя", "srv_1", "r", ""},
		{"Имя", "s", `r"x`, ""},
		{"Имя", "s", "r;x", ""},
		{"Имя", "s", "r\x00", ""},
		{"Имя", "s", "r/x", ""},
		{"Имя", "s", " r", ""},
		{"Имя", "s", "r", `/a"b`},
		{"Имя", "s", "r", "/a;b"},
		{"Имя\x07", "s", "r", ""},
		{"Имя[1]", "s", "r", ""},
		{strings.Repeat("я", 101), "s", "r", ""},
		{"Имя", "s", strings.Repeat("a", 101), ""},
	}
	for _, b := range bad {
		if _, err := NewOneCBaseSpec(b.name, b.srvr, b.ref, b.folder, 0, true); err == nil {
			t.Errorf("должно быть отклонено: %+v", b)
		}
	}
	if _, err := NewOneCBaseSpec("Имя", "s", "r", "", -1, true); err == nil {
		t.Error("порядок меньше нуля")
	}
	if err := CheckOneCBasePatch(OneCBasePatch{}); err == nil {
		t.Error("пустое изменение")
	}
	bad2 := `a"b`
	if err := CheckOneCBasePatch(OneCBasePatch{Ref: &bad2}); err == nil {
		t.Error("изменение с кавычкой")
	}
}

func TestStableBaseGUID(t *testing.T) {
	a, b := StableBaseGUID("SRV:1541", "Buh"), StableBaseGUID("srv:1541", "buh")
	if a != b || !guidRE.MatchString(a) || a == StableBaseGUID("srv:1541", "zup") {
		t.Errorf("guid: %q %q", a, b)
	}
}

func TestBaseKeyOK(t *testing.T) {
	for _, k := range []string{"server|srv|buh", "file|d:\\x|", "web|http://x|"} {
		if err := BaseKeyOK(k); err != nil {
			t.Errorf("%q: %v", k, err)
		}
	}
	for _, k := range []string{"", "nokind", "weird|a|b", "server|a\x00|b", strings.Repeat("a", 700)} {
		if err := BaseKeyOK(k); err == nil {
			t.Errorf("%q должен быть отклонён", k[:min(len(k), 10)])
		}
	}
}
