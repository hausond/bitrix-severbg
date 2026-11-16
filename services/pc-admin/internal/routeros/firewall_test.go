package routeros

import (
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func filterReq() domain.FilterRuleRequest {
	r, _ := domain.FilterRuleRequest{Action: domain.FilterActionAdd, Chain: domain.FilterChainInput,
		RuleAction: domain.FilterAccept, Protocol: "tcp", DstPort: "8080"}.Validate()
	return r
}

func filterLine(label string, disabled bool) string {
	state := "disabled=no"
	if disabled {
		state = "disabled=yes"
	}
	return "0 chain=input action=accept protocol=tcp dst-port=8080 " + state + " comment=" + label + "\n"
}

func TestFilterAdd(t *testing.T) {
	req := filterReq()
	label := req.Label()
	f := newFake(t).on(filterByLabelCmd(label), "", filterLine(label, false))
	out, err := doFilterRule(f, req)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites(filterAddCmd(req))

	// Уже есть такое же правило.
	f = newFake(t).on(filterByLabelCmd(label), filterLine(label, false))
	if out, err = doFilterRule(f, req); err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Метка есть, но правило другое.
	other := strings.Replace(filterLine(label, false), "dst-port=8080", "dst-port=8081", 1)
	f = newFake(t).on(filterByLabelCmd(label), other)
	if _, err = doFilterRule(f, req); err == nil {
		t.Fatal("ожидался отказ конфликта")
	}
}

func TestFilterActionsByLabel(t *testing.T) {
	req := filterReq()
	label := req.Label()
	on, off := filterLine(label, false), filterLine(label, true)
	f := newFake(t).on(filterByLabelCmd(label), on, off)
	if out, err := doFilterRule(f, domain.FilterRuleRequest{Action: domain.FilterActionDisable, RuleLabel: label}); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("disable: %+v %v", out, err)
	}
	f.wantWrites(filterVerbCmd("disable", label))

	f = newFake(t).on(filterByLabelCmd(label), off, on)
	if out, err := doFilterRule(f, domain.FilterRuleRequest{Action: domain.FilterActionEnable, RuleLabel: label}); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("enable: %+v %v", out, err)
	}
	f.wantWrites(filterVerbCmd("enable", label))

	f = newFake(t).on(filterByLabelCmd(label), on, "")
	if out, err := doFilterRule(f, domain.FilterRuleRequest{Action: domain.FilterActionDelete, RuleLabel: label}); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("delete: %+v %v", out, err)
	}
	f.wantWrites(filterVerbCmd("remove", label))

	// Нет правила: delete — уже выполнено, enable — отказ.
	f = newFake(t).on(filterByLabelCmd(label), "")
	if out, err := doFilterRule(f, domain.FilterRuleRequest{Action: domain.FilterActionDelete, RuleLabel: label}); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("delete нет: %+v %v", out, err)
	}
	f = newFake(t).on(filterByLabelCmd(label), "")
	if _, err := doFilterRule(f, domain.FilterRuleRequest{Action: domain.FilterActionEnable, RuleLabel: label}); err == nil {
		t.Fatal("ожидался отказ «не найдено»")
	}
}

func TestFilterAddPlaceTop(t *testing.T) {
	req := filterReq()
	req.Place = domain.FilterTop
	if !strings.Contains(filterAddCmd(req), " place-before=0") {
		t.Fatalf("нет place-before: %s", filterAddCmd(req))
	}
	req.Place = domain.FilterBottom
	if strings.Contains(filterAddCmd(req), "place-before") {
		t.Fatalf("лишний place-before: %s", filterAddCmd(req))
	}
}

func TestAddrEntry(t *testing.T) {
	add, _ := domain.AddrEntryRequest{Action: domain.AddrListAdd, List: "blocklist", Address: "192.0.2.10"}.Validate()
	f := newFake(t).on(addrListCmd("blocklist"), "", "0 list=blocklist address=192.0.2.10 disabled=no\n")
	if out, err := doAddrEntry(f, add); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("add: %+v %v", out, err)
	}
	f.wantWrites(addrAddCmd(add))

	// Уже есть (в том числе запись без /32).
	f = newFake(t).on(addrListCmd("blocklist"), "0 list=blocklist address=192.0.2.10 disabled=no\n")
	if out, err := doAddrEntry(f, add); err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Удаление.
	del, _ := domain.AddrEntryRequest{Action: domain.AddrListDelete, List: "blocklist", Address: "192.0.2.10"}.Validate()
	f = newFake(t).on(addrListCmd("blocklist"), "0 list=blocklist address=192.0.2.10 disabled=no\n", "")
	if out, err := doAddrEntry(f, del); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("delete: %+v %v", out, err)
	}
	f.wantWrites(addrRemoveCmd("blocklist", "192.0.2.10"))
	// Удалять нечего.
	f = newFake(t).on(addrListCmd("blocklist"), "")
	if out, err := doAddrEntry(f, del); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("delete нет: %+v %v", out, err)
	}
}
