package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// MaxFirewallRules — предел правил брандмауэра на машину; остальное отбрасывается (Truncated).
const MaxFirewallRules = 5000

// ErrBadFirewall — ответ firewall_rules не разобран или не прошёл проверку.
var ErrBadFirewall = errors.New("ответ firewall_rules не разобран")

// Значения полей правила и профиля.
const (
	DirInbound  = "inbound"
	DirOutbound = "outbound"
	FwAllow     = "allow"
	FwBlock     = "block"
	FwNotSet    = "not_configured"
)

// FirewallProfile — профиль брандмауэра Windows.
type FirewallProfile struct {
	// Profile — domain, private или public.
	Profile         string
	Enabled         bool
	DefaultInbound  string
	DefaultOutbound string
}

// FirewallRule — правило. Программа — только имя файла без пути. Пустая строка — не задано.
type FirewallRule struct {
	Name        string
	DisplayName string
	Direction   string
	Action      string
	Enabled     bool
	// Profile — «any» или список через запятую из domain, private, public.
	Profile     string
	Protocol    string
	LocalPorts  string
	RemotePorts string
	Program     string
	Group       string
}

// FirewallSnapshot — разобранный снимок брандмауэра одной машины.
type FirewallSnapshot struct {
	Profiles  []FirewallProfile
	Rules     []FirewallRule
	Truncated bool
}

type rawFirewall struct {
	Profiles []struct {
		Profile         string `json:"profile"`
		Enabled         any    `json:"enabled"`
		DefaultInbound  string `json:"default_inbound"`
		DefaultOutbound string `json:"default_outbound"`
	} `json:"profiles"`
	Rules []struct {
		Name        string      `json:"name"`
		DisplayName string      `json:"display_name"`
		Direction   string      `json:"direction"`
		Action      string      `json:"action"`
		Enabled     any         `json:"enabled"`
		Profile     string      `json:"profile"`
		Protocol    string      `json:"protocol"`
		LocalPorts  flexStrings `json:"local_ports"`
		RemotePorts flexStrings `json:"remote_ports"`
		Program     string      `json:"program"`
		Group       string      `json:"group"`
	} `json:"rules"`
}

// ParseFirewallRules разбирает вывод firewall_rules: JSON в одной строке. Правила без имени,
// с непонятным направлением или действием и дубли имени пропускаются; текст чистится от
// управляющих символов; программа сводится к имени файла. Профилей не больше трёх. Больше
// MaxFirewallRules правил — лишние отбрасываются, Truncated = true. Текст ошибки не содержит
// кусков вывода машины.
func ParseFirewallRules(out []byte) (FirewallSnapshot, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return FirewallSnapshot{}, fmt.Errorf("%w: пустой вывод", ErrBadFirewall)
	}
	var raw rawFirewall
	if err := json.Unmarshal(line, &raw); err != nil {
		return FirewallSnapshot{}, fmt.Errorf("%w: не JSON", ErrBadFirewall)
	}
	if raw.Rules == nil {
		return FirewallSnapshot{}, fmt.Errorf("%w: нет списка правил", ErrBadFirewall)
	}
	var snap FirewallSnapshot
	seenProfile := map[string]bool{}
	for _, p := range raw.Profiles {
		name := strings.ToLower(strings.TrimSpace(p.Profile))
		if (name != "domain" && name != "private" && name != "public") || seenProfile[name] {
			continue
		}
		seenProfile[name] = true
		snap.Profiles = append(snap.Profiles, FirewallProfile{Profile: name, Enabled: truthy(p.Enabled),
			DefaultInbound: fwDefault(p.DefaultInbound), DefaultOutbound: fwDefault(p.DefaultOutbound)})
	}
	sort.Slice(snap.Profiles, func(i, j int) bool {
		return profileOrder(snap.Profiles[i].Profile) < profileOrder(snap.Profiles[j].Profile)
	})

	seen := make(map[string]struct{}, len(raw.Rules))
	rules := make([]FirewallRule, 0, len(raw.Rules))
	for _, r := range raw.Rules {
		name := cleanText(r.Name)
		dir := strings.ToLower(strings.TrimSpace(r.Direction))
		act := strings.ToLower(strings.TrimSpace(r.Action))
		if name == "" || (dir != DirInbound && dir != DirOutbound) || (act != FwAllow && act != FwBlock) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		rules = append(rules, FirewallRule{
			Name: name, DisplayName: cleanText(r.DisplayName), Direction: dir, Action: act, Enabled: truthy(r.Enabled),
			Profile: normalizeProfiles(r.Profile), Protocol: normalizeProtocol(r.Protocol),
			LocalPorts: joinPorts(r.LocalPorts), RemotePorts: joinPorts(r.RemotePorts),
			Program: programName(r.Program), Group: cleanText(r.Group),
		})
	}
	SortFirewallRules(rules)
	snap.Rules = rules
	if len(rules) > MaxFirewallRules {
		snap.Rules, snap.Truncated = rules[:MaxFirewallRules], true
	}
	return snap, nil
}

