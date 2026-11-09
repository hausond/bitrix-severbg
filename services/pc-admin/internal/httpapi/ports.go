package httpapi

import (
	"context"
	"net/http"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
)

// Порты и брандмауэр (этап б, часть 1). Чтение списков идёт из базы и по SSH не ходит; по SSH ходят только опросы
// (…/ports/refresh, /v1/ports/refresh, …/firewall/refresh) и команды записи (закрытие порта, запуск службы). Опросы
// пишутся в аудит без списков и значений. Ответственный за машину в ответы этого раздела не входит.

// portWriteTimeout — срок команд записи над службами: остановка службы и повторное чтение портов дольше обычной записи.
const portWriteTimeout = 120 * time.Second

func machineIDOK(id string) error {
	if !domain.ValidMachineID(id) {
		return &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	return nil
}

// ListMachinePorts — последний сохранённый снимок портов машины; по SSH не ходит.
func (s *Server) ListMachinePorts(ctx context.Context, req gen.ListMachinePortsRequestObject) (gen.ListMachinePortsResponseObject, error) {
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	f := domain.PortFilter{}
	if p := req.Params.Proto; p != nil {
		if f.Protocol = string(*p); !domain.ValidProtocol(f.Protocol) {
			return nil, &domain.FieldError{Field: "proto", Reason: "ожидается tcp или udp"}
		}
	}
	if sc := req.Params.Scope; sc != nil {
		if f.Scope = string(*sc); !domain.ValidScope(f.Scope) {
			return nil, &domain.FieldError{Field: "scope", Reason: "ожидается all, loopback или specific"}
		}
	}
	var err error
	if f.Query, err = domain.TextQuery(req.Params.Q); err != nil {
		return nil, err
	}
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	offset, err := domain.OffsetCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	if _, err := s.o.Store.GetMachine(ctx, req.MachineId); err != nil {
		return nil, err
	}
	state, err := s.o.Store.GetPortsState(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	all, err := s.o.Store.ListPorts(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	matched := all[:0:0]
	for _, e := range all {
		if domain.MatchPort(e, f) {
			matched = append(matched, e)
		}
	}
	page, next := listPage(matched, offset, limit)
	out := gen.PortList{
		MachineId: state.MachineID, CollectedAt: formatOptTime(state.CollectedAt), Count: state.Count, Truncated: state.Truncated,
		ErrorCode: optString(state.ErrorCode), NextCursor: next, Items: make([]gen.Port, 0, len(page)),
	}
	for _, e := range page {
		out.Items = append(out.Items, toPort(e))
	}
	return newJSON(http.StatusOK, out)
}

// toPort собирает строку ответа и считает, как порт можно закрыть (защитный список — в домене).
func toPort(e domain.PortEntry) gen.Port {
	opts, blocked := domain.CloseOptions(e.Protocol, e.Port, e.Process, e.Services)
	p := gen.Port{Protocol: gen.PortProtocol(e.Protocol), Address: e.Address, Port: e.Port, Process: e.Process,
		Services: e.Services, Scope: gen.PortScope(e.Scope()), CloseOptions: make([]gen.PortCloseOption, 0, len(opts)),
		CloseBlocked: optString(blocked)}
	if p.Services == nil {
		p.Services = []string{}
	}
	for _, o := range opts {
		p.CloseOptions = append(p.CloseOptions, gen.PortCloseOption{Action: gen.PortCloseOptionAction(o.Action), ServiceName: optString(o.ServiceName)})
	}
	return p
}

// RefreshMachinePorts опрашивает порты одной машины по SSH и обновляет снимок.
func (s *Server) RefreshMachinePorts(ctx context.Context, req gen.RefreshMachinePortsRequestObject) (gen.RefreshMachinePortsResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	// Опрос доводится до конца, даже если вызывающий отключился: сроки задают таймауты SSH-клиента.
	st, err := s.o.Remote.RefreshPorts(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toSnapshotState(st))
}

func toSnapshotState(st domain.SoftwareState) gen.PortsState {
	return gen.PortsState{MachineId: st.MachineID, CollectedAt: formatOptTime(st.CollectedAt), AttemptedAt: formatOptTime(st.AttemptedAt), Count: st.Count,
		Truncated: st.Truncated, ErrorCode: optString(st.ErrorCode)}
}

// RefreshAllPorts запускает опрос портов всех машин в фоне.
func (s *Server) RefreshAllPorts(ctx context.Context, req gen.RefreshAllPortsRequestObject) (gen.RefreshAllPortsResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	n, err := s.o.Remote.RefreshAllPorts(who(ctx, req.Params.XActor))
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusAccepted, gen.RefreshStarted{Machines: n})
}

// SearchPorts — на каких машинах слушается порт (по снимкам); по SSH не ходит.
func (s *Server) SearchPorts(ctx context.Context, req gen.SearchPortsRequestObject) (gen.SearchPortsResponseObject, error) {
	if !domain.ValidPort(req.Params.Port) {
		return nil, &domain.FieldError{Field: "port", Reason: "ожидается число от 1 до 65535"}
	}
	proto := ""
	if p := req.Params.Proto; p != nil {
		if proto = string(*p); !domain.ValidProtocol(proto) {
			return nil, &domain.FieldError{Field: "proto", Reason: "ожидается tcp или udp"}
		}
	}
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	offset, err := domain.OffsetCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := s.o.Store.PortMachines(ctx, req.Params.Port, proto)
	if err != nil {
		return nil, err
	}
	page, next := listPage(rows, offset, limit)
	out := gen.PortMachineList{NextCursor: next, Items: make([]gen.PortMachine, 0, len(page))}
	for _, m := range page {
		out.Items = append(out.Items, gen.PortMachine{Id: m.ID, Name: m.Name, Ip: m.IP, Group: m.Group,
			Protocol: gen.PortMachineProtocol(m.Protocol), Address: m.Address, Port: m.Port, Process: m.Process,
			Scope: gen.PortMachineScope(m.Scope())})
	}
	return newJSON(http.StatusOK, out)
}

// ListFirewallRules — последний сохранённый снимок брандмауэра машины; по SSH не ходит.
func (s *Server) ListFirewallRules(ctx context.Context, req gen.ListFirewallRulesRequestObject) (gen.ListFirewallRulesResponseObject, error) {
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	f := domain.FirewallFilter{Enabled: req.Params.Enabled}
	if d := req.Params.Direction; d != nil {
		if f.Direction = string(*d); f.Direction != domain.DirInbound && f.Direction != domain.DirOutbound {
			return nil, &domain.FieldError{Field: "direction", Reason: "ожидается inbound или outbound"}
		}
	}
	if a := req.Params.Action; a != nil {
		if f.Action = string(*a); f.Action != domain.FwAllow && f.Action != domain.FwBlock {
			return nil, &domain.FieldError{Field: "action", Reason: "ожидается allow или block"}
		}
	}
	var err error
	if f.Query, err = domain.TextQuery(req.Params.Q); err != nil {
		return nil, err
	}
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	offset, err := domain.OffsetCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	if _, err := s.o.Store.GetMachine(ctx, req.MachineId); err != nil {
		return nil, err
	}
	state, err := s.o.Store.GetFirewallState(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	profiles, rules, err := s.o.Store.ListFirewall(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	matched := rules[:0:0]
	for _, r := range rules {
		if domain.MatchFirewall(r, f) {
			matched = append(matched, r)
		}
	}
	page, next := listPage(matched, offset, limit)
	out := gen.FirewallList{
		MachineId: state.MachineID, CollectedAt: formatOptTime(state.CollectedAt), Count: state.Count, Truncated: state.Truncated,
		ErrorCode: optString(state.ErrorCode), NextCursor: next,
		Profiles: make([]gen.FirewallProfile, 0, len(profiles)), Items: make([]gen.FirewallRule, 0, len(page)),
	}
	for _, p := range profiles {
		out.Profiles = append(out.Profiles, gen.FirewallProfile{Profile: gen.FirewallProfileProfile(p.Profile), Enabled: p.Enabled,
			DefaultInbound: gen.FirewallProfileDefaultInbound(p.DefaultInbound), DefaultOutbound: gen.FirewallProfileDefaultOutbound(p.DefaultOutbound)})
	}
	for _, r := range page {
		out.Items = append(out.Items, gen.FirewallRule{Name: r.Name, DisplayName: r.DisplayName,
			Direction: gen.FirewallRuleDirection(r.Direction), Action: gen.FirewallRuleAction(r.Action), Enabled: r.Enabled,
			Profile: r.Profile, Protocol: r.Protocol, LocalPorts: r.LocalPorts, RemotePorts: r.RemotePorts, Program: r.Program, Group: r.Group})
	}
	return newJSON(http.StatusOK, out)
}

// RefreshMachineFirewall опрашивает брандмауэр одной машины по SSH и обновляет снимок.
func (s *Server) RefreshMachineFirewall(ctx context.Context, req gen.RefreshMachineFirewallRequestObject) (gen.RefreshMachineFirewallResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	st, err := s.o.Remote.RefreshFirewall(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m)
	if err != nil {
		return nil, err
	}
	out := toSnapshotState(st)
	return newJSON(http.StatusOK, gen.FirewallState(out))
}

// CloseMachinePort закрывает порт остановкой службы или процесса (команда записи).
func (s *Server) CloseMachinePort(ctx context.Context, req gen.CloseMachinePortRequestObject) (gen.CloseMachinePortResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	b := req.Body
	r := domain.PortCloseRequest{Protocol: string(b.Protocol), Port: b.Port, ExpectedProcess: b.ExpectedProcess, Action: string(b.Action)}
	if b.ServiceName != nil {
		r.ServiceName = *b.ServiceName
	}
	if err := r.Check(); err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpClosePort, key: req.Params.IdempotencyKey, target: req.MachineId, body: r, timeout: portWriteTimeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionPortClose, MachineID: req.MachineId, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		outcome, err := s.o.Remote.ClosePort(ctx, whoFrom(a), machine, r)
		if err != nil {
			return jsonResponse{}, err
		}
		res := gen.PortCloseResult{MachineId: req.MachineId, Protocol: gen.PortCloseResultProtocol(r.Protocol), Port: r.Port,
			Action: gen.PortCloseResultAction(r.Action), ServiceName: optString(r.ServiceName), Outcome: gen.PortCloseResultOutcome(outcome.Outcome)}
		return newJSON(http.StatusOK, res)
	})
}

// StartMachineService запускает службу (откат закрытия порта; команда записи).
func (s *Server) StartMachineService(ctx context.Context, req gen.StartMachineServiceRequestObject) (gen.StartMachineServiceResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	name := req.Body.ServiceName
	if !domain.ServiceNameOK(name) {
		return nil, &domain.FieldError{Field: "service_name", Reason: "ожидается имя службы (буквы, цифры, _ . $ -, до 80 символов)"}
	}
	m := mutation{op: domain.OpStartService, key: req.Params.IdempotencyKey, target: req.MachineId,
		body: struct {
			ServiceName string `json:"service_name"`
		}{name}, timeout: portWriteTimeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionServiceStart, MachineID: req.MachineId, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		state, err := s.o.Remote.StartService(ctx, whoFrom(a), machine, name)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, gen.ServiceStartResult{MachineId: req.MachineId, ServiceName: name, State: gen.ServiceStartResultState(state)})
	})
}
