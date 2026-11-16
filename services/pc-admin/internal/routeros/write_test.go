package routeros

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// fakeRW — заглушка сеанса: ответы на чтение по точной команде (по очереди, последний повторяется), журнал записей.
type fakeRW struct {
	t        *testing.T
	reads    map[string][]string
	readErr  map[string]error
	writeOut map[string]string
	writeErr map[string]error
	writes   []string
	order    []string // «R:cmd», «W:cmd», «S» в порядке выполнения
	snaps    int
	snapErr  error
	info     Info
}

func newFake(t *testing.T) *fakeRW {
	return &fakeRW{t: t, reads: map[string][]string{}, readErr: map[string]error{}, writeOut: map[string]string{},
		writeErr: map[string]error{}, info: Info{Version: "7.14.3 (stable)"}}
}

func (f *fakeRW) on(cmd string, outs ...string) *fakeRW { f.reads[cmd] = outs; return f }

func (f *fakeRW) Read(cmd string) (string, error) {
	f.order = append(f.order, "R:"+cmd)
	if err, ok := f.readErr[cmd]; ok {
		return "", err
	}
	outs, ok := f.reads[cmd]
	if !ok {
		f.t.Fatalf("неожиданная команда чтения: %s", cmd)
	}
	out := outs[0]
	if len(outs) > 1 {
		f.reads[cmd] = outs[1:]
	}
	return out, nil
}

func (f *fakeRW) Write(cmd string, expectID bool) (string, error) {
	f.order = append(f.order, "W:"+cmd)
	f.writes = append(f.writes, cmd)
	if err, ok := f.writeErr[cmd]; ok {
		return "", err
	}
	return f.writeOut[cmd], nil
}

func (f *fakeRW) Snapshot() error { f.snaps++; f.order = append(f.order, "S"); return f.snapErr }
func (f *fakeRW) Info() Info      { return f.info }

func (f *fakeRW) wantWrites(want ...string) {
	f.t.Helper()
	if strings.Join(f.writes, "\n") != strings.Join(want, "\n") {
		f.t.Fatalf("записи:\n%s\nожидалось:\n%s", strings.Join(f.writes, "\n"), strings.Join(want, "\n"))
	}
}

func wantRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var wr *domain.WriteRefusal
	if !errors.As(err, &wr) || wr.Code != code {
		t.Fatalf("ошибка = %v; ожидался отказ %s", err, code)
	}
}

const (
	leaseMAC     = "AA:BB:CC:00:00:01"
	leaseAddr    = "192.0.2.10"
	lease1Dyn    = "0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 server=dhcp1 dynamic=yes disabled=no\n"
	lease1Static = "0 address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 server=dhcp1 dynamic=no disabled=no\n"
	lease1Off    = "0 X address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 server=dhcp1 dynamic=no disabled=yes\n"
)

// leaseSel — запрос, который задаёт аренду парой «адрес + MAC» (так теперь приходят все действия, кроме add).
func leaseSel(action string) domain.DHCPLeaseRequest {
	return domain.DHCPLeaseRequest{Action: action, Address: leaseAddr, MAC: leaseMAC}
}

func TestLeaseMakeStatic(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn, lease1Static)
	out, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	cmd := "/ip dhcp-server lease make-static numbers=[find where mac-address=AA:BB:CC:00:00:01 address=192.0.2.10]"
	f.wantWrites(cmd)
	// Снимок «до» — после проверки и до записи.
	want := []string{"R:" + leaseByMACCmd(leaseMAC), "S", "W:" + cmd, "R:" + leaseByMACCmd(leaseMAC)}
	if strings.Join(f.order, "|") != strings.Join(want, "|") {
		t.Fatalf("порядок: %v", f.order)
	}
}