// truthy принимает булево значение, а также «True», «true», «1» и число 1: PowerShell печатает перечисление строкой.
func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1"
	case float64:
		return x == 1
	}
	return false
}

func fwDefault(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "allow":
		return FwAllow
	case "block":
		return FwBlock
	}
	return FwNotSet
}

func profileOrder(p string) int {
	switch p {
	case "domain":
		return 0
	case "private":
		return 1
	}
	return 2
}

// normalizeProfiles сводит «Domain, Private», «Any», «All» к «any» или упорядоченному списку.
func normalizeProfiles(s string) string {
	has := map[string]bool{}
	for _, t := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		switch t {
		case "any", "all":
			return "any"
		case "domain", "private", "public":
			has[t] = true
		}
	}
	if len(has) == 0 || len(has) == 3 {
		return "any"
	}
	var out []string
	for _, p := range []string{"domain", "private", "public"} {
		if has[p] {
			out = append(out, p)
		}
	}
	return strings.Join(out, ",")
}

func normalizeProtocol(s string) string {
	s = strings.ToLower(cleanText(s))
	if len([]rune(s)) > 30 {
		s = string([]rune(s)[:30])
	}
	if s == "" {
		return "any"
	}
	return s
}

func joinPorts(f flexStrings) string {
	parts := make([]string, 0, len(f))
	for _, p := range f {
		if p = cleanText(p); p != "" {
			parts = append(parts, p)
		}
	}
	s := strings.Join(parts, ",")
	if s == "" {
		return "any"
	}
	if r := []rune(s); len(r) > maxStatusText {
		s = string(r[:maxStatusText])
	}
	return s
}

// programName оставляет имя файла: всё до последнего «\» или «/» отбрасывается; «Any» — пусто.
func programName(s string) string {
	s = cleanText(s)
	if i := strings.LastIndexAny(s, `\/`); i >= 0 {
		s = s[i+1:]
	}
	if strings.EqualFold(s, "any") {
		return ""
	}
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100])
	}
	return s
}

// SortFirewallRules упорядочивает правила: название без учёта регистра, затем точное, затем имя.
func SortFirewallRules(items []FirewallRule) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if la, lb := strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName); la != lb {
			return la < lb
		}
		if a.DisplayName != b.DisplayName {
			return a.DisplayName < b.DisplayName
		}
		return a.Name < b.Name
	})
}

// FirewallFilter — фильтры списка правил; пустое поле — без фильтра.
type FirewallFilter struct {
	Direction string
	Action    string
	// Enabled nil — без фильтра.
	Enabled *bool
	// Query — подстрока в нижнем регистре (название, группа, программа).
	Query string
}

// MatchFirewall — правило подходит под фильтр.
func MatchFirewall(r FirewallRule, f FirewallFilter) bool {
	switch {
	case f.Direction != "" && r.Direction != f.Direction:
		return false
	case f.Action != "" && r.Action != f.Action:
		return false
	case f.Enabled != nil && r.Enabled != *f.Enabled:
		return false
	case f.Query == "":
		return true
	}
	for _, v := range []string{r.DisplayName, r.Name, r.Group, r.Program} {
		if strings.Contains(strings.ToLower(v), f.Query) {
			return true
		}
	}
	return false
}
