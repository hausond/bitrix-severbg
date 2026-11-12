package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNormalizeRouterHost(t *testing.T) {
	good := map[string]string{
		"203.0.113.10":     "203.0.113.10",
		" 198.51.100.7 ":   "198.51.100.7",
		"10.20.30.40":      "10.20.30.40", // приватные адреса допускаются
		"192.168.88.1":     "192.168.88.1",
		"172.16.0.1":       "172.16.0.1",
		"100.64.0.5":       "100.64.0.5",
		"223.255.255.254":  "223.255.255.254",
		"1.2.3.4":          "1.2.3.4",
		"192.0.2.255":      "192.0.2.255",
		"198.18.0.1":       "198.18.0.1",
		"192.88.99.1":      "192.88.99.1",
		"11.100.0.171":     "11.100.0.171",
		"126.255.255.255":  "126.255.255.255",
		"128.0.0.1":        "128.0.0.1",
		"169.253.255.255":  "169.253.255.255",
		"169.255.0.1":      "169.255.0.1",
		"240.0.0.1":        "240.0.0.1",
		"203.0.113.0":      "203.0.113.0",
		"203.0.113.255":    "203.0.113.255",
		"001.2.3.4":        "", // ведущие нули — неоднозначная запись, отклоняется
		"0x7f.0.0.1":       "",
		"127.0.0.1":        "127.0.0.1", // loopback допускается: на нём идёт проверка на поддельном SSH-сервере
		"127.1.2.3":        "127.1.2.3",
		"0.0.0.0":          "",
		"0.1.2.3":          "",
		"169.254.169.254":  "",
		"169.254.0.1":      "",
		"224.0.0.1":        "",
		"239.255.255.250":  "",
		"255.255.255.255":  "",
		"::1":              "",
		"2001:db8::1":      "",
		"::ffff:127.0.0.1": "",
		"router.example":   "",
		"203.0.113.10.5":   "",
		"256.1.1.1":        "",
		"1.2.3":            "",
		"":                 "",
		"203.0.113.10:22":  "",
		"203.0.113.10/24":  "",
		"203.0.113.10 x":   "",
		"2130706433":       "",
		"[203.0.113.10]":   "",
	}
	for in, want := range good {
		got, err := NormalizeRouterHost("host", in)
		if want == "" {
			var fe *FieldError
			if !errors.As(err, &fe) {
				t.Errorf("%q: адрес принят (%q)", in, got)
			} else if in != "" && strings.Contains(fe.Error(), in) {
				t.Errorf("%q: значение попало в текст ошибки: %s", in, fe.Error())
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: %q, %v; ожидалось %q", in, got, err, want)
		}
	}
}

func TestParseHostPort(t *testing.T) {
	for in, want := range map[string][2]any{
		"203.0.113.10":       {"203.0.113.10", 22},
		"203.0.113.10:2222":  {"203.0.113.10", 2222},
		" 203.0.113.10:22 ":  {"203.0.113.10", 22},
		"203.0.113.10:65535": {"203.0.113.10", 65535},
		"203.0.113.10:1":     {"203.0.113.10", 1},
	} {
		h, p, err := ParseHostPort("ip", in)
		if err != nil || h != want[0] || p != want[1] {
			t.Errorf("%q: %q %d %v", in, h, p, err)
		}
	}
	for _, in := range []string{"203.0.113.10:0", "203.0.113.10:65536", "203.0.113.10:", "203.0.113.10:-1", "203.0.113.10:22x",
		"203.0.113.10:99999999", "169.254.169.254:22", "host.example:22", "203.0.113.10:22:22", ":22"} {
		if h, p, err := ParseHostPort("ip", in); err == nil {
			t.Errorf("%q принят: %q %d", in, h, p)
		}
	}
	// Ошибка порта называет поле port, остальное — переданное поле.
	var fe *FieldError
	_, _, err := ParseHostPort("ip", "203.0.113.10:0")
	if !errors.As(err, &fe) || fe.Field != "port" {
		t.Fatalf("ошибка порта: %v", err)
	}
	_, _, err = ParseHostPort("ip", "nonsense")
	if !errors.As(err, &fe) || fe.Field != "ip" {
		t.Fatalf("ошибка адреса: %v", err)
	}
}

func TestNewRouterSpec(t *testing.T) {
	s, err := NewRouterSpec("  Объект example  ", "203.0.113.10", 0, "", "admin", Secret("pw-example"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Объект example" || s.Host != "203.0.113.10" || s.Port != DefaultRouterPort || s.Username != "admin" || s.Password.Reveal() != "pw-example" {
		t.Fatalf("спецификация: %+v", s)
	}
	s, err = NewRouterSpec("Объект", "203.0.113.10", 8022, "user-example", "admin", "")
	if err != nil || s.Port != 8022 || s.Username != "user-example" || s.Password != "" {
		t.Fatalf("свои значения: %+v %v", s, err)
	}
	for name, args := range map[string][5]any{
		"пустое название":  {"", "203.0.113.10", 22, "u", ""},
		"только пробелы":   {"   ", "203.0.113.10", 22, "u", ""},
		"длинное название": {strings.Repeat("я", MaxRouterNameLen+1), "203.0.113.10", 22, "u", ""},
		"управляющие":      {"a\x00b", "203.0.113.10", 22, "u", ""},
		"имя хоста":        {"n", "router.example", 22, "u", ""},
		"порт 70000":       {"n", "203.0.113.10", 70000, "u", ""},
		"порт <0":          {"n", "203.0.113.10", -5, "u", ""},
		"логин с пробелом": {"n", "203.0.113.10", 22, "a b", ""},
		"логин-инъекция":   {"n", "203.0.113.10", 22, "a;rm", ""},
	} {
		if _, err := NewRouterSpec(args[0].(string), args[1].(string), args[2].(int), args[3].(string), "admin", Secret(args[4].(string))); err == nil {
			t.Errorf("%s: принято", name)
		}
	}
	// Слишком длинный пароль — ошибка поля, но сам пароль в тексте ошибки не показывается.
	long := Secret(strings.Repeat("я", 1000))
	if _, err := NewRouterSpec("n", "203.0.113.10", 22, "u", "admin", long); err == nil || strings.Contains(err.Error(), long.Reveal()) {
		t.Fatalf("длинный пароль: %v", err)
	}
}

func TestUsablePassword(t *testing.T) {
	for pw, want := range map[string]bool{"": false, "a": false, "ab": false, "abc": false, "abcd": true, "пять5": true,
		"абв": false, "абвг": true} {
		if got := UsablePassword(Secret(pw)); got != want {
			t.Errorf("%q: %v", pw, got)
		}
	}
}

func TestNormalizeRouterPatch(t *testing.T) {
	if _, err := NormalizeRouterPatch(RouterPatch{}); err == nil {
		t.Fatal("пустой PATCH принят")
	}
	name, host, port, legacy := "  Новое  ", "198.51.100.9", 2222, true
	p, err := NormalizeRouterPatch(RouterPatch{Name: &name, Host: &host, Port: &port, LegacySSH: &legacy})
	if err != nil || *p.Name != "Новое" || *p.Host != "198.51.100.9" || *p.Port != 2222 || !*p.LegacySSH {
		t.Fatalf("PATCH: %+v %v", p, err)
	}
	bad := "169.254.169.254"
	if _, err := NormalizeRouterPatch(RouterPatch{Host: &bad}); err == nil {
		t.Fatal("адрес метаданных принят")
	}
	zero := 0
	if _, err := NormalizeRouterPatch(RouterPatch{Port: &zero}); err == nil {
		t.Fatal("порт 0 принят")
	}
	empty := ""
	if _, err := NormalizeRouterPatch(RouterPatch{Name: &empty}); err == nil {
		t.Fatal("пустое название принято")
	}
}

func TestCheckFingerprint(t *testing.T) {
	good := "SHA256:" + strings.Repeat("A", 43)
	if err := CheckFingerprint("fingerprint", good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "SHA256:", "SHA256:" + strings.Repeat("A", 42), "SHA256:" + strings.Repeat("A", 44),
		"MD5:" + strings.Repeat("A", 43), "SHA256:" + strings.Repeat("!", 43), good + "\n", " " + good} {
		if err := CheckFingerprint("fingerprint", bad); err == nil {
			t.Errorf("%q принят", bad)
		}
	}
}

// --- CSV ---

func TestParseRoutersCSVBasic(t *testing.T) {
	csvText := "\ufeffАдрес;ip;Пароль;Статус\n" +
		"Объект example 1;203.0.113.10;pw-example-1;работает\n" +
		"Объект example 2;203.0.113.11:2222;;\n" +
		"Объект example 3;203.0.113.12;a;ждёт\n"
	rows, issues, total, err := ParseRoutersCSV([]byte(csvText))
	if err != nil || len(issues) != 0 || total != 3 || len(rows) != 3 {
		t.Fatalf("%d строк, %d ошибок, всего %d, %v", len(rows), len(issues), total, err)
	}
	if rows[0].Line != 2 || rows[0].Name != "Объект example 1" || rows[0].Host != "203.0.113.10" || rows[0].Port != ImportRouterPort || rows[0].Password.Reveal() != "pw-example-1" || rows[0].Username != "" {
		t.Fatalf("строка 1: %+v", rows[0])
	}
	if rows[1].Port != ImportRouterPort || rows[1].Password != "" || rows[1].Line != 3 {
		t.Fatalf("строка 2: %+v", rows[1])
	}
	// Заглушка (короче 4 символов) — не ошибка строки: пароль придёт, но не будет годным.
	if UsablePassword(rows[2].Password) {
		t.Fatal("заглушка признана годным паролем")
	}
}

func TestParseRoutersCSVDelimitersAndHeaders(t *testing.T) {
	for name, text := range map[string]string{
		"запятая":         "name,host,password,username\nОбъект,203.0.113.10,pw-example,user-example\n",
		"точка с запятой": "Name;Host;Password;Username\nОбъект;203.0.113.10;pw-example;user-example\n",
		"без BOM, CRLF":   "address;ip;пароль;логин\r\nОбъект;203.0.113.10;pw-example;user-example\r\n",
		"пробелы":         " Адрес ; IP ; Пароль ; Логин \nОбъект;203.0.113.10;pw-example;user-example\n",
		"кавычки":         "\"Адрес\";\"ip\";\"Пароль\";\"Логин\"\n\"Объект; с точкой\";\"203.0.113.10\";\"pw-example\";\"user-example\"\n",
	} {
		rows, issues, total, err := ParseRoutersCSV([]byte(text))
		if err != nil || len(issues) != 0 || total != 1 || len(rows) != 1 {
			t.Errorf("%s: %d строк, %d ошибок, %v", name, len(rows), len(issues), err)
			continue
		}
		if rows[0].Host != "203.0.113.10" || rows[0].Password.Reveal() != "pw-example" || rows[0].Username != "user-example" {
			t.Errorf("%s: %+v", name, rows[0])
		}
	}
	// Нет колонок пароля и логина — тоже годится.
	rows, _, _, err := ParseRoutersCSV([]byte("Адрес;ip\nОбъект;203.0.113.10\n"))
	if err != nil || len(rows) != 1 || rows[0].Password != "" {
		t.Fatalf("без пароля: %+v %v", rows, err)
	}
}

func TestParseRoutersCSVRowErrors(t *testing.T) {
	text := "Адрес;ip;Пароль;Логин\n" +
		";203.0.113.10;pw-example;\n" + // 2: нет названия
		"Объект;;pw-example;\n" + // 3: нет адреса
		"Объект;router.example;pw-example;\n" + // 4: не IPv4
		"Объект;169.254.169.254;pw-example;\n" + // 5: link-local
		"Объект;203.0.113.10:0;pw-example;\n" + // 6: порт
		"Объект;203.0.113.10:abc;pw-example;\n" + // 7: порт
		"Объект;203.0.113.20;pw-example;a b\n" + // 8: логин
		"Объект;203.0.113.21;" + strings.Repeat("x", 1000) + ";\n" + // 9: пароль слишком длинный
		"Хороший;203.0.113.30;pw-example;\n" + // 10: годится
		"Дубль;203.0.113.30;pw-example;\n" + // 11: дубль в файле
		"Хороший порт;203.0.113.30:2200;pw-example;\n" + // 12: другой порт — не дубль
		"\n" + // пустая строка не считается
		"Объект;1.2.3.4;pw-example;\n" // 14: годится
	rows, issues, total, err := ParseRoutersCSV([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{2: ImportNameRequired, 3: ImportHostRequired, 4: ImportHostInvalid, 5: ImportHostInvalid,
		6: ImportPortInvalid, 7: ImportPortInvalid, 8: ImportUserInvalid, 9: ImportPassBad, 11: ImportDuplicateInCSV, 12: ImportDuplicateInCSV}
	if len(issues) != len(want) {
		t.Fatalf("ошибок %d, ожидалось %d: %+v", len(issues), len(want), issues)
	}
	for _, i := range issues {
		if want[i.Line] != i.Code {
			t.Errorf("строка %d: код %q, ожидался %q", i.Line, i.Code, want[i.Line])
		}
		// Значения строки и пароли в причину не попадают.
		for _, leak := range []string{"203.0.113", "pw-example", "router.example", "169.254", strings.Repeat("x", 20)} {
			if strings.Contains(i.Reason, leak) {
				t.Errorf("строка %d: в причине есть %q: %s", i.Line, leak, i.Reason)
			}
		}
	}
	if len(rows) != 2 || total != 12 {
		t.Fatalf("годных %d, всего %d", len(rows), total)
	}
	if rows[0].Line != 10 || rows[1].Line != 14 {
		t.Fatalf("номера строк: %d %d", rows[0].Line, rows[1].Line)
	}
}

func TestParseRoutersCSVFileErrors(t *testing.T) {
	big := "Адрес;ip\n" + strings.Repeat("Объект;203.0.113.10\n", MaxRouterImportBytes/10)
	manyRows := &strings.Builder{}
	manyRows.WriteString("Адрес;ip\n")
	for i := 0; i <= MaxRouterImportRows; i++ {
		fmt.Fprintf(manyRows, "O%d;10.%d.%d.1\n", i, i/250, i%250)
	}
	for name, text := range map[string]string{
		"пустой":              "",
		"только пробелы":      "  \n \n",
		"нет колонки ip":      "Адрес;Пароль\nОбъект;x\n",
		"нет колонки name":    "ip;Пароль\n203.0.113.10;x\n",
		"слишком большой":     big,
		"слишком много строк": manyRows.String(),
	} {
		if _, _, _, err := ParseRoutersCSV([]byte(text)); err == nil {
			t.Errorf("%s: файл принят", name)
		}
	}
	// Ровно предел строк — годится.
	ok := &strings.Builder{}
	ok.WriteString("Адрес;ip\n")
	for i := 0; i < MaxRouterImportRows; i++ {
		fmt.Fprintf(ok, "O%d;10.%d.%d.1\n", i, i/250, i%250)
	}
	if _, _, total, err := ParseRoutersCSV([]byte(ok.String())); err != nil || total != MaxRouterImportRows {
		t.Fatalf("предел строк: %d %v", total, err)
	}
}

func TestParseRoutersCSVBrokenQuotes(t *testing.T) {
	// Незакрытая кавычка не должна ронять разбор и не должна раскрывать содержимое.
	rows, issues, _, err := ParseRoutersCSV([]byte("Адрес;ip;Пароль\nОбъект;203.0.113.10;\"pw-example\nвторая;203.0.113.11;x\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range issues {
		if strings.Contains(i.Reason, "pw-example") {
			t.Fatalf("пароль в причине: %s", i.Reason)
		}
	}
	_ = rows
}