func TestLeaseMakeStaticAlreadyAndNotFound(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Static)
	out, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	if err != nil || out.Status != domain.WriteAlreadyApplied || f.snaps != 0 || len(f.writes) != 0 {
		t.Fatalf("итог %+v, ошибка %v, снимков %d, записей %d", out, err, f.snaps, len(f.writes))
	}
	// Аренды с таким MAC нет вовсе.
	f = newFake(t).on(leaseByMACCmd("AA:BB:CC:00:00:09"), "")
	_, err = doDHCPLease(f, domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: "192.0.2.11", MAC: "AA:BB:CC:00:00:09"})
	wantRefusal(t, err, domain.RefuseNotFound)
	// MAC есть, но с другим адресом — это другая аренда.
	f = newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn)
	_, err = doDHCPLease(f, domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: "192.0.2.99", MAC: leaseMAC})
	wantRefusal(t, err, domain.RefuseNotFound)
}

// Несколько аренд с тем же адресом и MAC — непонятно, какую менять: отказ, записи нет.
func TestLeaseAmbiguousSelector(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Static+lease1Static)
	_, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	wantRefusal(t, err, domain.RefuseConflict)
	if len(f.writes) != 0 {
		t.Fatalf("запись при неоднозначной аренде: %v", f.writes)
	}
}

func TestLeaseDryRunWritesNothing(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn)
	out, err := doDHCPLease(f, domain.DHCPLeaseRequest{Action: domain.LeaseMakeStatic, Address: leaseAddr, MAC: leaseMAC, DryRun: true})
	if err != nil || out.Status != domain.WriteDryRun || f.snaps != 0 || len(f.writes) != 0 {
		t.Fatalf("итог %+v, ошибка %v, снимков %d, записей %d", out, err, f.snaps, len(f.writes))
	}
}

func TestLeaseDisableEnableDelete(t *testing.T) {
	sel := "[find where mac-address=AA:BB:CC:00:00:01 address=192.0.2.10]"
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Static, lease1Off)
	out, err := doDHCPLease(f, leaseSel(domain.LeaseDisable))
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("disable: %+v %v", out, err)
	}
	f.wantWrites("/ip dhcp-server lease disable numbers=" + sel)

	f = newFake(t).on(leaseByMACCmd(leaseMAC), lease1Off, lease1Static)
	if out, err = doDHCPLease(f, leaseSel(domain.LeaseEnable)); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("enable: %+v %v", out, err)
	}
	f.wantWrites("/ip dhcp-server lease enable numbers=" + sel)

	f = newFake(t).on(leaseByMACCmd(leaseMAC), lease1Off) // уже выключена
	if out, err = doDHCPLease(f, leaseSel(domain.LeaseDisable)); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("disable повторно: %+v %v", out, err)
	}

	f = newFake(t).on(leaseByMACCmd(leaseMAC), lease1Static, "")
	if out, err = doDHCPLease(f, leaseSel(domain.LeaseDelete)); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("delete: %+v %v", out, err)
	}
	f.wantWrites("/ip dhcp-server lease remove numbers=" + sel)

	f = newFake(t).on(leaseByMACCmd(leaseMAC), "") // уже нет
	if out, err = doDHCPLease(f, leaseSel(domain.LeaseDelete)); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("delete повторно: %+v %v", out, err)
	}
}

