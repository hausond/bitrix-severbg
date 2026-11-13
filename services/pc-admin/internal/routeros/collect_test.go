package routeros

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// Выдуманные данные: MAC и адреса из документационных диапазонов, имена — вымышленные.
const (
	dhcpV7 = `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=laptop-example status=bound last-seen=3s dynamic=yes disabled=no
1 address=192.0.2.11 mac-address=AA:BB:CC:00:00:02 host-name="phone example" status=waiting last-seen=2h5m dynamic=no disabled=no
2 X address=192.0.2.12 mac-address=AA:BB:CC:00:00:03 status=bound last-seen=never dynamic=no disabled=yes
3 address=192.0.2.13 mac-address=AA:BB:CC:00:00:04 host-name="\D0\98\D0\B2\D0\B0\D0\BD" status=bound last-seen=1m dynamic=yes
`
	arpV7 = `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 interface=bridge1 status=reachable complete=yes invalid=no dynamic=yes disabled=no
1 D address=192.0.2.99 mac-address=AA:BB:CC:00:00:02 interface=bridge1 status=failed complete=no invalid=no dynamic=yes disabled=no
`
	bridgeV7 = `0 D mac-address=AA:BB:CC:00:00:01 on-interface=ether3 vid=20 local=no invalid=no disabled=no
1 L mac-address=AA:BB:CC:FF:00:01 on-interface=bridge1 vid=1 local=yes invalid=no disabled=no
`
	neighborV7 = `0 mac-address=AA:BB:CC:11:00:01 address=192.0.2.2 identity=switch-example platform=MikroTik board=CRS326 version="7.14 (stable)" interface=ether1
`
)

// Вывод RouterOS 6: логические колонки показаны флагами, без «yes/no».
const (
	dhcpV6 = ` 0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=laptop-example status=bound last-seen=3s
 1 X address=192.0.2.12 mac-address=AA:BB:CC:00:00:03 status=bound last-seen=never
`
	arpV6 = ` 0 DC address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 interface=bridge1
 1 D  address=192.0.2.99 mac-address=AA:BB:CC:00:00:02 interface=bridge1
`
	bridgeV6 = ` 0 D mac-address=AA:BB:CC:00:00:01 on-interface=ether3
 1 L mac-address=AA:BB:CC:FF:00:01 on-interface=bridge1
`
)

func collectOutputs(dhcp, arp, bridge, neighbor string) map[string]sshxtest.Reply {
	out := okOutputs()
	out[cmdDHCP] = sshxtest.Reply{Stdout: []byte(dhcp)}
	out[cmdARP] = sshxtest.Reply{Stdout: []byte(arp)}
	out[cmdBridge] = sshxtest.Reply{Stdout: []byte(bridge)}
	out[cmdNeighbor] = sshxtest.Reply{Stdout: []byte(neighbor)}
	return out
}

func collectOK(t *testing.T, outputs map[string]sshxtest.Reply, mod func(*Config)) (CollectResult, *recorder, *sshxtest.Server) {
	t.Helper()
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, outputs)})
	res, err := newClient(srv, mod).Collect(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	return res, rec, srv
}

func sourceByName(res CollectResult, name string) domain.SourceReport {
	for _, s := range res.Sources {
		if s.Source == name {
			return s
		}
	}
	return domain.SourceReport{}
}

