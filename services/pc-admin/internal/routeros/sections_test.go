package routeros

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// Выдуманные данные. ФИО в comment подсунуто в вывод специально: запрашиваться оно не должно, а если пришло — не
// сохраняется (в разделе только колонки белого списка).
const fakeName = "Иванов Иван Иванович"

func sectionFixtures() map[string]string {
	return map[string]string{
		"interfaces": `0 R name=ether1 type=ether mtu=1500 rx-byte=1000 tx-byte=2000 rx-packet=10 tx-packet=20 running=yes disabled=no comment="` + fakeName + `"
1 X name=ether2 type=ether mtu=1500 running=no disabled=yes
2 R name=bridge1 type=bridge mtu=1500 running=yes disabled=no
`,
		"addresses": `0 address=192.0.2.1/24 network=192.0.2.0 interface=bridge1 disabled=no dynamic=no comment="` + fakeName + `"
1 D address=198.51.100.5/30 network=198.51.100.4 interface=ether1 disabled=no dynamic=yes
`,
		"routes": `0 A S dst-address=0.0.0.0/0 gateway=198.51.100.6 distance=1 active=yes dynamic=no disabled=no
1 ADC dst-address=192.0.2.0/24 gateway=bridge1 distance=0 active=yes dynamic=yes disabled=no
`,
		"dhcp.servers":  "0 name=dhcp1 interface=bridge1 address-pool=pool1 lease-time=10m disabled=no\n",
		"dhcp.pools":    "0 name=pool1 ranges=192.0.2.10-192.0.2.200\n",
		"dhcp.networks": "0 address=192.0.2.0/24 gateway=192.0.2.1 dns-server=192.0.2.1\n",
		"firewall_filter": `0 chain=input action=accept protocol=tcp dst-port=22 in-interface=bridge1 connection-state=new disabled=no dynamic=no bytes=100 packets=2 comment="` + fakeName + `"
1 X chain=forward action=drop disabled=yes dynamic=no bytes=0 packets=0
`,
		"firewall_nat": `0 chain=srcnat action=masquerade out-interface=ether1 disabled=no dynamic=no bytes=5 packets=1
1 chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.0.2.50 to-ports=80 in-interface=ether1 disabled=no dynamic=no bytes=0 packets=0
`,
		"queues.simple":   "0 name=q1 target=192.0.2.0/24 max-limit=10M/10M disabled=no\n",
		"queues.tree":     "",
		"dns.settings":    "servers: 192.0.2.53\nallow-remote-requests: yes\ncache-size: 2048KiB\n",
		"system.health":   "0 name=voltage value=24.1 type=V\n1 name=temperature value=41 type=C\n",
		"system.update":   "channel: stable\ninstalled-version: 7.14.3\nlatest-version: 7.15\nstatus: System is already up to date\n",
		"system.packages": "0 name=routeros version=7.14.3 disabled=no\n1 X name=wifi-qcom version=7.14.3 disabled=yes\n",
		"users": `0 name=admin group=full disabled=no last-logged-in=nov/12/2026 10:00:00 address=192.0.2.0/24
1 X name=ivanov group=read disabled=yes
`,
		"services": `0 name=ssh port=22 address=192.0.2.0/24 disabled=no
1 X name=telnet port=23 disabled=yes
2 name=winbox port=8291 disabled=no
`,
	}
}

// sectionOutputs подставляет фикстуры под первый вариант команды каждой части.
func sectionOutputs(comments bool, fx map[string]string) map[string]sshxtest.Reply {
	out := collectOutputs(dhcpV7, arpV7, bridgeV7, neighborV7)
	for _, sec := range SectionSpecs(comments) {
		for _, p := range sec.parts {
			key := sec.name
			if len(sec.parts) > 1 {
				key += "." + p.key
			}
			if sec.name == domain.SectionDNS {
				key = "dns.settings"
			}
			if v, ok := fx[key]; ok {
				out[p.cmds[0]] = sshxtest.Reply{Stdout: []byte(v)}
			}
		}
	}
	return out
}

func refreshOK(t *testing.T, outputs map[string]sshxtest.Reply, mod func(*Config)) (CollectResult, *recorder, *sshxtest.Server) {
	t.Helper()
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, outputs)})
	res, err := newClient(srv, mod).Refresh(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	return res, rec, srv
}