func TestLeaseAdd(t *testing.T) {
	req := domain.DHCPLeaseRequest{Action: domain.LeaseAdd, Address: "192.0.2.50", MAC: "AA:BB:CC:00:00:50", Server: "dhcp1"}
	created := "0 address=192.0.2.50 mac-address=AA:BB:CC:00:00:50 server=dhcp1 dynamic=no disabled=no\n"
	f := newFake(t).on(dhcpServerCmd("dhcp1"), "0 name=dhcp1\n").on(leaseByAddrCmd("192.0.2.50"), "", created).on(leaseByMACCmd("AA:BB:CC:00:00:50"), "")
	f.writeOut["/ip dhcp-server lease add address=192.0.2.50 mac-address=AA:BB:CC:00:00:50 server=dhcp1"] = "*2F"
	out, err := doDHCPLease(f, req)
	if err != nil || out.Status != domain.WriteApplied || out.ObjectID != "*2F" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites("/ip dhcp-server lease add address=192.0.2.50 mac-address=AA:BB:CC:00:00:50 server=dhcp1")

	// Та же аренда уже есть — ничего не делаем.
	f = newFake(t).on(dhcpServerCmd("dhcp1"), "0 name=dhcp1\n").on(leaseByAddrCmd("192.0.2.50"), created).on(leaseByMACCmd("AA:BB:CC:00:00:50"), created)
	if out, err = doDHCPLease(f, req); err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Адрес занят другим MAC.
	other := "0 address=192.0.2.50 mac-address=AA:BB:CC:00:00:99 server=dhcp1 dynamic=no disabled=no\n"
	f = newFake(t).on(dhcpServerCmd("dhcp1"), "0 name=dhcp1\n").on(leaseByAddrCmd("192.0.2.50"), other).on(leaseByMACCmd("AA:BB:CC:00:00:50"), "")
	_, err = doDHCPLease(f, req)
	wantRefusal(t, err, domain.RefuseConflict)
	// Динамическая аренда с теми же адресом и MAC — конфликт (нужен make-static).
	dyn := strings.Replace(created, "dynamic=no", "dynamic=yes", 1)
	f = newFake(t).on(dhcpServerCmd("dhcp1"), "0 name=dhcp1\n").on(leaseByAddrCmd("192.0.2.50"), dyn).on(leaseByMACCmd("AA:BB:CC:00:00:50"), dyn)
	_, err = doDHCPLease(f, req)
	wantRefusal(t, err, domain.RefuseConflict)
	// Нет такого DHCP-сервера.
	f = newFake(t).on(dhcpServerCmd("dhcp1"), "")
	_, err = doDHCPLease(f, req)
	wantRefusal(t, err, domain.RefuseNotFound)
}

func TestWriteFailureAndUnknownOutcome(t *testing.T) {
	cmd := "/ip dhcp-server lease make-static numbers=[find where mac-address=AA:BB:CC:00:00:01 address=192.0.2.10]"
	// Роутер отверг команду: проверки результата нет, ошибка — отказ команды.
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn)
	f.writeErr[cmd] = &Error{Code: CodeCommandFailed}
	_, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	wantCode(t, err, CodeCommandFailed)
	for _, o := range f.order {
		if strings.HasPrefix(o, "R:") && o != "R:"+leaseByMACCmd(leaseMAC) {
			t.Fatalf("после отказа выполнялась проверка: %v", f.order)
		}
	}
	// Обрыв после отправки: исход неизвестен, проверки результата нет.
	f = newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn)
	f.writeErr[cmd] = &UnknownOutcomeError{Err: errors.New("обрыв")}
	_, err = doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	var u *UnknownOutcomeError
	if !errors.As(err, &u) {
		t.Fatalf("ошибка = %v; ожидался UnknownOutcomeError", err)
	}
}

func TestSnapshotFailureBlocksWrite(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn)
	f.snapErr = &SnapshotError{Err: errors.New("нет места")}
	_, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	var se *SnapshotError
	if !errors.As(err, &se) || len(f.writes) != 0 {
		t.Fatalf("ошибка = %v, записей %d", err, len(f.writes))
	}
}

func TestVerifyFailure(t *testing.T) {
	f := newFake(t).on(leaseByMACCmd(leaseMAC), lease1Dyn, lease1Dyn) // осталась динамической
	_, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	var ve *VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("ошибка = %v; ожидался VerifyError", err)
	}
}

// ---- NAT ----

func natReq() domain.NATForwardRequest {
	return domain.NATForwardRequest{Action: domain.NATAdd, Protocol: "tcp", DstPortFrom: 8080, DstPortTo: 8080,
		ToAddress: "192.168.1.10", ToPort: 80, InInterface: "ether1"}
}

// natLine — строка правила ровно в тех колонках, которые запрашивает natProps: без «.id» (он в proplist не запрашивается,
// RouterOS 7.14+ его там не принимает).
func natLine(label, extra string) string {
	return "0 chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.168.1.10 to-ports=80 in-interface=ether1 disabled=no comment=" + label + extra + "\n"
}

func TestNATLabelDeterministic(t *testing.T) {
	a, b := natReq(), natReq()
	if a.Label() != b.Label() || !strings.HasPrefix(a.Label(), "pcadmin:") || len(a.Label()) != len("pcadmin:")+8 {
		t.Fatalf("метка %q", a.Label())
	}
	b.ToPort = 81
	if a.Label() == b.Label() {
		t.Fatal("разные параметры дали одну метку")
	}
}

