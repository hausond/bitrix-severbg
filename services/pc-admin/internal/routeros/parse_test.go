package routeros

import "testing"

// Выводы ниже — синтетические: собраны по описанию формата print в документации RouterOS 6 и 7, не с живых
// роутеров. Формат нужно сверить на настоящем устройстве (см. README сервиса).

const identityV7 = "  name: router-example-1\r\n"

const resourceV7 = `                   uptime: 3d4h5m6s
                  version: 7.14.3 (stable)
               build-time: 2024-04-11 08:15:02
         factory-software: 7.1
              free-memory: 245.5MiB
             total-memory: 256.0MiB
                      cpu: MIPS 24Kc V7.4
                cpu-count: 1
            architecture-name: mipsbe
              board-name: hEX
                platform: MikroTik
`

const resourceV6 = `                   uptime: 1w2d3h4m5s
                  version: 6.49.10 (long-term)
              board-name: RB951Ui-2HnD
                platform: MikroTik
`

const routerboardV7 = `       routerboard: yes
             model: RB750Gr3
     serial-number: SYNTHETIC0001
     firmware-type: mt7621L
  factory-firmware: 6.45.9
  current-firmware: 7.14.3
`

const resourceCHR = `                   uptime: 12h30m
                  version: 7.15 (stable)
              board-name: CHR
                platform: MikroTik
`

const routerboardCHR = `routerboard: no
`

func TestParseIdentity(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
		ok             bool
	}{
		{"v7 с CRLF", CleanOutput([]byte(identityV7)), "router-example-1", true},
		{"terse", "name=router-example-2", "router-example-2", true},
		{"terse с номером", "0 name=router-example-3", "router-example-3", true},
		{"в кавычках", `name="router example 4"`, "router example 4", true},
		{"пусто", "", "", false},
		{"нет ключа", "что-то: другое", "", false},
		{"пустое имя", "name: ", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseIdentity(tt.in)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("ParseIdentity = %q, %v; ожидалось %q, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParseResource(t *testing.T) {
	v7, ok := ParseResource(resourceV7)
	if !ok || v7.Version != "7.14.3 (stable)" || v7.BoardName != "hEX" || !v7.HasUptime || v7.Uptime != 3*86400+4*3600+5*60+6 {
		t.Fatalf("v7: %+v ok=%v", v7, ok)
	}
	v6, ok := ParseResource(resourceV6)
	if !ok || v6.Version != "6.49.10 (long-term)" || v6.BoardName != "RB951Ui-2HnD" || v6.Uptime != 604800+2*86400+3*3600+4*60+5 {
		t.Fatalf("v6: %+v ok=%v", v6, ok)
	}
	terse, ok := ParseResource("uptime=2d03:04:05 version=7.12 (stable) board-name=hAP ax3 platform=MikroTik")
	if !ok || terse.Version != "7.12 (stable)" || terse.BoardName != "hAP ax3" {
		t.Fatalf("terse: %+v ok=%v", terse, ok)
	}
	if _, ok := ParseResource("platform: MikroTik\nboard-name: hEX"); ok {
		t.Fatal("без версии вывод не похож на ответ RouterOS")
	}
	if _, ok := ParseResource("<html>captive portal</html>"); ok {
		t.Fatal("мусор принят за ответ RouterOS")
	}
}

func TestParseRouterboard(t *testing.T) {
	if m, ok := ParseRouterboard(routerboardV7); !ok || m != "RB750Gr3" {
		t.Fatalf("v7: %q %v", m, ok)
	}
	if m, ok := ParseRouterboard(routerboardCHR); ok || m != "" {
		t.Fatalf("CHR: %q %v", m, ok)
	}
	if _, ok := ParseRouterboard(""); ok {
		t.Fatal("пустой вывод")
	}
}

func TestParseUptime(t *testing.T) {
	for in, want := range map[string]int64{
		"1w2d3h4m5s":  604800 + 2*86400 + 3*3600 + 4*60 + 5,
		"3d4h":        3*86400 + 4*3600,
		"45s":         45,
		"12h30m":      12*3600 + 30*60,
		"2d 03:04:05": 2*86400 + 3*3600 + 4*60 + 5,
		"03:04:05":    3*3600 + 4*60 + 5,
		"0s":          0,
	} {
		got, ok := ParseUptime(in)
		if !ok || got != want {
			t.Errorf("ParseUptime(%q) = %d, %v; ожидалось %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "давно", "1x", "-5s"} {
		if _, ok := ParseUptime(bad); ok {
			t.Errorf("ParseUptime(%q) принят", bad)
		}
	}
}

func TestCleanOutputEscapes(t *testing.T) {
	in := "\x1b[0m\x1b[1;37m  name: router-example\x1b[0m\r\n\x1b]0;title\x07\x1b[K\x00tail\xff"
	got := CleanOutput([]byte(in))
	if got != "  name: router-example\ntail" {
		t.Fatalf("CleanOutput = %q", got)
	}
	if name, ok := ParseIdentity(got); !ok || name != "router-example" {
		t.Fatalf("после очистки: %q %v", name, ok)
	}
}

func TestParseLimitsLongValues(t *testing.T) {
	long := make([]rune, 500)
	for i := range long {
		long[i] = 'я'
	}
	name, ok := ParseIdentity("name: " + string(long))
	if !ok || len([]rune(name)) != maxValueRunes {
		t.Fatalf("длина имени %d", len([]rune(name)))
	}
}

func TestCommandsAreReadOnly(t *testing.T) {
	if len(Commands) != 3 {
		t.Fatalf("команд %d", len(Commands))
	}
	for _, c := range Commands {
		if len(c) < 7 || c[len(c)-6:] != " print" {
			t.Errorf("команда %q не заканчивается на print", c)
		}
	}
}
