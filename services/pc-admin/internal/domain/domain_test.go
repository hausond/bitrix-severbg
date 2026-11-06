package domain

import (
	"errors"
	"strings"
	"testing"
)

func ptr(s string) *string { return &s }

func TestNormalizeIP(t *testing.T) {
	tests := []struct {
		name, in, want string
		wantErr        bool
	}{
		{name: "обычный_адрес", in: "11.100.0.171", want: "11.100.0.171"},
		{name: "пробелы_по_краям", in: " 192.168.1.5 ", want: "192.168.1.5"},
		{name: "ipv6", in: "fe80::1", wantErr: true},
		{name: "не_адрес", in: "host-01", wantErr: true},
		{name: "пусто", in: "", wantErr: true},
		{name: "нулевой", in: "0.0.0.0", wantErr: true},
		{name: "широковещательный", in: "255.255.255.255", wantErr: true},
		{name: "многоадресный", in: "224.0.0.1", wantErr: true},
		{name: "лишний_ноль", in: "011.100.0.1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeIP("ip", tt.in)
			var fe *FieldError
			if tt.wantErr != errors.As(err, &fe) {
				t.Fatalf("ошибка = %v, ждали ошибку: %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewSpec(t *testing.T) {
	t.Run("пустые_группа_и_ответственный_не_задаются", func(t *testing.T) {
		spec, err := NewSpec("  PC-01 ", "11.100.0.10", ptr("  "), ptr(""), true, "")
		if err != nil {
			t.Fatal(err)
		}
		if spec.Name != "PC-01" || spec.Group != nil || spec.Assignee != nil || !spec.ReadOnly {
			t.Errorf("spec = %+v", spec)
		}
	})
	t.Run("текст_обрезается", func(t *testing.T) {
		spec, err := NewSpec("PC-02", "11.100.0.11", ptr(" Бухгалтерия "), ptr(" Иванов И. И."), false, Secret("machine-pw-example"))
		if err != nil {
			t.Fatal(err)
		}
		if *spec.Group != "Бухгалтерия" || *spec.Assignee != "Иванов И. И." || spec.Password.Reveal() != "machine-pw-example" {
			t.Errorf("spec = %+v", spec)
		}
		if got := spec.Password.String(); got != "[скрыто]" {
			t.Errorf("пароль машины в печати не скрыт: %q", got)
		}
	})
	t.Run("пароль_без_обрезки", func(t *testing.T) {
		spec, err := NewSpec("PC-03", "11.100.0.12", nil, nil, false, Secret(" spaced-pw-example "))
		if err != nil {
			t.Fatal(err)
		}
		if spec.Password.Reveal() != " spaced-pw-example " {
			t.Errorf("пароль обрезан: %q", spec.Password.Reveal())
		}
	})
	for name, pw := range map[string]string{
		"пароль_длиннее":     strings.Repeat("p", MaxPasswordLen+1),
		"управляющий_знак_2": "example\npassword",
		"пароль_не_utf8":     "\xff\xfe",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewSpec("PC-04", "11.100.0.13", nil, nil, false, Secret(pw))
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != "password" {
				t.Fatalf("ждали FieldError по паролю, получили %v", err)
			}
		})
	}
	for name, args := range map[string][3]string{
		"пустое_имя":       {"", "11.100.0.1", ""},
		"имя_длиннее":      {strings.Repeat("я", MaxNameLen+1), "11.100.0.1", ""},
		"управляющий_знак": {"PC\n01", "11.100.0.1", ""},
		"плохой_ip":        {"PC-01", "300.1.1.1", ""},
		"группа_длиннее":   {"PC-01", "11.100.0.1", strings.Repeat("g", MaxGroupLen+1)},
	} {
		t.Run(name, func(t *testing.T) {
			var group *string
			if args[2] != "" {
				group = &args[2]
			}
			_, err := NewSpec(args[0], args[1], group, nil, false, "")
			var fe *FieldError
			if !errors.As(err, &fe) {
				t.Fatalf("ждали FieldError, получили %v", err)
			}
		})
	}
}

func TestNormalizePatch(t *testing.T) {
	if _, err := NormalizePatch(MachinePatch{}); err == nil {
		t.Error("пустой патч должен быть ошибкой")
	}
	reset := ""
	p, err := NormalizePatch(MachinePatch{Group: &reset, IP: ptr(" 11.100.0.9 ")})
	if err != nil {
		t.Fatal(err)
	}
	if p.Group == nil || *p.Group != "" || p.Assignee != nil || *p.IP != "11.100.0.9" {
		t.Errorf("patch = %+v", p)
	}
	if _, err := NormalizePatch(MachinePatch{}); err == nil {
		t.Error("патч без полей должен быть ошибкой")
	}
	pw := Secret("own-example-pass")
	p2, err := NormalizePatch(MachinePatch{Password: &pw})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Password == nil || p2.Password.Reveal() != "own-example-pass" {
		t.Errorf("патч пароля: %+v", p2.Password)
	}
}

func TestParseMachinesCSV(t *testing.T) {
	t.Run("точка_с_запятой_и_bom", func(t *testing.T) {
		data := "\xef\xbb\xbfName;IP;Group;Assignee;Read_Only;Лишняя\r\n" +
			"PC-01;11.100.0.1;Бухгалтерия;Иванов И. И.;да;x\r\n" +
			"PC-02;11.100.0.2;;;;\r\n"
		rows, issues, err := ParseMachinesCSV([]byte(data))
		if err != nil || len(issues) != 0 || len(rows) != 2 {
			t.Fatalf("rows=%d issues=%v err=%v", len(rows), issues, err)
		}
		if !rows[0].Spec.ReadOnly || *rows[0].Spec.Group != "Бухгалтерия" || rows[0].Line != 2 {
			t.Errorf("row0 = %+v", rows[0])
		}
		if rows[1].Spec.ReadOnly || rows[1].Spec.Group != nil || rows[1].Line != 3 {
			t.Errorf("row1 = %+v", rows[1])
		}
	})
	t.Run("ошибки_строк_не_мешают_остальным", func(t *testing.T) {
		data := "name,ip,read_only\nPC-01,11.100.0.1,0\nPC-02,не-адрес,0\nPC-03,11.100.0.1,0\nPC-04,11.100.0.4,возможно\nPC-05,11.100.0.5,1\n"
		rows, issues, err := ParseMachinesCSV([]byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || len(issues) != 3 {
			t.Fatalf("rows=%d issues=%v", len(rows), issues)
		}
		wantLines := []int{3, 4, 5}
		for i, is := range issues {
			if is.Line != wantLines[i] {
				t.Errorf("issue %d: line %d, want %d", i, is.Line, wantLines[i])
			}
			if strings.Contains(is.Reason, "11.100") || strings.Contains(is.Reason, "PC-") {
				t.Errorf("в причине значение из строки: %q", is.Reason)
			}
		}
	})
	for name, data := range map[string]string{
		"пусто":           "  \n",
		"нет_колонки_ip":  "name,group\nPC-01,a\n",
		"нет_колонки_имя": "ip\n11.100.0.1\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := ParseMachinesCSV([]byte(data)); err == nil {
				t.Error("ждали ошибку файла")
			}
		})
	}
	t.Run("слишком_много_строк", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("name,ip\n")
		for i := 0; i <= MaxImportRows; i++ {
			b.WriteString("PC,11.100.1.1\n")
		}
		if _, _, err := ParseMachinesCSV([]byte(b.String())); err == nil {
			t.Error("ждали ошибку о числе строк")
		}
	})
}