func TestNATAdd(t *testing.T) {
	req := natReq()
	label := req.Label()
	f := newFake(t).on(ifaceCmd("ether1"), "0 name=ether1\n").on(natByLabelCmd(label), "", natLine(label, ""))
	f.writeOut["/ip firewall nat add chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.168.1.10 to-ports=80 in-interface=ether1 comment="+label] = "*5"
	out, err := doNATForward(f, req)
	if err != nil || out.Status != domain.WriteApplied || out.ObjectID != "*5" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites("/ip firewall nat add chain=dstnat action=dst-nat protocol=tcp dst-port=8080 to-addresses=192.168.1.10 to-ports=80 in-interface=ether1 comment=" + label)

	// Повтор: правило с той же меткой уже есть.
	f = newFake(t).on(ifaceCmd("ether1"), "0 name=ether1\n").on(natByLabelCmd(label), natLine(label, ""))
	if out, err = doNATForward(f, req); err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 || f.snaps != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Метка есть, но правило другое.
	other := strings.Replace(natLine(label, ""), "to-ports=80", "to-ports=81", 1)
	f = newFake(t).on(ifaceCmd("ether1"), "0 name=ether1\n").on(natByLabelCmd(label), other)
	_, err = doNATForward(f, req)
	wantRefusal(t, err, domain.RefuseConflict)
	// Нет интерфейса.
	f = newFake(t).on(ifaceCmd("ether1"), "")
	_, err = doNATForward(f, req)
	wantRefusal(t, err, domain.RefuseNotFound)
}

func TestNATAddWithoutOptionalParts(t *testing.T) {
	req := domain.NATForwardRequest{Action: domain.NATAdd, Protocol: "udp", DstPortFrom: 5000, DstPortTo: 5010, ToAddress: "10.0.0.5"}
	label := req.Label()
	if got, want := natAddCmd(req), "/ip firewall nat add chain=dstnat action=dst-nat protocol=udp dst-port=5000-5010 to-addresses=10.0.0.5 comment="+label; got != want {
		t.Fatalf("команда:\n%s\nожидалась:\n%s", got, want)
	}
}

func TestNATLabelActions(t *testing.T) {
	req := natReq()
	label := req.Label()
	owned := natLine(label, "")
	off := strings.Replace(owned, "disabled=no", "disabled=yes", 1)
	// Disable по метке.
	f := newFake(t).on(natByLabelCmd(label), owned, off)
	out, err := doNATForward(f, domain.NATForwardRequest{Action: domain.NATDisable, RuleLabel: label})
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("disable: %+v %v", out, err)
	}
	f.wantWrites(`/ip firewall nat disable numbers=[find where comment="` + label + `"]`)
	// Enable по метке.
	f = newFake(t).on(natByLabelCmd(label), off, owned)
	if out, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATEnable, RuleLabel: label}); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("enable: %+v %v", out, err)
	}
	f.wantWrites(`/ip firewall nat enable numbers=[find where comment="` + label + `"]`)
	// Уже выключено — без записи.
	f = newFake(t).on(natByLabelCmd(label), off)
	if out, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATDisable, RuleLabel: label}); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("disable повторно: %+v %v", out, err)
	}
	// Правила с меткой нет: delete — уже выполнено, enable — отказ.
	f = newFake(t).on(natByLabelCmd(label), "")
	if out, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATDelete, RuleLabel: label}); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("delete нет: %+v %v", out, err)
	}
	f = newFake(t).on(natByLabelCmd(label), "")
	_, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATEnable, RuleLabel: label})
	wantRefusal(t, err, domain.RefuseNotFound)
	// Удаление своего правила.
	f = newFake(t).on(natByLabelCmd(label), owned, "")
	if out, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATDelete, RuleLabel: label}); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("delete: %+v %v", out, err)
	}
	f.wantWrites(`/ip firewall nat remove numbers=[find where comment="` + label + `"]`)
	// Несколько правил с одной меткой — непонятно, какое менять: отказ без записи.
	f = newFake(t).on(natByLabelCmd(label), owned+owned)
	_, err = doNATForward(f, domain.NATForwardRequest{Action: domain.NATDisable, RuleLabel: label})
	wantRefusal(t, err, domain.RefuseConflict)
	if len(f.writes) != 0 {
		t.Fatalf("запись при неоднозначной метке: %v", f.writes)
	}
}