func sectionOf(t *testing.T, res CollectResult, name string) (domain.RouterSectionSave, map[string]json.RawMessage) {
	t.Helper()
	for _, s := range res.Sections {
		if s.Section == name {
			var m map[string]json.RawMessage
			if s.OK {
				if err := json.Unmarshal(s.Data, &m); err != nil {
					t.Fatalf("раздел %s: %v", name, err)
				}
			}
			return s, m
		}
	}
	t.Fatalf("раздела %s нет в итоге", name)
	return domain.RouterSectionSave{}, nil
}

func rowsOf(t *testing.T, m map[string]json.RawMessage, key string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal(m[key], &rows); err != nil {
		t.Fatalf("часть %s: %v (%s)", key, err, m[key])
	}
	return rows
}

func TestRefreshOneSessionAllSections(t *testing.T) {
	res, rec, srv := refreshOK(t, sectionOutputs(false, sectionFixtures()), nil)
	if srv.Connections() != 1 {
		t.Fatalf("соединений %d; всё должно идти одним сеансом", srv.Connections())
	}
	if len(res.Sections) != len(domain.SectionOrder) {
		t.Fatalf("разделов %d, ожидалось %d", len(res.Sections), len(domain.SectionOrder))
	}
	for i, s := range res.Sections {
		if s.Section != domain.SectionOrder[i] || !s.OK {
			t.Fatalf("раздел %d: %+v", i, s)
		}
	}
	// Команды: сведения о роутере, источники 10.18b, разделы — по одному запуску первого варианта.
	var want []string
	want = append(want, Commands...)
	want = append(want, cmdDHCP, cmdARP, cmdBridge, cmdNeighbor)
	want = append(want, SectionCommandsFirstVariants(false)...)
	if got := rec.commands(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("команды:\n%s\nожидались:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if m := srv.AuthMethods(); len(m) != 1 {
		t.Fatalf("попытки входа: %v", m)
	}
}

// SectionCommandsFirstVariants — первые варианты команд всех частей в порядке выполнения (для проверок).
func SectionCommandsFirstVariants(comments bool) []string {
	var out []string
	for _, sec := range SectionSpecs(comments) {
		for _, p := range sec.parts {
			out = append(out, p.cmds[0])
		}
	}
	return out
}

func TestSectionsParsedValues(t *testing.T) {
	res, _, _ := refreshOK(t, sectionOutputs(false, sectionFixtures()), nil)

	_, m := sectionOf(t, res, domain.SectionInterfaces)
	ifs := rowsOf(t, m, "interfaces")
	if len(ifs) != 3 || ifs[0]["name"] != "ether1" || ifs[0]["running"] != true || ifs[0]["disabled"] != false ||
		ifs[0]["rx-byte"] != "1000" || ifs[1]["disabled"] != true || ifs[1]["running"] != false {
		t.Fatalf("интерфейсы: %+v", ifs)
	}
	_, m = sectionOf(t, res, domain.SectionAddresses)
	if a := rowsOf(t, m, "addresses"); len(a) != 2 || a[0]["address"] != "192.0.2.1/24" || a[1]["dynamic"] != true {
		t.Fatalf("адреса: %+v", a)
	}
	_, m = sectionOf(t, res, domain.SectionRoutes)
	if r := rowsOf(t, m, "routes"); len(r) != 2 || r[0]["dst-address"] != "0.0.0.0/0" || r[0]["gateway"] != "198.51.100.6" || r[0]["active"] != true {
		t.Fatalf("маршруты: %+v", r)
	}
	_, m = sectionOf(t, res, domain.SectionDHCP)
	if s, p, n := rowsOf(t, m, "servers"), rowsOf(t, m, "pools"), rowsOf(t, m, "networks"); len(s) != 1 || s[0]["address-pool"] != "pool1" ||
		p[0]["ranges"] != "192.0.2.10-192.0.2.200" || n[0]["gateway"] != "192.0.2.1" {
		t.Fatalf("DHCP: %v %v %v", s, p, n)
	}
	_, m = sectionOf(t, res, domain.SectionFirewallFilter)
	if f := rowsOf(t, m, "rules"); len(f) != 2 || f[0]["dst-port"] != "22" || f[0]["bytes"] != "100" || f[1]["disabled"] != true {
		t.Fatalf("filter: %+v", f)
	}
	_, m = sectionOf(t, res, domain.SectionFirewallNAT)
	if n := rowsOf(t, m, "rules"); len(n) != 2 || n[1]["to-addresses"] != "192.0.2.50" || n[1]["to-ports"] != "80" || n[1]["action"] != "dst-nat" {
		t.Fatalf("nat: %+v", n)
	}
	_, m = sectionOf(t, res, domain.SectionQueues)
	if q := rowsOf(t, m, "simple"); len(q) != 1 || q[0]["max-limit"] != "10M/10M" {
		t.Fatalf("очереди: %+v", q)
	}
	if tr := rowsOf(t, m, "tree"); len(tr) != 0 {
		t.Fatalf("пустая часть — пустой список: %+v", tr)
	}
	_, m = sectionOf(t, res, domain.SectionDNS)
	var dns map[string]any
	_ = json.Unmarshal(m["settings"], &dns)
	if dns["servers"] != "192.0.2.53" || dns["allow-remote-requests"] != "yes" {
		t.Fatalf("DNS: %v", dns)
	}
	_, m = sectionOf(t, res, domain.SectionSystem)
	var sys map[string]map[string]any
	for _, k := range []string{"identity", "resource", "health", "update"} {
		var row map[string]any
		_ = json.Unmarshal(m[k], &row)
		if sys == nil {
			sys = map[string]map[string]any{}
		}
		sys[k] = row
	}
	if sys["identity"]["name"] != "router-example-1" || sys["resource"]["version"] != "7.14.3 (stable)" || sys["health"]["voltage"] != "24.1" ||
		sys["health"]["temperature"] != "41" || sys["update"]["latest-version"] != "7.15" || sys["update"]["channel"] != "stable" {
		t.Fatalf("система: %+v", sys)
	}
	if pk := rowsOf(t, m, "packages"); len(pk) != 2 || pk[1]["disabled"] != true {
		t.Fatalf("пакеты: %+v", pk)
	}
	_, m = sectionOf(t, res, domain.SectionUsers)
	if u := rowsOf(t, m, "users"); len(u) != 2 || u[0]["name"] != "admin" || u[0]["group"] != "full" || u[0]["address"] != "192.0.2.0/24" {
		t.Fatalf("пользователи: %+v", u)
	}
	_, m = sectionOf(t, res, domain.SectionServices)
	if sv := rowsOf(t, m, "services"); len(sv) != 3 || sv[1]["name"] != "telnet" || sv[1]["disabled"] != true || sv[2]["port"] != "8291" {
		t.Fatalf("сервисы: %+v", sv)
	}
}

// comment не запрашивается ни одной командой; а если роутер всё же прислал его — в данных раздела его нет.
func TestNoCommentRequestedAndLeakedCommentDropped(t *testing.T) {
	for _, cmd := range append(SectionCommands(false), cmdDHCP, cmdARP, cmdBridge, cmdNeighbor) {
		if strings.Contains(cmd, "comment") {
			t.Fatalf("comment в команде: %s", cmd)
		}
	}
	res, _, _ := refreshOK(t, sectionOutputs(false, sectionFixtures()), nil)
	for _, s := range res.Sections {
		if strings.Contains(string(s.Data), "Иванов") || strings.Contains(string(s.Data), "comment") {
			t.Fatalf("comment сохранён в разделе %s: %s", s.Section, s.Data)
		}
	}
}

// С PC_ADMIN_ROUTER_COLLECT_OBJECT_COMMENTS comment запрашивается только у объектов, но не у аренд, ARP, Wi-Fi и пользователей.
func TestObjectCommentsOnlyForObjects(t *testing.T) {
	withComment := map[string]bool{}
	for _, sec := range SectionSpecs(true) {
		for _, p := range sec.parts {
			for _, c := range p.cmds {
				if strings.Contains(c, "comment") {
					withComment[sec.name] = true
				}
			}
		}
	}
	for _, name := range []string{domain.SectionInterfaces, domain.SectionAddresses, domain.SectionRoutes, domain.SectionFirewallFilter,
		domain.SectionFirewallNAT, domain.SectionQueues} {
		if !withComment[name] {
			t.Fatalf("у раздела %s comment должен запрашиваться при включённой настройке", name)
		}
		delete(withComment, name)
	}
	if len(withComment) != 0 {
		t.Fatalf("comment запрашивается у лишних разделов: %v", withComment)
	}
	for _, cmd := range []string{cmdDHCP, cmdARP, cmdBridge, cmdNeighbor} {
		if strings.Contains(cmd, "comment") {
			t.Fatalf("comment у источника устройств: %s", cmd)
		}
	}
	// Пользователи и сервисы — никогда.
	for _, sec := range SectionSpecs(true) {
		if sec.name == domain.SectionUsers || sec.name == domain.SectionServices || sec.name == domain.SectionDHCP {
			for _, p := range sec.parts {
				for _, c := range p.cmds {
					if strings.Contains(c, "comment") {
						t.Fatalf("comment у раздела %s: %s", sec.name, c)
					}
				}
			}
		}
	}
	fx := sectionFixtures()
	res, _, _ := refreshOK(t, sectionOutputs(true, fx), func(c *Config) { c.ObjectComments = true })
	_, m := sectionOf(t, res, domain.SectionInterfaces)
	if rows := rowsOf(t, m, "interfaces"); rows[0]["comment"] != fakeName {
		t.Fatalf("при включённой настройке comment интерфейса показывается админу: %+v", rows[0])
	}
}

// Роутер без RouterBOARD, без health и без обновлений (CHR): это не ошибка — части недоступны.
func TestSystemSectionOptionalPartsMissing(t *testing.T) {
	fx := sectionFixtures()
	delete(fx, "system.health")
	delete(fx, "system.update")
	delete(fx, "system.packages")
	out := sectionOutputs(false, fx)
	out[CmdRouterboard] = sshxtest.Reply{Stdout: []byte(routerboardCHR)}
	res, _, _ := refreshOK(t, out, nil)
	s, m := sectionOf(t, res, domain.SectionSystem)
	if !s.OK {
		t.Fatalf("раздел system не должен падать: %+v", s)
	}
	var un []string
	_ = json.Unmarshal(m["unavailable"], &un)
	if len(un) != 3 {
		t.Fatalf("недоступные части: %v", un)
	}
}

// Отказ одной команды (нет прав) роняет только свой раздел; остальные собраны.
func TestOneSectionFailsOthersContinue(t *testing.T) {
	out := sectionOutputs(false, sectionFixtures())
	routes := SectionSpecs(false)[2].parts[0]
	for _, c := range routes.cmds {
		out[c] = sshxtest.Reply{Stdout: []byte("not enough permissions (9)\n")}
	}
	res, _, _ := refreshOK(t, out, nil)
	bad, _ := sectionOf(t, res, domain.SectionRoutes)
	if bad.OK || bad.ErrorCode != string(CodeCommandFailed) || bad.Data != nil {
		t.Fatalf("routes: %+v", bad)
	}
	for _, s := range res.Sections {
		if s.Section != domain.SectionRoutes && !s.OK {
			t.Fatalf("раздел %s не должен падать: %+v", s.Section, s)
		}
	}
}

// Неизвестная команда (например, нет пакета) — часть пуста, раздел остаётся ok.
func TestUnknownCommandIsUnavailable(t *testing.T) {
	fx := sectionFixtures()
	out := sectionOutputs(false, fx)
	spec := SectionSpecs(false)[6]
	for _, p := range spec.parts {
		for _, c := range p.cmds {
			delete(out, c)
		}
	}
	res, _, _ := refreshOK(t, out, nil)
	s, m := sectionOf(t, res, domain.SectionQueues)
	var un []string
	_ = json.Unmarshal(m["unavailable"], &un)
	if !s.OK || len(un) != 2 {
		t.Fatalf("очереди: %+v %v", s, un)
	}
}

// Запасной вариант команды: первый отвергнут роутером — пробуется второй (короткий список колонок).
func TestFallbackVariant(t *testing.T) {
	out := sectionOutputs(false, sectionFixtures())
	spec := SectionSpecs(false)[0].parts[0]
	delete(out, spec.cmds[0])
	out[spec.cmds[1]] = sshxtest.Reply{Stdout: []byte("0 R name=ether1 type=ether mtu=1500 running=yes disabled=no\n")}
	res, rec, _ := refreshOK(t, out, nil)
	_, m := sectionOf(t, res, domain.SectionInterfaces)
	if rows := rowsOf(t, m, "interfaces"); len(rows) != 1 || rows[0]["name"] != "ether1" {
		t.Fatalf("интерфейсы: %+v", rows)
	}
	if !strings.Contains(strings.Join(rec.commands(), "\n"), spec.cmds[1]) {
		t.Fatal("запасной вариант не вызывался")
	}
}

func TestRoutesLimit(t *testing.T) {
	var b strings.Builder
	for i := 0; i < domain.MaxRouteRows+5; i++ {
		fmt.Fprintf(&b, "%d dst-address=10.%d.%d.0/24 gateway=192.0.2.1 distance=1 active=yes dynamic=no disabled=no\n", i, i/250, i%250)
	}
	fx := sectionFixtures()
	fx["routes"] = b.String()
	res, _, _ := refreshOK(t, sectionOutputs(false, fx), nil)
	_, m := sectionOf(t, res, domain.SectionRoutes)
	if rows := rowsOf(t, m, "routes"); len(rows) != domain.MaxRouteRows {
		t.Fatalf("строк %d, предел %d", len(rows), domain.MaxRouteRows)
	}
	var tr []string
	_ = json.Unmarshal(m["truncated"], &tr)
	if len(tr) != 1 || tr[0] != "routes" {
		t.Fatalf("truncated: %v", tr)
	}
}

// RouterOS 6: логические колонки — флагами, health — отдельными значениями.
func TestSectionsV6Flags(t *testing.T) {
	fx := sectionFixtures()
	fx["interfaces"] = " 0 R  name=ether1 type=ether mtu=1500\n 1  X name=ether2 type=ether mtu=1500\n"
	fx["system.health"] = "voltage: 24.1V\ntemperature: 41C\n"
	res, _, _ := refreshOK(t, sectionOutputs(false, fx), nil)
	_, m := sectionOf(t, res, domain.SectionInterfaces)
	rows := rowsOf(t, m, "interfaces")
	if len(rows) != 2 || rows[0]["running"] != true || rows[1]["disabled"] != true || rows[1]["running"] != false {
		t.Fatalf("флаги: %+v", rows)
	}
	_, m = sectionOf(t, res, domain.SectionSystem)
	var h map[string]any
	_ = json.Unmarshal(m["health"], &h)
	if h["voltage"] != "24.1V" || h["temperature"] != "41C" {
		t.Fatalf("health v6: %v", h)
	}
}

func TestRefreshOutputBudgetFailsSectionNotSession(t *testing.T) {
	fx := sectionFixtures()
	fx["routes"] = strings.Repeat("0 dst-address=10.0.0.0/24 gateway=192.0.2.1 distance=1\n", 4000)
	res, _, _ := refreshOK(t, sectionOutputs(false, fx), func(c *Config) { c.RefreshMaxOutput = 200 << 10 })
	// Предел общий: раздел, не поместившийся в остаток, падает с output_too_large, сеанс не прерывается.
	failed := 0
	for _, s := range res.Sections {
		if !s.OK {
			failed++
			if s.ErrorCode != string(CodeOutputTooLarge) && s.ErrorCode != string(CodeTimeout) {
				t.Fatalf("раздел %s: %s", s.Section, s.ErrorCode)
			}
		}
	}
	if failed == 0 {
		t.Fatal("раздел с выводом больше предела должен упасть")
	}
}

// Golden: варианты команды экспорта по версии. В RouterOS 6 простой /export (с паролями) не отправляется никогда.
func TestExportCommands(t *testing.T) {
	cases := map[string]string{
		"6.49.10 (long-term)": "/export hide-sensitive",
		"6.48":                "/export hide-sensitive",
		"7.14.3 (stable)":     "/export hide-sensitive|/export",
		"7.1rc2":              "/export hide-sensitive|/export",
		"":                    "/export hide-sensitive",
		"garbage":             "/export hide-sensitive",
	}
	for ver, want := range cases {
		if got := strings.Join(ExportCommands(ver), "|"); got != want {
			t.Errorf("версия %q: %q, ожидалось %q", ver, got, want)
		}
	}
}

const sampleExport = "# 2026-11-12 10:00:00 by RouterOS 7.14.3\n# software id = ABCD-1234\n#\n/interface bridge\nadd name=bridge1\n/ip address\nadd address=192.0.2.1/24 interface=bridge1\n"

func TestExportOK(t *testing.T) {
	out := okOutputs()
	out["/export hide-sensitive"] = sshxtest.Reply{Stdout: []byte(sampleExport)}
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, out)})
	res, err := newClient(srv, nil).Export(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != sampleExport || res.Info.Version == "" {
		t.Fatalf("итог: %+v", res)
	}
	want := append(append([]string(nil), Commands...), "/export hide-sensitive")
	if got := rec.commands(); strings.Join(got, "|") != strings.Join(want, "|") || srv.Connections() != 1 {
		t.Fatalf("команды: %q, соединений %d", got, srv.Connections())
	}
}

