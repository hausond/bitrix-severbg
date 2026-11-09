package domain

import (
	"fmt"
	"strings"
	"testing"
)

func TestParsePortsListening_Shapes(t *testing.T) {
	out := "noise\n" + `{"items":[` +
		// svchost с несколькими службами, IPv6, loopback, адрес с зоной, дубль, имя с .exe, одна служба строкой.
		`{"proto":"tcp","address":"0.0.0.0","port":135,"pid":900,"process":"svchost","services":["RpcSs","RpcEptMapper"]},` +
		`{"proto":"TCP","address":"::","port":135,"process":"svchost","services":["RpcSs","RpcEptMapper"]},` +
		`{"proto":"tcp","address":"0.0.0.0","port":135,"process":"svchost","services":[]},` +
		`{"proto":"tcp","address":"127.0.0.1","port":5432,"process":"postgres.exe","services":"postgresql-x64-15"},` +
		`{"proto":"udp","address":"fe80::1%12","port":5353,"process":"Пример","services":[]},` +
		`{"proto":"tcp","address":"11.100.0.10","port":3389,"process":"svchost","services":["TermService"]},` +
		`{"proto":"tcp","address":"::ffff:11.100.0.10","port":8080,"process":"app","services":null},` +
		`{"proto":"icmp","address":"0.0.0.0","port":1,"process":"x"},` +
		`{"proto":"tcp","address":"0.0.0.0","port":0,"process":"x"},` +
		`{"proto":"tcp","address":"0.0.0.0","port":70000,"process":"x"},` +
		`{"proto":"tcp","address":"not-an-ip","port":80,"process":"x"},` +
		`{"proto":"tcp","address":"0.0.0.0","port":81,"process":""}` +
		`]}` + "\n"
	inv, err := ParsePortsListening([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range inv.Items {
		got = append(got, fmt.Sprintf("%s|%s|%d|%s|%s|%s", e.Protocol, e.Address, e.Port, e.Process, strings.Join(e.Services, "+"), e.Scope()))
	}
	want := []string{
		"tcp|0.0.0.0|135|svchost|RpcEptMapper+RpcSs|all",
		"tcp|::|135|svchost|RpcEptMapper+RpcSs|all",
		"tcp|11.100.0.10|3389|svchost|TermService|specific",
		"udp|fe80::1|5353|Пример||specific",
		"tcp|127.0.0.1|5432|postgres|postgresql-x64-15|loopback",
		"tcp|11.100.0.10|8080|app||specific",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("записи:\n got %q\nwant %q", got, want)
	}
	if inv.Truncated {
		t.Error("не обрезано")
	}
}

func TestParsePortsListening_Bad(t *testing.T) {
	for name, out := range map[string]string{
		"пусто":      "",
		"не JSON":    `{"items":[{"proto":`,
		"нет списка": `{"other":1}`,
		"массив":     `[1,2]`,
	} {
		_, err := ParsePortsListening([]byte(out))
		if err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
			continue
		}
		// Текст ошибки не содержит куска вывода машины.
		if strings.Contains(err.Error(), "proto") || strings.Contains(err.Error(), "other") {
			t.Errorf("%s: в ошибке кусок вывода: %v", name, err)
		}
	}
}

func TestParsePortsListening_Truncated(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := range 6000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"proto":"tcp","address":"0.0.0.0","port":%d,"process":"p","services":[]}`, i%60000+1)
	}
	b.WriteString(`]}`)
	inv, err := ParsePortsListening([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Items) != MaxPortItems || !inv.Truncated {
		t.Errorf("записей %d, обрезан %v", len(inv.Items), inv.Truncated)
	}
	if inv.Items[0].Port != 1 {
		t.Errorf("порядок по порту: %d", inv.Items[0].Port)
	}
}

func TestParsePortsListening_CleansText(t *testing.T) {
	inv, err := ParsePortsListening([]byte(`{"items":[{"proto":"tcp","address":"0.0.0.0","port":80,"process":"a\u0001b\u007f` +
		strings.Repeat("я", 300) + `","services":["S\u0002"]}]}`))
	if err != nil || len(inv.Items) != 1 {
		t.Fatalf("%v %v", err, inv)
	}
	e := inv.Items[0]
	if len([]rune(e.Process)) != maxStatusText || strings.ContainsAny(e.Process, "\x01\x7f") || e.Services[0] != "S" {
		t.Errorf("текст должен быть очищен и обрезан: %q %q", e.Process, e.Services)
	}
}

func TestMatchPort(t *testing.T) {
	e := PortEntry{Protocol: "tcp", Address: "0.0.0.0", Port: 3389, Process: "svchost", Services: []string{"TermService"}}
	for f, want := range map[PortFilter]bool{
		{}:                                 true,
		{Protocol: "udp"}:                  false,
		{Protocol: "tcp", Scope: "all"}:    true,
		{Scope: "loopback"}:                false,
		{Query: "termser"}:                 true,
		{Query: "xyz"}:                     false,
		{Query: "3389"}:                    true,
		{Query: "338"}:                     true,
		{Query: "svch", Protocol: "tcp"}:   true,
		{Query: "svch", Scope: "specific"}: false,
	} {
		if got := MatchPort(e, f); got != want {
			t.Errorf("%+v: %v, ожидалось %v", f, got, want)
		}
	}
}

func TestNameValidators(t *testing.T) {
	for s, want := range map[string]bool{
		"TermService": true, "MSSQL$SQLEXPRESS": true, "svc_1.x-2": true, "": false, "a b": false, "x*": false,
		"a?": false, "[a]": false, "a;b": false, "a'b": false, "a\"b": false, "a`b": false, "a|b": false,
		strings.Repeat("a", 81): false, strings.Repeat("a", 80): true, "служба": false,
	} {
		if got := ServiceNameOK(s); got != want {
			t.Errorf("ServiceNameOK(%q) = %v", s, got)
		}
	}
	for s, want := range map[string]bool{
		"svchost": true, "Code - Insiders": true, "Пример (1)": true, "": false, " x": false, "x ": false,
		"a;b": false, "a'b": false, "$(x)": false, "a|b": false, "a\nb": false, strings.Repeat("a", 101): false,
	} {
		if got := ProcessNameOK(s); got != want {
			t.Errorf("ProcessNameOK(%q) = %v", s, got)
		}
	}
}