func TestCollectV7(t *testing.T) {
	res, rec, srv := collectOK(t, collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7), nil)
	for _, name := range []string{domain.SourceDHCP, domain.SourceARP, domain.SourceBridge, domain.SourceNeighbor} {
		if s := sourceByName(res, name); s.Status != domain.SourceOK || s.ParseSkipped != 0 {
			t.Fatalf("источник %s: %+v", name, s)
		}
	}
	if len(res.Raw.Leases) != 4 || len(res.Raw.ARP) != 2 || len(res.Raw.Bridge) != 2 || len(res.Raw.Neighbors) != 1 {
		t.Fatalf("записей: dhcp=%d arp=%d bridge=%d neighbor=%d", len(res.Raw.Leases), len(res.Raw.ARP), len(res.Raw.Bridge), len(res.Raw.Neighbors))
	}
	l := res.Raw.Leases
	if l[0].MAC != "AA:BB:CC:00:00:01" || l[0].Address != "192.0.2.10" || l[0].Hostname != "laptop-example" || !l[0].Dynamic ||
		l[0].LastSeenSecs == nil || *l[0].LastSeenSecs != 3 {
		t.Fatalf("аренда 0: %+v", l[0])
	}
	if l[1].Hostname != "phone example" || l[1].Status != "waiting" || l[1].LastSeenSecs == nil || *l[1].LastSeenSecs != 2*3600+5*60 {
		t.Fatalf("аренда 1: %+v", l[1])
	}
	if !l[2].Disabled || l[2].LastSeenSecs != nil || l[2].LastSeenRaw != "never" {
		t.Fatalf("аренда 2: %+v", l[2])
	}
	if l[3].Hostname != "Иван" {
		t.Fatalf("имя с экранированием: %q", l[3].Hostname)
	}
	if a := res.Raw.ARP[0]; !a.Complete || a.Status != "reachable" || a.Interface != "bridge1" {
		t.Fatalf("ARP 0: %+v", a)
	}
	if a := res.Raw.ARP[1]; domain.ARPComplete(a) {
		t.Fatalf("ARP failed не должна считаться рабочей: %+v", a)
	}
	if b := res.Raw.Bridge[0]; b.VID == nil || *b.VID != 20 || b.Interface != "ether3" || b.Local {
		t.Fatalf("хост моста 0: %+v", b)
	}
	if !res.Raw.Bridge[1].Local {
		t.Fatalf("хост моста 1 — собственный интерфейс: %+v", res.Raw.Bridge[1])
	}
	if n := res.Raw.Neighbors[0]; n.Identity != "switch-example" || n.Version != "7.14 (stable)" || n.Address != "192.0.2.2" {
		t.Fatalf("сосед: %+v", n)
	}
	// Ровно три команды сведений и четыре источника, по одному запуску, одним соединением и одной парольной попыткой.
	want := append(append([]string(nil), Commands...), cmdDHCP, cmdARP, cmdBridge, cmdNeighbor)
	if got := rec.commands(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("команды: %q", got)
	}
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d; ожидался один сеанс", srv.Connections())
	}
	if m := srv.AuthMethods(); len(m) != 1 || m[0] != "password" {
		t.Fatalf("попытки входа: %v", m)
	}
	if !res.Authenticated || res.Fingerprint != srv.HostKeyFingerprint() || res.Info.Identity == "" {
		t.Fatalf("итог входа: %+v", res.Result)
	}
}

func TestCollectV6Flags(t *testing.T) {
	res, _, _ := collectOK(t, collectOutputs(dhcpV6, arpV6, bridgeV6, ""), nil)
	if len(res.Raw.Leases) != 2 || len(res.Raw.ARP) != 2 || len(res.Raw.Bridge) != 2 || len(res.Raw.Neighbors) != 0 {
		t.Fatalf("записей: %+v", res.Sources)
	}
	if !res.Raw.Leases[0].Dynamic || !res.Raw.Leases[1].Disabled {
		t.Fatalf("флаги аренды: %+v", res.Raw.Leases)
	}
	if !res.Raw.ARP[0].Complete || res.Raw.ARP[1].Complete {
		t.Fatalf("флаг C: %+v", res.Raw.ARP)
	}
	if res.Raw.Bridge[0].Local || !res.Raw.Bridge[1].Local {
		t.Fatalf("флаг L: %+v", res.Raw.Bridge)
	}
	// Пустой ответ — норма (источник ok), а не ошибка.
	if s := sourceByName(res, domain.SourceNeighbor); s.Status != domain.SourceOK || s.Records != 0 {
		t.Fatalf("пустой источник: %+v", s)
	}
}

