package routers

import (
	"context"
	"fmt"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
)

// Firewall filter и адресные списки (шаг 10.20). Меняются только свои правила filter (метка pcadmin:<8 hex>); записи
// адресного списка опознаются парой «список + адрес». Снимок конфигурации «до», read-back и ключ идемпотентности — как у
// остальной записи.

// FilterRule выполняет действие над своим правилом firewall filter.
func (s *Service) FilterRule(ctx context.Context, who Who, id string, req domain.FilterRuleRequest) (WriteOutcome, error) {
	req, err := req.Validate()
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.simple(ctx, who, id, domain.ActionRouterFilterRule, func(p prepared) (routeros.WriteResult, error) {
		return s.o.Writer.FilterRule(ctx, p.target(), req, s.hooks(id))
	})
}

// AddressEntry добавляет или удаляет запись адресного списка.
func (s *Service) AddressEntry(ctx context.Context, who Who, id string, req domain.AddrEntryRequest) (WriteOutcome, error) {
	req, err := req.Validate()
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.simple(ctx, who, id, domain.ActionRouterAddressList, func(p prepared) (routeros.WriteResult, error) {
		return s.o.Writer.AddressEntry(ctx, p.target(), req, s.hooks(id))
	})
}

// FilterOutcome — свои правила filter.
type FilterOutcome struct {
	Router    domain.Router
	Rules     []domain.FilterRule
	ErrorCode string
}

// OwnedFilter читает свои правила filter по запросу: в аудит — число правил, без адресов и портов.
func (s *Service) OwnedFilter(ctx context.Context, who Who, id string) (FilterOutcome, error) {
	p, done, err := s.session(ctx, who, id, domain.ActionRouterFilterList)
	if err != nil {
		return FilterOutcome{}, err
	}
	res, cerr := s.o.Tools.FilterRules(ctx, p.target())
	done()

	var out FilterOutcome
	code, cmdFail := commandFailure(res.Result, cerr)
	outc := outcome(res.Result, cerr)
	detail := fmt.Sprintf("ok; rules=%d", len(res.Rules))
	switch {
	case cmdFail:
		outc, out.ErrorCode = outcome(res.Result, nil), code
		detail = "failed; " + code
	case cerr != nil:
		detail = "failed; " + outc.ErrorCode
	default:
		out.Rules = res.Rules
	}
	router, _, err := s.saveWith(ctx, id, outc, nil, p.rec, detail)
	if err != nil {
		return FilterOutcome{}, err
	}
	out.Router = router
	label := "ok"
	if out.ErrorCode != "" {
		label = out.ErrorCode
	} else if cerr != nil {
		label = outc.ErrorCode
	}
	s.o.Metrics.Inc(metricActions, "filter_list", label)
	s.o.Logger.InfoContext(ctx, "чтение своих правил filter", "router_id", id, "rules", len(out.Rules))
	if cerr != nil && !cmdFail && outc.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}

// AddressListOutcome — записи адресного списка.
type AddressListOutcome struct {
	Router    domain.Router
	Entries   []domain.AddrEntry
	ErrorCode string
}

// AddressEntries читает записи адресного списка по имени (только чтение, ничего не сохраняется).
func (s *Service) AddressEntries(ctx context.Context, who Who, id, list string) (AddressListOutcome, error) {
	if !domain.ValidAddrList(list) {
		return AddressListOutcome{}, &domain.FieldError{Field: "list", Reason: "ожидается имя списка: латинские буквы, цифры, «.», «_», «-», до 32 символов"}
	}
	p, done, err := s.session(ctx, who, id, domain.ActionRouterAddressList)
	if err != nil {
		return AddressListOutcome{}, err
	}
	res, cerr := s.o.Tools.AddressEntries(ctx, p.target(), list)
	done()

	var out AddressListOutcome
	code, cmdFail := commandFailure(res.Result, cerr)
	outc := outcome(res.Result, cerr)
	detail := fmt.Sprintf("ok; entries=%d", len(res.Entries))
	switch {
	case cmdFail:
		outc, out.ErrorCode = outcome(res.Result, nil), code
		detail = "failed; " + code
	case cerr != nil:
		detail = "failed; " + outc.ErrorCode
	default:
		out.Entries = res.Entries
	}
	router, _, err := s.saveWith(ctx, id, outc, nil, p.rec, detail)
	if err != nil {
		return AddressListOutcome{}, err
	}
	out.Router = router
	label := "ok"
	if out.ErrorCode != "" {
		label = out.ErrorCode
	} else if cerr != nil {
		label = outc.ErrorCode
	}
	s.o.Metrics.Inc(metricActions, "address_list", label)
	s.o.Logger.InfoContext(ctx, "чтение адресного списка", "router_id", id, "entries", len(out.Entries))
	if cerr != nil && !cmdFail && outc.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}
