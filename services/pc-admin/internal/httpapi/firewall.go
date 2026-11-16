package httpapi

import (
	"context"
	"net/http"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/routers"
)

// Firewall filter и адресные списки (шаг 10.20): только свои правила (метка pcadmin:), записи списка — по паре
// «список + адрес».

// RouterFilterRule — действие над своим правилом filter.
func (s *Server) RouterFilterRule(ctx context.Context, req gen.RouterFilterRuleRequestObject) (gen.RouterFilterRuleResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	fr := domain.FilterRuleRequest{
		Action: req.Body.Action, RuleLabel: deref(req.Body.Label), Chain: deref(req.Body.Chain),
		RuleAction: deref(req.Body.RuleAction), Protocol: deref(req.Body.Protocol),
		SrcAddress: deref(req.Body.SrcAddress), DstAddress: deref(req.Body.DstAddress),
		SrcPort: deref(req.Body.SrcPort), DstPort: deref(req.Body.DstPort),
		InInterface: deref(req.Body.InInterface), OutInterface: deref(req.Body.OutInterface),
		Place: deref(req.Body.Place), DryRun: boolOr(req.Body.DryRun),
	}
	checked, err := fr.Validate()
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpRouterFilterRule, key: req.Params.IdempotencyKey, target: id, body: checked,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterFilterRule, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.FilterRule(ctx, who, id, checked)
	})
}

// ListRouterFilterRules — свои правила filter.
func (s *Server) ListRouterFilterRules(ctx context.Context, req gen.ListRouterFilterRulesRequestObject) (gen.ListRouterFilterRulesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	out, err := s.o.Routers.OwnedFilter(ctx, routerWhoCtx(ctx, req.Params.XActor), routerID(req.RouterId))
	if err != nil {
		return nil, routerErr(err)
	}
	res := gen.RouterFilterRuleList{Rules: make([]gen.RouterFilterRule, 0, len(out.Rules)), ErrorCode: optString(out.ErrorCode)}
	for _, r := range out.Rules {
		res.Rules = append(res.Rules, gen.RouterFilterRule{
			Label: r.Label, Chain: r.Chain, Action: r.Action, Protocol: r.Protocol,
			SrcAddress: r.SrcAddress, DstAddress: r.DstAddress, SrcPort: r.SrcPort, DstPort: r.DstPort,
			InInterface: r.InInterface, OutInterface: r.OutInterface, Disabled: r.Disabled,
		})
	}
	return newJSON(http.StatusOK, res)
}

// RouterAddressEntry — добавить или удалить запись адресного списка.
func (s *Server) RouterAddressEntry(ctx context.Context, req gen.RouterAddressEntryRequestObject) (gen.RouterAddressEntryResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	ar := domain.AddrEntryRequest{Action: req.Body.Action, List: req.Body.List, Address: req.Body.Address,
		DryRun: boolOr(req.Body.DryRun)}
	checked, err := ar.Validate()
	if err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := mutation{op: domain.OpRouterAddressList, key: req.Params.IdempotencyKey, target: id, body: checked,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionRouterAddressList, MachineID: id, Result: domain.ResultOK}}
	return s.runRouterWrite(ctx, m, func(ctx context.Context, who routers.Who) (routers.WriteOutcome, error) {
		return s.o.RouterWrite.AddressEntry(ctx, who, id, checked)
	})
}

// ListRouterAddressList — записи адресного списка по имени.
func (s *Server) ListRouterAddressList(ctx context.Context, req gen.ListRouterAddressListRequestObject) (gen.ListRouterAddressListResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	out, err := s.o.Routers.AddressEntries(ctx, routerWhoCtx(ctx, req.Params.XActor), routerID(req.RouterId), req.Params.List)
	if err != nil {
		return nil, routerErr(err)
	}
	res := gen.RouterAddressList{Entries: make([]gen.RouterAddressEntry, 0, len(out.Entries)), ErrorCode: optString(out.ErrorCode)}
	for _, e := range out.Entries {
		res.Entries = append(res.Entries, gen.RouterAddressEntry{List: e.List, Address: e.Address, Disabled: e.Disabled})
	}
	return newJSON(http.StatusOK, res)
}