// Поле comment не запрашивается; даже если роутер его вернёт, его значение не разбирается и не сохраняется.
func TestCollectNeverRequestsOrKeepsComment(t *testing.T) {
	for _, c := range append(append([]string(nil), Commands...), allCollectCommands()...) {
		if strings.Contains(c, "comment") {
			t.Fatalf("команда запрашивает comment: %q", c)
		}
		if !strings.Contains(c, " print") {
			t.Fatalf("команда не print: %q", c)
		}
	}
	const marker = "ПЕРСОНАЛЬНЫЕ-ДАННЫЕ-КВ-15"
	dhcp := `0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=h1 status=bound comment="` + marker + `"` + "\n"
	res, _, _ := collectOK(t, collectOutputs(dhcp, "", "", ""), nil)
	if s := fmt.Sprintf("%+v", res); strings.Contains(s, marker) {
		t.Fatal("значение comment попало в результат")
	}
}

func allCollectCommands() []string {
	var out []string
	for _, s := range SourceCommands {
		out = append(out, s.Cmds...)
	}
	return out
}

// Имя хоста в кавычках не может подделать другие поля записи.
func TestCollectHostnameCannotInjectFields(t *testing.T) {
	dhcp := `0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name="x mac-address=AA:BB:CC:DD:EE:99 address=203.0.113.9" status=bound` + "\n"
	res, _, _ := collectOK(t, collectOutputs(dhcp, "", "", ""), nil)
	l := res.Raw.Leases
	if len(l) != 1 || l[0].MAC != "AA:BB:CC:00:00:01" || l[0].Address != "192.0.2.10" || !strings.HasPrefix(l[0].Hostname, "x mac-address=") {
		t.Fatalf("подделка полей: %+v", l)
	}
}

func TestCollectSkipsBrokenLines(t *testing.T) {
	dhcp := "Flags: X - disabled, D - dynamic\n" +
		"0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 status=bound\n" +
		"мусор без полей\n" +
		"1 address=192.0.2.11 mac-address=не-mac status=bound\n" +
		"2 address=192.0.2.12 mac-address=aa-bb-cc-00-00-05 status=bound\n"
	res, _, _ := collectOK(t, collectOutputs(dhcp, "", "", ""), nil)
	s := sourceByName(res, domain.SourceDHCP)
	if s.Status != domain.SourceOK || s.Records != 2 || s.ParseSkipped != 2 {
		t.Fatalf("итог источника: %+v", s)
	}
	if res.Raw.Leases[1].MAC != "AA:BB:CC:00:00:05" {
		t.Fatalf("MAC с дефисами не нормализован: %+v", res.Raw.Leases[1])
	}
}

func TestCollectUnknownCommandIsUnavailable(t *testing.T) {
	out := collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7)
	// Соседи: роутер отвечает «нет такой команды» с кодом 0 (так делает RouterOS по ssh) в обоих вариантах.
	out[cmdNeighbor] = sshxtest.Reply{Stdout: []byte("bad command name neighbor (line 1 column 5)\n")}
	out[cmdNeighborPlain] = sshxtest.Reply{Stdout: []byte("bad command name neighbor (line 1 column 5)\n")}
	// ARP: первый вариант колонок отвергнут, второй годится.
	out[cmdARP] = sshxtest.Reply{Stdout: []byte("expected end of command (line 1 column 60)\n")}
	out[cmdARPPlain] = sshxtest.Reply{Stdout: []byte(arpV7)}
	// Мост: ненулевой код выхода и текст в stderr.
	out[cmdBridge] = sshxtest.Reply{Stderr: []byte("bad command name host"), Exit: 1}
	out[cmdBridgePlain] = sshxtest.Reply{Stderr: []byte("bad command name host"), Exit: 1}
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, out)})
	res, err := newClient(srv, nil).Collect(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	if s := sourceByName(res, domain.SourceNeighbor); s.Status != domain.SourceUnavailable || s.ErrorCode != "" {
		t.Fatalf("соседи: %+v", s)
	}
	if s := sourceByName(res, domain.SourceBridge); s.Status != domain.SourceUnavailable {
		t.Fatalf("мост: %+v", s)
	}
	if s := sourceByName(res, domain.SourceARP); s.Status != domain.SourceOK || s.Records != 2 {
		t.Fatalf("ARP через второй вариант: %+v", s)
	}
	if s := sourceByName(res, domain.SourceDHCP); s.Status != domain.SourceOK {
		t.Fatalf("DHCP: %+v", s)
	}
}

