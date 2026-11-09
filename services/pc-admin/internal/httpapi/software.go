package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
)

// Инвентаризация ПО (этап г). Чтение списков идёт из базы и по SSH не ходит; по SSH
// ходят только опросы (…/software/refresh и /v1/software/refresh) — они пишутся в аудит
// без списков и значений. Ответственный за машину в ответы этого раздела не входит.

// listPage вырезает страницу [offset, offset+limit) и курсор следующей (nil — это последняя).
func listPage[T any](items []T, offset, limit int) (page []T, next *string) {
	if offset >= len(items) {
		return []T{}, nil
	}
	end := min(offset+limit, len(items))
	if end < len(items) {
		c := strconv.Itoa(end)
		next = &c
	}
	return items[offset:end], next
}

// ListSoftware — последний сохранённый список ПО машины; по SSH не ходит.
func (s *Server) ListSoftware(ctx context.Context, req gen.ListSoftwareRequestObject) (gen.ListSoftwareResponseObject, error) {
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	query, err := domain.SoftwareQuery(req.Params.Q)
	if err != nil {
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
	state, err := s.o.Store.GetSoftwareState(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	all, err := s.o.Store.ListSoftware(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	matched := all[:0:0]
	for _, it := range all {
		if domain.MatchSoftware(it.Name, query) {
			matched = append(matched, it)
		}
	}
	page, next := listPage(matched, offset, limit)
	out := gen.SoftwareList{
		MachineId: state.MachineID, CollectedAt: formatOptTime(state.CollectedAt), Count: state.Count,
		Truncated: state.Truncated, ErrorCode: optString(state.ErrorCode), NextCursor: next,
		Items: make([]gen.SoftwareItem, 0, len(page)),
	}
	for _, it := range page {
		out.Items = append(out.Items, gen.SoftwareItem{Name: it.Name, Version: it.Version, Publisher: it.Publisher,
			InstallDate: it.InstallDate, Arch: it.Arch})
	}
	return newJSON(http.StatusOK, out)
}

// RefreshMachineSoftware опрашивает ПО одной машины по SSH и обновляет сохранённый список.
func (s *Server) RefreshMachineSoftware(ctx context.Context, req gen.RefreshMachineSoftwareRequestObject) (gen.RefreshMachineSoftwareResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	// Опрос доводится до конца, даже если вызывающий отключился: сроки задают таймауты SSH-клиента.
	state, err := s.o.Remote.RefreshSoftware(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toSoftwareState(state))
}

// RefreshAllSoftware запускает опрос ПО всех машин в фоне.
func (s *Server) RefreshAllSoftware(ctx context.Context, req gen.RefreshAllSoftwareRequestObject) (gen.RefreshAllSoftwareResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	n, err := s.o.Remote.RefreshAllSoftware(who(ctx, req.Params.XActor))
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusAccepted, gen.RefreshStarted{Machines: n})
}

// SearchSoftware — программы по всем машинам, сгруппированные по названию; по SSH не ходит.
func (s *Server) SearchSoftware(ctx context.Context, req gen.SearchSoftwareRequestObject) (gen.SearchSoftwareResponseObject, error) {
	query, err := domain.SoftwareQuery(req.Params.Q)
	if err != nil {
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
	rows, machinesByName, err := s.o.Store.SoftwareVersions(ctx)
	if err != nil {
		return nil, err
	}
	page, next := listPage(domain.GroupSoftware(rows, machinesByName, query), offset, limit)
	out := gen.SoftwareSearchList{NextCursor: next, Items: make([]gen.SoftwareSearchItem, 0, len(page))}
	for _, g := range page {
		item := gen.SoftwareSearchItem{Name: g.Name, Machines: g.Machines, Versions: make([]gen.SoftwareVersionCount, 0, len(g.Versions))}
		for _, v := range g.Versions {
			item.Versions = append(item.Versions, gen.SoftwareVersionCount{Version: v.Version, Machines: v.Machines})
		}
		out.Items = append(out.Items, item)
	}
	return newJSON(http.StatusOK, out)
}

// ListSoftwareMachines — на каких машинах стоит программа с точным названием (и версией).
func (s *Server) ListSoftwareMachines(ctx context.Context, req gen.ListSoftwareMachinesRequestObject) (gen.ListSoftwareMachinesResponseObject, error) {
	if err := domain.SoftwareName(req.Params.Name); err != nil {
		return nil, err
	}
	if v := req.Params.Version; v != nil && utf8.RuneCountInString(*v) > domain.MaxSoftwareText {
		return nil, &domain.FieldError{Field: "version", Reason: "не больше 200 символов"}
	}
	items, err := s.o.Store.SoftwareMachines(ctx, req.Params.Name, req.Params.Version)
	if err != nil {
		return nil, err
	}
	out := gen.SoftwareMachineList{Items: make([]gen.SoftwareMachine, 0, len(items))}
	for _, m := range items {
		out.Items = append(out.Items, gen.SoftwareMachine{Id: m.ID, Name: m.Name, Ip: m.IP, Group: m.Group, Version: m.Version})
	}
	return newJSON(http.StatusOK, out)
}

func toSoftwareState(st domain.SoftwareState) gen.SoftwareState {
	return gen.SoftwareState{MachineId: st.MachineID, CollectedAt: formatOptTime(st.CollectedAt), AttemptedAt: formatOptTime(st.AttemptedAt), Count: st.Count,
		Truncated: st.Truncated, ErrorCode: optString(st.ErrorCode)}
}

// formatOptTime — время в RFC 3339 UTC; nil остаётся nil.
func formatOptTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// optString — пустая строка в API это null.
func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
