package domain

import (
	"strings"
	"testing"
)

func TestFilterRuleValidate(t *testing.T) {
	good := []FilterRuleRequest{
		{Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, Protocol: "tcp",
			SrcAddress: "192.168.1.10", DstPort: "8080", InInterface: "ether1", Place: FilterTop},
		{Action: FilterActionAdd, Chain: FilterChainForward, RuleAction: FilterDrop,
			SrcAddress: "192.168.0.0/24", Place: FilterBottom},
		{Action: FilterActionAdd, Chain: FilterChainOutput, RuleAction: FilterReject, Protocol: "icmp"},
		{Action: FilterActionDisable, RuleLabel: "pcadmin:1a2b3c4d"},
	}
	for _, r := range good {
		if _, err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	out, _ := FilterRuleRequest{Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept,
		SrcAddress: "192.168.1.10"}.Validate()
	if out.SrcAddress != "192.168.1.10/32" || out.Place != FilterBottom {
		t.Errorf("нормализация: %+v", out)
	}
	bad := map[string]FilterRuleRequest{
		"без действия":         {Chain: FilterChainInput, RuleAction: FilterAccept},
		"неизвестное действие": {Action: "flush"},
		"add с меткой":         {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, RuleLabel: "pcadmin:1a2b3c4d"},
		"плохая цепочка":       {Action: FilterActionAdd, Chain: "prerouting", RuleAction: FilterAccept},
		"плохое действие":      {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: "log"},
		"плохой протокол":      {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, Protocol: "gre"},
		"порты без протокола":  {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, DstPort: "80"},
		"плохой порт":          {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, Protocol: "tcp", DstPort: "70000"},
		"плохой адрес":         {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, SrcAddress: "192.168.1.0/33"},
		"адрес IPv6":           {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, DstAddress: "fe80::1"},
		"плохой интерфейс":     {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, InInterface: "a b"},
		"плохое место":         {Action: FilterActionAdd, Chain: FilterChainInput, RuleAction: FilterAccept, Place: "middle"},
		"delete без метки":     {Action: FilterActionDelete},
		"метка не та":          {Action: FilterActionEnable, RuleLabel: "*1A"},
		"enable с параметрами": {Action: FilterActionEnable, RuleLabel: "pcadmin:1a2b3c4d", Chain: FilterChainInput},
	}
	for name, r := range bad {
		if _, err := r.Validate(); err == nil {
			t.Errorf("%s: запрос принят", name)
		}
	}
}

func TestFilterLabelDeterministic(t *testing.T) {
	a := FilterRuleRequest{Chain: FilterChainForward, RuleAction: FilterDrop, SrcAddress: "192.168.0.0/24"}
	b := a
	b.Place = FilterTop
	ib, _ := b.Validate()
	ia, _ := a.Validate()
	if ia.Label() != ib.Label() {
		t.Fatal("место в списке не должно влиять на метку")
	}
	if !strings.HasPrefix(ia.Label(), NATLabelPrefix) || len(ia.Label()) != len(NATLabelPrefix)+8 {
		t.Fatalf("вид метки: %q", ia.Label())
	}
	c := a
	c.DstAddress = "10.0.0.0/8"
	ic, _ := c.Validate()
	if ia.Label() == ic.Label() {
		t.Fatal("разные правила дали одну метку")
	}
}

func TestAddrEntryValidate(t *testing.T) {
	if _, err := (AddrEntryRequest{Action: AddrListAdd, List: "blocklist", Address: "192.0.2.10"}).Validate(); err != nil {
		t.Fatal(err)
	}
	out, _ := AddrEntryRequest{Action: AddrListDelete, List: "blocklist", Address: "192.0.2.0/24"}.Validate()
	if out.Address != "192.0.2.0/24" {
		t.Errorf("подсеть: %+v", out)
	}
	for name, r := range map[string]AddrEntryRequest{
		"без списка":      {Action: AddrListAdd, Address: "192.0.2.10"},
		"плохой список":   {Action: AddrListAdd, List: "a b", Address: "192.0.2.10"},
		"плохой адрес":    {Action: AddrListAdd, List: "blocklist", Address: "abc"},
		"IPv6":            {Action: AddrListAdd, List: "blocklist", Address: "fe80::1"},
		"плохое действие": {Action: "enable", List: "blocklist", Address: "192.0.2.10"},
	} {
		if _, err := r.Validate(); err == nil {
			t.Errorf("%s: запрос принят", name)
		}
	}
}