// Версия 7 отвергла hide-sensitive («expected end of command») — пробуется простой /export; для версии 6 — нет.
func TestExportFallbackOnlyForV7(t *testing.T) {
	out := okOutputs()
	out["/export hide-sensitive"] = sshxtest.Reply{Stdout: []byte("expected end of command (line 1 column 22)\n")}
	out["/export"] = sshxtest.Reply{Stdout: []byte(sampleExport)}
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, out)})
	res, err := newClient(srv, nil).Export(context.Background(), target(srv))
	if err != nil || res.Text != sampleExport {
		t.Fatalf("v7: %v %q", err, res.Text)
	}

	out6 := okOutputs()
	out6[CmdResource] = sshxtest.Reply{Stdout: []byte("uptime: 1d\nversion: 6.49.10 (long-term)\nboard-name: hAP\n")}
	out6["/export hide-sensitive"] = sshxtest.Reply{Stdout: []byte("expected end of command (line 1 column 22)\n")}
	out6["/export"] = sshxtest.Reply{Stdout: []byte("# secrets would be here\n")}
	rec6 := &recorder{}
	srv6 := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec6, out6)})
	_, err = newClient(srv6, nil).Export(context.Background(), target(srv6))
	wantCode(t, err, CodeCommandFailed)
	for _, c := range rec6.commands() {
		if c == "/export" {
			t.Fatal("в RouterOS 6 простой /export не должен отправляться")
		}
	}
}

