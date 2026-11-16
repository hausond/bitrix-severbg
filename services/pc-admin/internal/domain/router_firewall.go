package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// Firewall (шаг 10.20): правила filter и записи address-list. Панель меняет только свои правила (метка pcadmin:<8 hex>);
// записи адресного списка опознаются парой «список + адрес» — внутренние номера объектов RouterOS не нужны.

// Цепочки и действия filter.
const (
	FilterChainInput   = "input"
	FilterChainForward = "forward"
	FilterChainOutput  = "output"

	FilterAccept = "accept"
	FilterDrop   = "drop"
	FilterReject = "reject"

	// FilterTop / FilterBottom — куда ставить новое правило: в начало цепочки (place-before=0) или в конец (по умолчанию).
	FilterTop    = "top"
	FilterBottom = "bottom"
)

// FilterRuleRequest — действие над правилом firewall filter.
type FilterRuleRequest struct {
	Action    string // add | enable | disable | delete
	RuleLabel string // метка правила (для всех действий, кроме add)

	// Параметры правила (только для add).
	Chain        string
	RuleAction   string
	Protocol     string // "" (любой), tcp, udp или icmp
	SrcAddress   string // IPv4 или CIDR
	DstAddress   string
	SrcPort      string // порт или диапазон; только для tcp/udp
	DstPort      string
	InInterface  string
	OutInterface string
	Place        string // top | bottom

	DryRun bool
}

// Validate проверяет и нормализует запрос.
func (r FilterRuleRequest) Validate() (FilterRuleRequest, error) {
	if r.Action != FilterActionAdd {
		if err := CheckNATLabel("label", r.RuleLabel); err != nil {
			return r, err
		}
		if r.Chain != "" || r.RuleAction != "" || r.Protocol != "" || r.SrcAddress != "" || r.DstAddress != "" ||
			r.SrcPort != "" || r.DstPort != "" || r.InInterface != "" || r.OutInterface != "" || r.Place != "" {
			return r, &FieldError{Field: "action", Reason: "параметры правила задаются только для add"}
		}
		switch r.Action {
		case FilterActionEnable, FilterActionDisable, FilterActionDelete:
			return r, nil
		}
		return r, &FieldError{Field: "action", Reason: "ожидается add, enable, disable или delete"}
	}
	if r.RuleLabel != "" {
		return r, &FieldError{Field: "label", Reason: "не задаётся для add"}
	}
	switch r.Chain {
	case FilterChainInput, FilterChainForward, FilterChainOutput:
	default:
		return r, &FieldError{Field: "chain", Reason: "ожидается input, forward или output"}
	}
	switch r.RuleAction {
	case FilterAccept, FilterDrop, FilterReject:
	default:
		return r, &FieldError{Field: "rule_action", Reason: "ожидается accept, drop или reject"}
	}
	switch r.Protocol {
	case "", "tcp", "udp", "icmp":
	default:
		return r, &FieldError{Field: "protocol", Reason: "ожидается tcp, udp, icmp или пусто"}
	}
	if (r.SrcPort != "" || r.DstPort != "") && r.Protocol != "tcp" && r.Protocol != "udp" {
		return r, &FieldError{Field: "protocol", Reason: "порты задаются только для tcp или udp"}
	}
	for _, p := range []struct {
		field string
		dst   *string
	}{{"src_port", &r.SrcPort}, {"dst_port", &r.DstPort}} {
		if *p.dst == "" {
			continue
		}
		from, to, err := ParsePortRange(p.field, *p.dst)
		if err != nil {
			return r, err
		}
		*p.dst = portRangeString(from, to)
	}
	for _, p := range []struct {
		field string
		dst   *string
	}{{"src_address", &r.SrcAddress}, {"dst_address", &r.DstAddress}} {
		if *p.dst == "" {
			continue
		}
		prefix, err := parseIPv4Prefix(*p.dst)
		if err != nil {
			return r, &FieldError{Field: p.field, Reason: "ожидается IPv4-адрес или подсеть (192.168.0.0/24)"}
		}
		*p.dst = prefix
	}
	for _, p := range []struct {
		field string
		dst   *string
	}{{"in_interface", &r.InInterface}, {"out_interface", &r.OutInterface}} {
		if *p.dst != "" && !routerNameRe.MatchString(*p.dst) {
			return r, &FieldError{Field: p.field, Reason: "ожидается имя интерфейса: латинские буквы, цифры, «.», «_», «-», до 32 символов"}
		}
	}
	switch r.Place {
	case "":
		r.Place = FilterBottom
	case FilterTop, FilterBottom:
	default:
		return r, &FieldError{Field: "place", Reason: "ожидается top или bottom"}
	}
	return r, nil
}

