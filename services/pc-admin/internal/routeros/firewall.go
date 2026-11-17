package routeros

import (
	"context"
	"strings"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// ---- Firewall filter (шаг 10.20) ----

// filterProps — колонки правила без «.id» (RouterOS 7.14+ его в proplist не принимает). Своё правило опознаётся меткой
// pcadmin:<8 hex>; чужие комментарии не читаются.
const filterProps = "proplist=chain,action,protocol,src-address,dst-address,src-port,dst-port,in-interface,out-interface,disabled,comment"

func filterByLabelCmd(label string) string {
	return "/ip firewall filter print terse without-paging " + filterProps + ` where comment="` + label + `"`
}

// FilterOwnedListCmd — свои правила filter: только метка сервиса.
const FilterOwnedListCmd = "/ip firewall filter print terse without-paging " + filterProps + ` where comment~"^pcadmin:"`

func filterAddCmd(r domain.FilterRuleRequest) string {
	cmd := "/ip firewall filter add chain=" + r.Chain + " action=" + r.RuleAction
	if r.Protocol != "" {
		cmd += " protocol=" + r.Protocol
	}
	if r.SrcAddress != "" {
		cmd += " src-address=" + r.SrcAddress
	}
	if r.DstAddress != "" {
		cmd += " dst-address=" + r.DstAddress
	}
	if r.SrcPort != "" {
		cmd += " src-port=" + r.SrcPort
	}
	if r.DstPort != "" {
		cmd += " dst-port=" + r.DstPort
	}
	if r.InInterface != "" {
		cmd += " in-interface=" + r.InInterface
	}
	if r.OutInterface != "" {
		cmd += " out-interface=" + r.OutInterface
	}
	cmd += " comment=" + r.Label()
	if r.Place == domain.FilterTop {
		// В начало списка. place-before=0 — позиция первого правила (номера объектов не нужны).
		cmd += " place-before=0"
	}
	return cmd
}

// filterVerbCmd — действие над правилом по метке.
func filterVerbCmd(verb, label string) string {
	return "/ip firewall filter " + verb + ` numbers=[find where comment="` + label + `"]`
}

// kvSame сравнивает значение из вывода с ожидаемым: RouterOS опускает значения по умолчанию (action=accept, protocol=all,
// пустые адреса и порты), поэтому пустое ожидание считается совпадением с пустым или значением по умолчанию.
func kvSame(rec record, key, want string) bool {
	got := rec.kv[key]
	if want == "" {
		switch got {
		case "", "all":
			return true
		}
		return false
	}
	if key == "action" && got == "" {
		return want == domain.FilterAccept
	}
	return got == want
}

func filterMatches(r record, q domain.FilterRuleRequest) bool {
	return kvSame(r, "chain", q.Chain) && kvSame(r, "action", q.RuleAction) &&
		kvSame(r, "protocol", q.Protocol) && samePrefix(r.kv["src-address"], q.SrcAddress) &&
		samePrefix(r.kv["dst-address"], q.DstAddress) && kvSame(r, "src-port", q.SrcPort) &&
		kvSame(r, "dst-port", q.DstPort) && kvSame(r, "in-interface", q.InInterface) &&
		kvSame(r, "out-interface", q.OutInterface)
}

// samePrefix сравнивает адреса/подсети: /32 и запись без маски считаются одним и тем же.
func samePrefix(got, want string) bool {
	norm := func(s string) string { return strings.TrimSuffix(s, "/32") }
	return norm(got) == norm(want)
}

func doFilterRule(x rw, req domain.FilterRuleRequest) (WriteOutcome, error) {
	already := func(st string) (WriteOutcome, error) { return WriteOutcome{Status: st}, nil }
	if req.Action == domain.FilterActionAdd {
		out, err := x.Read(filterByLabelCmd(req.Label()))
		if err != nil {
			return WriteOutcome{}, err
		}
		if rs := recs(out); len(rs) > 0 {
			for _, r := range rs {
				if !filterMatches(r, req) {
					return WriteOutcome{}, refuse(domain.RefuseConflict, "правило с такой меткой уже есть и отличается от запрошенного")
				}
			}
			return already(domain.WriteAlreadyApplied)
		}
		return runWrite(x, req.DryRun, filterAddCmd(req), true, func() (bool, error) {
			out, err := x.Read(filterByLabelCmd(req.Label()))
			if err != nil {
				return false, err
			}
			rs := recs(out)
			return len(rs) == 1 && filterMatches(rs[0], req), nil
		})
	}
	out, err := x.Read(filterByLabelCmd(req.RuleLabel))
	if err != nil {
		return WriteOutcome{}, err
	}
	rs := recs(out)
	switch {
	case len(rs) == 0:
		if req.Action == domain.FilterActionDelete {
			return already(domain.WriteAlreadyApplied)
		}
		return WriteOutcome{}, refuse(domain.RefuseNotFound, "правило с такой меткой не найдено")
	case len(rs) > 1:
		return WriteOutcome{}, refuse(domain.RefuseConflict, "на роутере несколько правил с такой меткой: правка в Winbox")
	}
	rec := rs[0]
	switch req.Action {
	case domain.FilterActionDisable, domain.FilterActionEnable:
		want := req.Action == domain.FilterActionDisable
		if isDisabled(rec) == want {
			return already(domain.WriteAlreadyApplied)
		}
		return runWrite(x, req.DryRun, filterVerbCmd(req.Action, req.RuleLabel), false, func() (bool, error) {
			r, ok, err := oneRec(x, filterByLabelCmd(req.RuleLabel))
			return ok && isDisabled(r) == want, err
		})
	default: // delete
		return runWrite(x, req.DryRun, filterVerbCmd("remove", req.RuleLabel), false, func() (bool, error) {
			_, ok, err := oneRec(x, filterByLabelCmd(req.RuleLabel))
			return !ok, err
		})
	}
}

// FilterRulesResult — свои правила filter и сведения о входе.
type FilterRulesResult struct {
	Result
	Rules []domain.FilterRule
}

// FilterRules читает правила filter с меткой сервиса: один сеанс, только свои.
func (c *Client) FilterRules(ctx context.Context, t Target) (FilterRulesResult, error) {
	var rules []domain.FilterRule
	res, err := c.session(ctx, t, c.cfg.SessionTimeout+c.cfg.DialTimeout, func(sctx context.Context, client *ssh.Client, r *Result) error {
		s := &wsession{c: c, ctx: sctx, client: client, info: r.Info, budget: c.cfg.MaxOutput}
		out, err := s.Read(FilterOwnedListCmd)
		if err != nil {
			return err
		}
		for _, rec := range recs(out) {
			label := rec.kv["comment"]
			if domain.CheckNATLabel("label", label) != nil {
				continue
			}
			rules = append(rules, domain.FilterRule{
				Label:        label,
				Chain:        rec.kv["chain"],
				Action:       rec.kv["action"],
				Protocol:     rec.kv["protocol"],
				SrcAddress:   rec.kv["src-address"],
				DstAddress:   rec.kv["dst-address"],
				SrcPort:      rec.kv["src-port"],
				DstPort:      rec.kv["dst-port"],
				InInterface:  rec.kv["in-interface"],
				OutInterface: rec.kv["out-interface"],
				Disabled:     isDisabled(rec),
			})
		}
		return nil
	})
	return FilterRulesResult{Result: res, Rules: rules}, err
}

// ---- Address-list (шаг 10.20) ----

const addrProps = "proplist=list,address,disabled"

func addrListCmd(list string) string {
	return "/ip firewall address-list print terse without-paging " + addrProps + ` where list="` + list + `"`
}

func addrAddCmd(r domain.AddrEntryRequest) string {
	return "/ip firewall address-list add list=" + r.List + " address=" + r.Address
}

func addrRemoveCmd(list, address string) string {
	return `/ip firewall address-list remove numbers=[find where list="` + list + `" address="` + address + `"]`
}

// addrMatches — запись с этим адресом (сравнение без маски /32).
func addrMatches(rec record, address string) bool {
	return samePrefix(rec.kv["address"], address)
}

func doAddrEntry(x rw, req domain.AddrEntryRequest) (WriteOutcome, error) {
	already := func(st string) (WriteOutcome, error) { return WriteOutcome{Status: st}, nil }
	out, err := x.Read(addrListCmd(req.List))
	if err != nil {
		return WriteOutcome{}, err
	}
	found, exact := 0, ""
	for _, r := range recs(out) {
		if addrMatches(r, req.Address) {
			found++
			exact = r.kv["address"]
		}
	}
	switch req.Action {
	case domain.AddrListAdd:
		if found > 0 {
			return already(domain.WriteAlreadyApplied)
		}
		return runWrite(x, req.DryRun, addrAddCmd(req), false, func() (bool, error) {
			out, err := x.Read(addrListCmd(req.List))
			if err != nil {
				return false, err
			}
			for _, r := range recs(out) {
				if addrMatches(r, req.Address) {
					return true, nil
				}
			}
			return false, nil
		})
	default: // delete
		if found == 0 {
			return already(domain.WriteAlreadyApplied)
		}
		if found > 1 {
			return WriteOutcome{}, refuse(domain.RefuseConflict, "в списке несколько одинаковых записей: правка в Winbox")
		}
		return runWrite(x, req.DryRun, addrRemoveCmd(req.List, exact), false, func() (bool, error) {
			out, err := x.Read(addrListCmd(req.List))
			if err != nil {
				return false, err
			}
			for _, r := range recs(out) {
				if addrMatches(r, req.Address) {
					return false, nil
				}
			}
			return true, nil
		})
	}
}

// AddrEntriesResult — записи одного адресного списка.
type AddrEntriesResult struct {
	Result
	Entries []domain.AddrEntry
}

// AddressEntries читает записи адресного списка по имени.
func (c *Client) AddressEntries(ctx context.Context, t Target, list string) (AddrEntriesResult, error) {
	var entries []domain.AddrEntry
	res, err := c.session(ctx, t, c.cfg.SessionTimeout+c.cfg.DialTimeout, func(sctx context.Context, client *ssh.Client, r *Result) error {
		s := &wsession{c: c, ctx: sctx, client: client, info: r.Info, budget: c.cfg.MaxOutput}
		out, err := s.Read(addrListCmd(list))
		if err != nil {
			return err
		}
		for _, rec := range recs(out) {
			entries = append(entries, domain.AddrEntry{List: rec.kv["list"], Address: rec.kv["address"], Disabled: isDisabled(rec)})
		}
		return nil
	})
	return AddrEntriesResult{Result: res, Entries: entries}, err
}