func TestExportTooLarge(t *testing.T) {
	out := okOutputs()
	out["/export hide-sensitive"] = sshxtest.Reply{Stdout: []byte(strings.Repeat("/ip address add address=192.0.2.1/24\n", 100))}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(&recorder{}, out)})
	res, err := newClient(srv, func(c *Config) { c.ExportMaxBytes = 500 }).Export(context.Background(), target(srv))
	wantCode(t, err, CodeOutputTooLarge)
	if !res.Authenticated || res.Info.Version == "" {
		t.Fatalf("вход и сведения прошли: %+v", res.Result)
	}
}

func TestLogLastLinesAndTopic(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "12:00:%02d system,info line-%d\x1b[0m\r\n", i, i)
	}
	out := okOutputs()
	out[`/log print without-paging where topics~"system"`] = sshxtest.Reply{Stdout: []byte(b.String())}
	rec := &recorder{}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, out)})
	req, err := domain.NewLogRequest(5, "system")
	if err != nil {
		t.Fatal(err)
	}
	res, err := newClient(srv, nil).Log(context.Background(), target(srv), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) != 5 || res.Lines[0] != "12:00:26 system,info line-26" || res.Lines[4] != "12:00:30 system,info line-30" {
		t.Fatalf("строки: %q", res.Lines)
	}
}

func TestLogRequestValidation(t *testing.T) {
	for _, tc := range []struct {
		lines int
		topic string
		ok    bool
	}{{0, "", true}, {1, "system", true}, {1000, "", true}, {1001, "", false}, {-1, "", false}, {5, `system" ; /x`, false}, {5, "unknown", false}} {
		_, err := domain.NewLogRequest(tc.lines, tc.topic)
		if (err == nil) != tc.ok {
			t.Errorf("lines=%d topic=%q: err=%v", tc.lines, tc.topic, err)
		}
	}
}