// Label — метка правила: «pcadmin:» и 8 шестнадцатеричных знаков от параметров. Куда правило поставлено (top/bottom),
// в метку не входит: одинаковые параметры дают одну метку.
func (r FilterRuleRequest) Label() string {
	parts := []string{"filter", r.Chain, r.RuleAction, r.Protocol, r.SrcAddress, r.DstAddress, r.SrcPort, r.DstPort,
		r.InInterface, r.OutInterface}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return NATLabelPrefix + hex.EncodeToString(sum[:4])
}

// parseIPv4Prefix — «192.168.1.1» → «192.168.1.1/32», «192.168.0.0/24» → как есть (сеть нормализуется).
func parseIPv4Prefix(s string) (string, error) {
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() {
			return "", fmt.Errorf("адрес")
		}
		return a.String() + "/32", nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() {
		return "", fmt.Errorf("подсеть")
	}
	return p.Masked().String(), nil
}

// portRangeString — «8080» для одного порта, «8000-8010» для диапазона.
func portRangeString(from, to int) string {
	if from == to {
		return fmt.Sprintf("%d", from)
	}
	return fmt.Sprintf("%d-%d", from, to)
}

// FilterRule — своё правило filter (список для выбора действия в панели).
type FilterRule struct {
	Label        string
	Chain        string
	Action       string
	Protocol     string
	SrcAddress   string
	DstAddress   string
	SrcPort      string
	DstPort      string
	InInterface  string
	OutInterface string
	Disabled     bool
}

// AddrEntryRequest — действие над записью address-list.
type AddrEntryRequest struct {
	Action  string // add | delete
	List    string // имя списка
	Address string // IPv4 или CIDR
	DryRun  bool
}

// Validate проверяет запрос записи адресного списка.
func (r AddrEntryRequest) Validate() (AddrEntryRequest, error) {
	if !routerNameRe.MatchString(r.List) {
		return r, &FieldError{Field: "list", Reason: "ожидается имя списка: латинские буквы, цифры, «.», «_», «-», до 32 символов"}
	}
	prefix, err := parseIPv4Prefix(r.Address)
	if err != nil {
		return r, &FieldError{Field: "address", Reason: "ожидается IPv4-адрес или подсеть (192.168.0.0/24)"}
	}
	r.Address = prefix
	switch r.Action {
	case AddrListAdd, AddrListDelete:
		return r, nil
	}
	return r, &FieldError{Field: "action", Reason: "ожидается add или delete"}
}

// AddrEntry — запись адресного списка.
type AddrEntry struct {
	List     string
	Address  string
	Disabled bool
}

// Действия filter и address-list (значения поля action).
const (
	FilterActionAdd     = "add"
	FilterActionEnable  = "enable"
	FilterActionDisable = "disable"
	FilterActionDelete  = "delete"

	AddrListAdd    = "add"
	AddrListDelete = "delete"
)

// Действия аудита firewall (шаг 10.20). В записи — id роутера и итог, без адресов, портов и комментариев.
const (
	ActionRouterFilterRule  = "router_filter_rule"
	ActionRouterFilterList  = "router_filter_list"
	ActionRouterAddressList = "router_address_list"
)

// Операции идемпотентности записи в firewall.
const (
	OpRouterFilterRule  = "router_filter_rule"
	OpRouterAddressList = "router_address_list"
)

// ValidAddrList проверяет имя адресного списка.
func ValidAddrList(s string) bool { return routerNameRe.MatchString(s) }

// sortAddrEntries — устойчивый порядок: сначала по адресу, затем по списку (для тестов и ответа).
func sortAddrEntries(in []AddrEntry) {
	sort.Slice(in, func(i, j int) bool {
		if in[i].List != in[j].List {
			return in[i].List < in[j].List
		}
		return in[i].Address < in[j].Address
	})
}