// Отказ в правах — настоящая ошибка источника, а не «нет такой команды».
func TestCollectPermissionDeniedIsFailed(t *testing.T) {
	out := collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7)
	out[cmdDHCP] = sshxtest.Reply{Stdout: []byte("failure: not enough permissions (9)\n")}
	res, _, _ := collectOK(t, out, nil)
	if s := sourceByName(res, domain.SourceDHCP); s.Status != domain.SourceFailed || s.ErrorCode != string(CodeCommandFailed) {
		t.Fatalf("DHCP: %+v", s)
	}
}

func TestCollectSourceTimeoutKeepsOthers(t *testing.T) {
	out := collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7)
	out[cmdARP] = sshxtest.Reply{Hang: true}
	res, _, srv := collectOK(t, out, func(c *Config) { c.CmdTimeout = 300 * time.Millisecond })
	if s := sourceByName(res, domain.SourceARP); s.Status != domain.SourceFailed || s.ErrorCode != string(CodeTimeout) {
		t.Fatalf("ARP: %+v", s)
	}
	for _, name := range []string{domain.SourceDHCP, domain.SourceBridge, domain.SourceNeighbor} {
		if s := sourceByName(res, name); s.Status != domain.SourceOK {
			t.Fatalf("источник %s после таймаута другого: %+v", name, s)
		}
	}
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d", srv.Connections())
	}
}

func TestCollectOutputBudget(t *testing.T) {
	big := strings.Repeat("0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 status=bound\n", 200)
	out := collectOutputs(big, arpV7, bridgeV7, neighborV7)
	res, _, _ := collectOK(t, out, func(c *Config) { c.CollectMaxOutput = 2000 })
	if s := sourceByName(res, domain.SourceDHCP); s.Status != domain.SourceFailed || s.ErrorCode != string(CodeOutputTooLarge) {
		t.Fatalf("DHCP: %+v", s)
	}
	if len(res.Raw.Leases) != 0 {
		t.Fatal("записи слишком большого вывода не должны попадать в результат")
	}
}

func TestCollectAuthFailedAndHostKey(t *testing.T) {
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: "другой-example", Handler: routerOS(rec, collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7))})
	res, err := newClient(srv, nil).Collect(context.Background(), target(srv))
	wantCode(t, err, CodeAuthFailed)
	if res.Authenticated || len(rec.commands()) != 0 {
		t.Fatalf("после ошибки входа ничего не отправляется: %v", rec.commands())
	}
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d", srv.Connections())
	}

	ok := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, collectOutputs("", "", "", ""))})
	tg := target(ok)
	tg.HostKeySHA256 = "SHA256:другой"
	_, err = newClient(ok, nil).Collect(context.Background(), tg)
	wantCode(t, err, CodeHostKeyMismatch)
}