// ---- Сервисы ----

func TestDisableServices(t *testing.T) {
	req := domain.DisableServicesRequest{Services: []string{"telnet", "ftp", "api"}}
	f := newFake(t).
		on(serviceGetCmd("telnet"), "0 name=telnet disabled=no\n", "0 X name=telnet disabled=yes\n").
		on(serviceGetCmd("ftp"), "1 X name=ftp disabled=yes\n").
		on(serviceGetCmd("api"), "", "")
	out, err := doDisableServices(f, req)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites("/ip service set telnet disabled=yes")
	if out.Items["telnet"] != domain.WriteApplied || out.Items["ftp"] != domain.WriteAlreadyApplied || out.Items["api"] != "absent" {
		t.Fatalf("элементы: %v", out.Items)
	}
	// Всё уже отключено.
	f = newFake(t).on(serviceGetCmd("telnet"), "0 X name=telnet disabled=yes\n")
	out, err = doDisableServices(f, domain.DisableServicesRequest{Services: []string{"telnet"}})
	if err != nil || out.Status != domain.WriteAlreadyApplied || f.snaps != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Проверка не подтвердила отключение.
	f = newFake(t).on(serviceGetCmd("www"), "0 name=www disabled=no\n")
	_, err = doDisableServices(f, domain.DisableServicesRequest{Services: []string{"www"}})
	var ve *VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("ошибка = %v; ожидался VerifyError", err)
	}
}

// ---- Безопасность команд ----

// Ни одна команда, собранная из проверенных запросов, не содержит служебных символов RouterOS (кроме комментария-метки
// без пробелов и кавычек в заданных шаблонах доступа).
func TestCommandsHaveNoShellMeta(t *testing.T) {
	reqs := []string{
		leaseByAddrCmd("192.0.2.1"), leaseByMACCmd("AA:BB:CC:00:00:01"), dhcpServerCmd("dhcp-1"),
		leaseAddCmd(domain.DHCPLeaseRequest{Address: "192.0.2.50", MAC: "AA:BB:CC:00:00:50", Server: "dhcp1"}),
		leaseVerbCmd("make-static", leaseAddr, leaseMAC), natAddCmd(natReq()), natByLabelCmd(natReq().Label()), NatOwnedListCmd,
		natVerbCmd("remove", natReq().Label()), ifaceCmd("ether1"), serviceGetCmd("telnet"), serviceDisableCmd("api-ssl"),
	}
	bad := regexpMeta()
	// «[find where …]» — штатная конструкция RouterOS (выбор объектов: leaseVerbCmd, leaseSetCommentCmd,
	// natVerbCmd): её скобки допустимы, значения внутри уже прошли валидаторы.
	findSel := regexp.MustCompile(`\[find where [^\]]*\]`)
	// Фильтр по метке сервиса: кавычки вокруг проверенной метки (pcadmin:<8 hex>) — часть шаблона.
	labelFilter := regexp.MustCompile(` where comment(~|=)"(\^pcadmin:|pcadmin:[0-9a-f]{8})"`)
	for _, c := range reqs {
		c = findSel.ReplaceAllString(c, "")
		c = labelFilter.ReplaceAllString(c, "")
		if bad.MatchString(c) {
			t.Errorf("служебный символ в команде: %s", c)
		}
	}
}

func regexpMeta() *regexp.Regexp { return regexp.MustCompile(`[;$\[\]{}\\"']`) }