func TestGuard_AllowWrite(t *testing.T) {
	off, _ := NewGuard(WriteOff)
	all, _ := NewGuard(WriteAll)
	var zero Guard
	tests := []struct {
		name    string
		g       Guard
		m       Machine
		allowed bool
	}{
		{"off_запрещает", off, Machine{}, false},
		{"нулевое_значение_запрещает", zero, Machine{}, false},
		{"all_разрешает", all, Machine{}, true},
		{"all_но_read_only", all, Machine{ReadOnly: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.g.AllowWrite(tt.m)
			var ge *GuardError
			if tt.allowed != (err == nil) || (err != nil && !errors.As(err, &ge)) {
				t.Errorf("err = %v, allowed = %v", err, tt.allowed)
			}
		})
	}
	if _, err := NewGuard("test_logins"); err == nil {
		t.Error("неизвестный режим должен быть ошибкой")
	}
}

func TestParseWriteMode(t *testing.T) {
	for in, want := range map[string]WriteMode{"": WriteOff, " OFF ": WriteOff, "all": WriteAll} {
		got, err := ParseWriteMode(in)
		if err != nil || got != want {
			t.Errorf("ParseWriteMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseWriteMode("test_logins"); err == nil {
		t.Error("ждали ошибку")
	}
}

func TestValidIdempotencyKey(t *testing.T) {
	for key, want := range map[string]bool{
		"panel:machine:new:create:1":        true,
		"panel:x":                           true,
		"":                                  false,
		"нет-двоеточия":                     false,
		"Panel:machine:1":                   false,
		"panel:machine 1":                   false,
		"panel:" + strings.Repeat("a", 200): false,
	} {
		if got := ValidIdempotencyKey(key); got != want {
			t.Errorf("ValidIdempotencyKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestRequestFingerprint(t *testing.T) {
	a := RequestFingerprint(OpCreateMachine, "t", []byte("{}"))
	if a != RequestFingerprint(OpCreateMachine, "t", []byte("{}")) {
		t.Error("отпечаток нестабилен")
	}
	for _, other := range []string{
		RequestFingerprint(OpUpdateMachine, "t", []byte("{}")),
		RequestFingerprint(OpCreateMachine, "u", []byte("{}")),
		RequestFingerprint(OpCreateMachine, "t", []byte("[]")),
	} {
		if other == a {
			t.Error("разные запросы дали один отпечаток")
		}
	}
}

func TestCursors(t *testing.T) {
	if n, err := PageLimit(nil); err != nil || n != DefaultLimit {
		t.Errorf("PageLimit(nil) = %d, %v", n, err)
	}
	for _, bad := range []int{0, -1, MaxLimit + 1} {
		if _, err := PageLimit(&bad); err == nil {
			t.Errorf("PageLimit(%d): ждали ошибку", bad)
		}
	}
	if id, err := MachineCursor(ptr("0192c3a4-5b6c-7d8e-9f00-112233445566")); err != nil || id == "" {
		t.Errorf("MachineCursor: %q, %v", id, err)
	}
	if _, err := MachineCursor(ptr("не-uuid")); err == nil {
		t.Error("ждали ошибку курсора машин")
	}
	if n, err := AuditCursor(ptr("42")); err != nil || n != 42 {
		t.Errorf("AuditCursor = %d, %v", n, err)
	}
	for _, bad := range []string{"0", "-3", "abc"} {
		if _, err := AuditCursor(&bad); err == nil {
			t.Errorf("AuditCursor(%q): ждали ошибку", bad)
		}
	}
}

func TestCheckActor(t *testing.T) {
	for in, ok := range map[string]bool{"admin.petrov": true, "a@b-c_d": true, "": false, "имя": false, "a b": false} {
		if err := CheckActor(in); (err == nil) != ok {
			t.Errorf("CheckActor(%q) = %v", in, err)
		}
	}
}
