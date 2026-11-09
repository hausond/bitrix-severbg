package domain

import (
	"fmt"
	"strings"
	"testing"
)

const fwSample = `{"profiles":[` +
	`{"profile":"Public","enabled":true,"default_inbound":"Block","default_outbound":"Allow"},` +
	`{"profile":"Domain","enabled":"True","default_inbound":"NotConfigured","default_outbound":"Allow"},` +
	`{"profile":"Domain","enabled":false,"default_inbound":"Allow","default_outbound":"Allow"},` +
	`{"profile":"Other","enabled":true}],` +
	`"rules":[` +
	`{"name":"{A1}","display_name":"Удалённый рабочий стол","direction":"Inbound","action":"Allow","enabled":true,"profile":"Domain, Private","protocol":"TCP","local_ports":"3389","remote_ports":"Any","program":"C:\\Windows\\System32\\svchost.exe","group":"@FirewallAPI.dll,-28752"},` +
	`{"name":"{B2}","display_name":"Block telnet","direction":"outbound","action":"BLOCK","enabled":"false","profile":"Any","protocol":"6","local_ports":["23","8000-8010"],"remote_ports":[],"program":"Any","group":""},` +
	`{"name":"{A1}","display_name":"Дубль","direction":"Inbound","action":"Allow","enabled":true},` +
	`{"name":"","display_name":"Без имени","direction":"Inbound","action":"Allow"},` +
	`{"name":"{C3}","display_name":"x","direction":"both","action":"Allow"},` +
	`{"name":"{D4}","display_name":"y","direction":"Inbound","action":"NotConfigured"},` +
	`{"name":"{E5}","display_name":"All profiles","direction":"Inbound","action":"Allow","enabled":1,"profile":"Domain, Private, Public","protocol":"ICMPv4","local_ports":"Any","remote_ports":"Any","program":"/usr/bin/tool.exe","group":""}` +
	`]}`

func TestParseFirewallRules(t *testing.T) {
	snap, err := ParseFirewallRules([]byte("noise\n" + fwSample + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	var profiles []string
	for _, p := range snap.Profiles {
		profiles = append(profiles, fmt.Sprintf("%s/%v/%s/%s", p.Profile, p.Enabled, p.DefaultInbound, p.DefaultOutbound))
	}
	if got := strings.Join(profiles, " "); got != "domain/true/not_configured/allow private... " && !strings.HasPrefix(got, "domain/true/not_configured/allow public/true/block/allow") {
		t.Errorf("профили: %s", got)
	}
	var rules []string
	for _, r := range snap.Rules {
		rules = append(rules, fmt.Sprintf("%s|%s|%s|%s|%v|%s|%s|%s|%s|%s", r.DisplayName, r.Direction, r.Action, r.Profile, r.Enabled,
			r.Protocol, r.LocalPorts, r.RemotePorts, r.Program, r.Group))
	}
	want := []string{
		"All profiles|inbound|allow|any|true|icmpv4|Any|Any|tool.exe|",
		"Block telnet|outbound|block|any|false|6|23,8000-8010|any||",
		"Удалённый рабочий стол|inbound|allow|domain,private|true|tcp|3389|Any|svchost.exe|@FirewallAPI.dll,-28752",
	}
	if strings.Join(rules, "\n") != strings.Join(want, "\n") {
		t.Errorf("правила:\n got %q\nwant %q", rules, want)
	}
}

func TestParseFirewallRules_Bad(t *testing.T) {
	for name, out := range map[string]string{"пусто": "", "не JSON": `{"rules":[{`, "нет списка": `{"profiles":[]}`} {
		if _, err := ParseFirewallRules([]byte(out)); err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
		} else if strings.ContainsAny(err.Error(), "{}[]\"") {
			t.Errorf("%s: в ошибке кусок вывода: %v", name, err)
		}
	}
}

func TestParseFirewallRules_Truncated(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"profiles":[],"rules":[`)
	for i := range 5200 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"r%d","display_name":"R %05d","direction":"Inbound","action":"Allow","enabled":true}`, i, i)
	}
	b.WriteString(`]}`)
	snap, err := ParseFirewallRules([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rules) != MaxFirewallRules || !snap.Truncated {
		t.Errorf("правил %d, обрезан %v", len(snap.Rules), snap.Truncated)
	}
}

func TestProgramNameIsFileOnly(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Program Files\App\app.exe`: "app.exe", "/opt/app/run": "run", "Any": "", "any": "", "": "", "System": "System",
		`\\server\share\x.exe`: "x.exe", `C:\dir\`: "",
	} {
		if got := programName(in); got != want {
			t.Errorf("programName(%q) = %q, ожидалось %q", in, got, want)
		}
	}
}

func TestMatchFirewall(t *testing.T) {
	r := FirewallRule{Name: "{A1}", DisplayName: "Удалённый рабочий стол", Direction: "inbound", Action: "allow", Enabled: true,
		Program: "svchost.exe", Group: "Remote Desktop"}
	yes, no := true, false
	for f, want := range map[string]bool{
		"":          true,
		"direction": true,
	} {
		_ = f
		_ = want
	}
	cases := []struct {
		f    FirewallFilter
		want bool
	}{
		{FirewallFilter{}, true},
		{FirewallFilter{Direction: "outbound"}, false},
		{FirewallFilter{Action: "block"}, false},
		{FirewallFilter{Enabled: &yes}, true},
		{FirewallFilter{Enabled: &no}, false},
		{FirewallFilter{Query: "рабочий"}, true},
		{FirewallFilter{Query: "remote desk"}, true},
		{FirewallFilter{Query: "svchost"}, true},
		{FirewallFilter{Query: "nothing"}, false},
	}
	for i, c := range cases {
		if got := MatchFirewall(r, c.f); got != c.want {
			t.Errorf("случай %d: %v, ожидалось %v", i, got, c.want)
		}
	}
}
