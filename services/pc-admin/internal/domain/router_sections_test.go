package domain

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func TestNormalizeConfig(t *testing.T) {
	a := "# 2026-11-12 10:00:00 by RouterOS 7.14.3\r\n# software id = ABCD-1234\r\n#\r\n\r\n/ip address\r\nadd address=192.0.2.1/24  \r\n\r\n"
	b := "# 2026-11-12 11:30:00 by RouterOS 7.14.3\n# model = hEX\n/ip address\nadd address=192.0.2.1/24\n"
	if NormalizeConfig(a) != NormalizeConfig(b) {
		t.Fatalf("конфиги отличаются только заголовком и пробелами:\n%q\n%q", NormalizeConfig(a), NormalizeConfig(b))
	}
	// Комментарий внутри конфигурации — часть конфигурации, а не заголовок.
	if n := NormalizeConfig("/ip address\n# note\nadd address=1.1.1.1/32"); !strings.Contains(n, "# note") {
		t.Fatalf("внутренний комментарий потерян: %q", n)
	}
	if NormalizeConfig("") != "" || NormalizeConfig("# only header\n#\n") != "" {
		t.Fatal("пустой и состоящий из заголовка конфиг нормализуются в пустую строку")
	}
}

// applyDiff восстанавливает «новый» и «старый» тексты из диффа: они обязаны совпасть с исходными.
func applyDiff(d []DiffLine) (oldText, newText string) {
	var o, n []string
	for _, l := range d {
		switch l.Op {
		case DiffEqual:
			o, n = append(o, l.Text), append(n, l.Text)
		case DiffAdd:
			n = append(n, l.Text)
		case DiffDel:
			o = append(o, l.Text)
		}
	}
	return strings.Join(o, "\n"), strings.Join(n, "\n")
}

func TestDiffLinesBasic(t *testing.T) {
	cases := []struct {
		name, a, b     string
		added, removed int
	}{
		{"одинаковые", "a\nb\nc", "a\nb\nc", 0, 0},
		{"добавлена", "a\nc", "a\nb\nc", 1, 0},
		{"удалена", "a\nb\nc", "a\nc", 0, 1},
		{"заменена", "a\nb\nc", "a\nX\nc", 1, 1},
		{"пустой старый", "", "a\nb", 2, 0},
		{"пустой новый", "a\nb", "", 0, 2},
		{"оба пустые", "", "", 0, 0},
		{"полностью разные", "a\nb", "x\ny\nz", 3, 2},
	}
	for _, c := range cases {
		d, err := DiffLines(c.a, c.b)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		add, del := DiffStat(d)
		if add != c.added || del != c.removed {
			t.Errorf("%s: +%d -%d, ожидалось +%d -%d", c.name, add, del, c.added, c.removed)
		}
		if o, n := applyDiff(d); o != c.a || n != c.b {
			t.Errorf("%s: дифф не восстанавливает тексты: %q %q", c.name, o, n)
		}
	}
}

func TestDiffLinesRandomRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for iter := 0; iter < 300; iter++ {
		var a, b []string
		for i := 0; i < rng.Intn(40); i++ {
			a = append(a, fmt.Sprintf("line-%d", rng.Intn(15)))
		}
		for i := 0; i < rng.Intn(40); i++ {
			b = append(b, fmt.Sprintf("line-%d", rng.Intn(15)))
		}
		at, bt := strings.Join(a, "\n"), strings.Join(b, "\n")
		d, err := DiffLines(at, bt)
		if err != nil {
			t.Fatal(err)
		}
		if o, n := applyDiff(d); o != at || n != bt {
			t.Fatalf("итерация %d: дифф не восстанавливает тексты", iter)
		}
	}
}

func TestDiffLinesLargeFileFewChanges(t *testing.T) {
	var a []string
	for i := 0; i < 20000; i++ {
		a = append(a, fmt.Sprintf("/ip firewall address-list add address=10.%d.%d.0/24 list=l", i/250, i%250))
	}
	b := append([]string(nil), a...)
	b[5000] = "changed"
	b = append(b[:12000], append([]string{"inserted"}, b[12000:]...)...)
	d, err := DiffLines(strings.Join(a, "\n"), strings.Join(b, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if add, del := DiffStat(d); add != 2 || del != 1 {
		t.Fatalf("+%d -%d", add, del)
	}
}

func TestDiffTooLarge(t *testing.T) {
	var a, b []string
	for i := 0; i < 3000; i++ {
		a = append(a, fmt.Sprintf("a-%d", i))
		b = append(b, fmt.Sprintf("b-%d", i))
	}
	if _, err := DiffLines(strings.Join(a, "\n"), strings.Join(b, "\n")); err != ErrDiffTooLarge {
		t.Fatalf("ожидалось ErrDiffTooLarge: %v", err)
	}
}

func TestFormatDiff(t *testing.T) {
	var a, b []string
	for i := 0; i < 20; i++ {
		a = append(a, fmt.Sprintf("l%d", i))
	}
	b = append(b, a...)
	b[10] = "NEW"
	d, _ := DiffLines(strings.Join(a, "\n"), strings.Join(b, "\n"))
	got := FormatDiff(d, 1)
	want := "@@\n  l9\n- l10\n+ NEW\n  l11\n"
	if got != want {
		t.Fatalf("%q", got)
	}
	if FormatDiff(nil, 3) != "" {
		t.Fatal("пустой дифф — пустая строка")
	}
}