// «.id» в proplist RouterOS 7.14+ не принимает («input does not match any value of value-name», проверено на живом
// роутере 2026-11-13). Аренда задаётся парой «адрес + MAC»; у NAT номер объекта остаётся только в фильтре where .id=…
// (проверяется отдельно, на живом).
func TestNoDotIDInProplist(t *testing.T) {
	cmds := []string{
		leaseByAddrCmd("192.0.2.1"), leaseByMACCmd("AA:BB:CC:00:00:01"),
		leaseCommentByMACCmd("AA:BB:CC:00:00:01"), dhcpServerCmd("dhcp-1"),
		natByLabelCmd(natReq().Label()), NatOwnedListCmd,
		ifaceCmd("ether1"), serviceGetCmd("telnet"),
	}
	for _, c := range cmds {
		i := strings.Index(c, "proplist=")
		if i < 0 {
			t.Errorf("команда чтения без proplist: %s", c)
			continue
		}
		cols := c[i+len("proplist="):]
		if j := strings.IndexAny(cols, " \t"); j >= 0 {
			cols = cols[:j]
		}
		for _, col := range strings.Split(cols, ",") {
			if col == ".id" {
				t.Errorf("«.id» в proplist: %s", c)
			}
		}
	}
}

// Номер объекта в выводе (старые версии, другой формат) не мешает: разбор не опирается на «.id».
func TestUnexpectedIDInRowIsIgnored(t *testing.T) {
	dyn := "0 .id=*1A address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 server=dhcp1 dynamic=yes disabled=no\n"
	static := strings.Replace(dyn, "dynamic=yes", "dynamic=no", 1)
	f := newFake(t).on(leaseByMACCmd(leaseMAC), dyn, static)
	out, err := doDHCPLease(f, leaseSel(domain.LeaseMakeStatic))
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
}

// ---- Название устройства (comment аренды) ----

const (
	clientMAC     = "AA:BB:CC:00:00:01"
	commentRow    = `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 comment="Кв. 15" dynamic=yes disabled=no` + "\n"
	commentRowNew = `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 comment="Кв. 16 Подъезд 2" dynamic=yes disabled=no` + "\n"
	noCommentRow  = `0 D address=192.0.2.10 mac-address=AA:BB:CC:00:00:01 dynamic=yes disabled=no` + "\n"
)

func TestClientCommentSetsCommentWithoutSnapshot(t *testing.T) {
	f := newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow, commentRowNew)
	out, err := doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "Кв. 16 Подъезд 2"})
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites(`/ip dhcp-server lease set numbers=[find where mac-address=AA:BB:CC:00:00:01] comment="Кв. 16 Подъезд 2"`)
	if f.snaps != 0 {
		t.Fatalf("снимок конфигурации не нужен: %d", f.snaps)
	}
}

func TestClientCommentAlreadyAppliedAndClear(t *testing.T) {
	f := newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow)
	out, err := doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "Кв. 15"})
	if err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 {
		t.Fatalf("то же название: %+v %v", out, err)
	}
	// Пустое название снимает комментарий.
	f = newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow, noCommentRow)
	out, err = doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC})
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("снятие: %+v %v", out, err)
	}
	f.wantWrites(`/ip dhcp-server lease set numbers=[find where mac-address=AA:BB:CC:00:00:01] comment=""`)
	// Снимать нечего.
	f = newFake(t).on(leaseCommentByMACCmd(clientMAC), noCommentRow)
	if out, err = doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC}); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("уже пусто: %+v %v", out, err)
	}
}

func TestClientCommentRefusalsAndDryRun(t *testing.T) {
	f := newFake(t).on(leaseCommentByMACCmd(clientMAC), "")
	_, err := doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "x"})
	wantRefusal(t, err, domain.RefuseNotFound)

	f = newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow+commentRowNew)
	_, err = doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "x"})
	wantRefusal(t, err, domain.RefuseConflict)

	f = newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow)
	out, err := doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "другое", DryRun: true})
	if err != nil || out.Status != domain.WriteDryRun || len(f.writes) != 0 {
		t.Fatalf("dry_run: %+v %v", out, err)
	}
}

func TestClientCommentVerifyFailsWhenValueDiffers(t *testing.T) {
	f := newFake(t).on(leaseCommentByMACCmd(clientMAC), commentRow, commentRow)
	_, err := doClientComment(f, domain.ClientCommentRequest{MAC: clientMAC, Comment: "Кв. 16 Подъезд 2"})
	var ve *VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("ожидалась ошибка проверки результата: %v", err)
	}
}