func TestParseTerseLine(t *testing.T) {
	cases := []struct {
		name, line string
		ok         bool
		flags      string
		kv         map[string]string
	}{
		{"с номером и флагами", `3 DX address=1.2.3.4 name="a b"`, true, "DX", map[string]string{"address": "1.2.3.4", "name": "a b"}},
		{"без номера", `address=1.2.3.4`, true, "", map[string]string{"address": "1.2.3.4"}},
		{"экранирование", `0 n="a\"b\\c\5F"`, true, "", map[string]string{"n": `a"b\c_`}},
		{"hex без кавычек", `0 n=\D0\98\D0\B2-\5Fx m=a\zb`, true, "", map[string]string{"n": "Ив-_x", "m": `a\zb`}},
		{"пустое значение", `0 a= b=2`, true, "", map[string]string{"a": "", "b": "2"}},
		{"без пар", `Flags: X - disabled`, false, "", nil},
		{"обрыв кавычки", `0 a="незакрытая`, true, "", map[string]string{"a": "незакрытая"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec, ok := parseTerseLine(c.line)
			if ok != c.ok {
				t.Fatalf("ok = %v", ok)
			}
			if !ok {
				return
			}
			if rec.flags != c.flags {
				t.Fatalf("флаги %q; ожидались %q", rec.flags, c.flags)
			}
			for k, v := range c.kv {
				if rec.kv[k] != v {
					t.Fatalf("%s = %q; ожидалось %q (%v)", k, rec.kv[k], v, rec.kv)
				}
			}
		})
	}
}

func TestRouterFailureClassification(t *testing.T) {
	for text, want := range map[string]failKind{
		"":                                       failNone,
		"0 address=1.2.3.4\n":                    failNone,
		"bad command name foo (line 1 column 2)": failUnknown,
		"expected end of command (line 1)":       failUnknown,
		"failure: not enough permissions (9)":    failOther,
		"\n\nFlags: X\n":                         failNone,
	} {
		if got := routerFailure(text); got != want {
			t.Errorf("routerFailure(%q) = %v; ожидалось %v", text, got, want)
		}
	}
}

// Комментарий аренды — название устройства из Winbox: запрашивается только при LeaseComments, остальные comment — никогда.
func TestCollectLeaseComments(t *testing.T) {
	cmds := sourcesFor(true)
	if cmds[0].Source != domain.SourceDHCP || cmds[0].Cmds[0] != cmdDHCPComment || cmds[0].Cmds[1] != cmdDHCP {
		t.Fatalf("команды аренд при LeaseComments: %v", cmds[0].Cmds)
	}
	for _, s := range cmds[1:] {
		for _, c := range s.Cmds {
			if strings.Contains(c, "comment") {
				t.Fatalf("comment запрошен не у аренд: %q", c)
			}
		}
	}
	if off := sourcesFor(false); strings.Contains(strings.Join(off[0].Cmds, " "), "comment") {
		t.Fatal("LeaseComments выключен, а comment запрошен")
	}

	const named = "Кв. 15 Подъезд 2"
	dhcp := `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 host-name=laptop-example comment="` + named + `" status=bound last-seen=3s
1 address=192.0.2.11 mac-address=AA:BB:CC:00:00:02 host-name=phone-example status=bound last-seen=5s
`
	out := collectOutputs(dhcp, "", "", "")
	out[cmdDHCPComment] = sshxtest.Reply{Stdout: []byte(dhcp)}
	res, rec, _ := collectOK(t, out, func(c *Config) { c.LeaseComments = true })
	if len(res.Raw.Leases) != 2 || res.Raw.Leases[0].Comment != named || res.Raw.Leases[1].Comment != "" {
		t.Fatalf("комментарии аренд: %+v", res.Raw.Leases)
	}
	if res.Raw.Leases[0].Hostname != "laptop-example" {
		t.Fatalf("host-name потерян: %+v", res.Raw.Leases[0])
	}
	asked := false
	for _, c := range rec.commands() {
		asked = asked || c == cmdDHCPComment
	}
	if !asked {
		t.Fatal("команда с comment не выполнялась")
	}

	// Роутер не принял колонку — запасной вариант без comment, источник не падает.
	out = collectOutputs(dhcp, "", "", "")
	out[cmdDHCPComment] = sshxtest.Reply{Stderr: []byte("failure: unknown parameter"), Exit: 1}
	res, _, _ = collectOK(t, out, func(c *Config) { c.LeaseComments = true })
	if s := sourceByName(res, domain.SourceDHCP); s.Status != domain.SourceOK {
		t.Fatalf("источник DHCP при отказе от comment: %+v", s)
	}
}
