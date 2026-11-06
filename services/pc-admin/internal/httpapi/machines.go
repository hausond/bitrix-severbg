package httpapi

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// ListMachines — страница списка машин по возрастанию id.
func (s *Server) ListMachines(ctx context.Context, req gen.ListMachinesRequestObject) (gen.ListMachinesResponseObject, error) {
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	after, err := domain.MachineCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	if g := req.Params.Group; g != nil && *g == "" {
		return nil, &domain.FieldError{Field: "group", Reason: "ожидается непустая строка"}
	}
	// Читаем на одну запись больше: она подсказывает, есть ли следующая страница.
	items, err := s.o.Store.ListMachines(ctx, store.MachineFilter{
		Group: req.Params.Group, Online: req.Params.Online, AfterID: after, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	out := gen.MachineList{Items: make([]gen.Machine, 0, len(items))}
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1].ID
		out.NextCursor = &last
	}
	for _, m := range items {
		out.Items = append(out.Items, toMachine(m))
	}
	return newJSON(http.StatusOK, out)
}

// GetMachine — машина по id.
func (s *Server) GetMachine(ctx context.Context, req gen.GetMachineRequestObject) (gen.GetMachineResponseObject, error) {
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toMachine(m))
}

// CreateMachine добавляет машину в реестр.
func (s *Server) CreateMachine(ctx context.Context, req gen.CreateMachineRequestObject) (gen.CreateMachineResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	spec, err := domain.NewSpec(b.Name, b.Ip, b.Group, b.Assignee, b.ReadOnly != nil && *b.ReadOnly,
		machinePassword(b.Password))
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpCreateMachine, key: req.Params.IdempotencyKey, target: spec.IP, body: b,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionMachineCreate, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		now := s.o.Now().UTC()
		machine := newMachine(spec, now)
		a.MachineID = machine.ID
		if err := s.o.Store.CreateMachine(ctx, machine, a); err != nil {
			return jsonResponse{}, err
		}
		// В автоустановку уходит машина из базы: пароль в ней в хранимом (шифрованном) виде.
		if stored, err := s.o.Store.GetMachine(ctx, machine.ID); err == nil {
			s.o.Remote.AutoInstall(remote.Who{Actor: a.Actor, Caller: a.Caller, RequestID: a.RequestID}, []domain.Machine{stored})
		}
		return newJSON(http.StatusCreated, toMachine(machine))
	})
}

// UpdateMachine меняет присланные поля машины.
func (s *Server) UpdateMachine(ctx context.Context, req gen.UpdateMachineRequestObject) (gen.UpdateMachineResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	patch, err := domain.NormalizePatch(domain.MachinePatch{Name: req.Body.Name, IP: req.Body.Ip,
		Group: req.Body.Group, Assignee: req.Body.Assignee, ReadOnly: req.Body.ReadOnly,
		Password: patchPassword(req.Body.Password)})
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpUpdateMachine, key: req.Params.IdempotencyKey, target: req.MachineId, body: req.Body,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionMachineUpdate, MachineID: req.MachineId,
			Result: domain.ResultOK, Detail: patchedFields(patch)}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		updated, err := s.o.Store.UpdateMachine(ctx, req.MachineId, patch, s.o.Now(), a)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toMachine(updated))
	})
}

// DeleteMachine удаляет машину из реестра (на самой машине ничего не меняется).
func (s *Server) DeleteMachine(ctx context.Context, req gen.DeleteMachineRequestObject) (gen.DeleteMachineResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m := mutation{op: domain.OpDeleteMachine, key: req.Params.IdempotencyKey, target: req.MachineId, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionMachineDelete, MachineID: req.MachineId,
			Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := s.o.Store.DeleteMachine(ctx, req.MachineId, s.o.Now(), a); err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusNoContent, nil)
	})
}

// ImportMachines добавляет машины из CSV; существующие (по IP) не меняет.
func (s *Server) ImportMachines(ctx context.Context, req gen.ImportMachinesRequestObject) (gen.ImportMachinesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	rows, issues, err := domain.ParseMachinesCSV(raw)
	if err != nil {
		return nil, err
	}
	dryRun := req.Params.DryRun != nil && *req.Params.DryRun
	m := mutation{op: domain.OpImportMachines, key: req.Params.IdempotencyKey, target: strconv.FormatBool(dryRun), body: raw,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionMachineImport, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		now := s.o.Now().UTC()
		machines := make([]domain.Machine, 0, len(rows))
		for _, r := range rows {
			machines = append(machines, newMachine(r.Spec, now))
		}
		created, skipped, err := s.o.Store.ImportMachines(ctx, machines, dryRun, now, a)
		if err != nil {
			return jsonResponse{}, err
		}
		out := gen.ImportResult{DryRun: dryRun, Created: created, Skipped: skipped, Errors: make([]gen.ImportError, 0, len(issues))}
		for _, i := range issues {
			out.Errors = append(out.Errors, gen.ImportError{Line: i.Line, Reason: i.Reason})
		}
		if !dryRun && created > 0 {
			s.autoInstallImported(ctx, remote.Who{Actor: a.Actor, Caller: a.Caller, RequestID: a.RequestID}, machines)
		}
		return newJSON(http.StatusOK, out)
	})
}

// autoInstallImported запускает установку служебного ключа на машины, которые импорт действительно
// добавил: id новой машины — свежий UUIDv7, поэтому «есть в реестре» значит «создана этим импортом».
func (s *Server) autoInstallImported(ctx context.Context, who remote.Who, candidates []domain.Machine) {
	added := make([]domain.Machine, 0, len(candidates))
	for _, m := range candidates {
		if stored, err := s.o.Store.GetMachine(ctx, m.ID); err == nil {
			added = append(added, stored)
		}
	}
	s.o.Remote.AutoInstall(who, added)
}

// newMachine собирает машину из проверенных полей: id — UUIDv7, состояние не опрашивалось.
func newMachine(spec domain.MachineSpec, now time.Time) domain.Machine {
	return domain.Machine{
		ID: reqid.New(), Name: spec.Name, IP: spec.IP, Group: spec.Group, Assignee: spec.Assignee,
		ReadOnly: spec.ReadOnly, SSHPassword: spec.Password, CreatedAt: now, UpdatedAt: now,
	}
}

// machinePassword — пароль машины из запроса создания: nil — пароль не задан (эталонный).
func machinePassword(p *string) domain.Secret {
	if p == nil {
		return ""
	}
	return domain.Secret(*p)
}

// patchPassword — пароль машины из PATCH: nil — не меняется, существующее значение
// (может быть пустым) — задать или сбросить на эталонный.
func patchPassword(p *string) *domain.Secret {
	if p == nil {
		return nil
	}
	v := domain.Secret(*p)
	return &v
}

// patchedFields — имена изменённых полей для аудита (значения, в том числе ФИО
// ответственного и пароль машины, в журнал не попадают).
func patchedFields(p domain.MachinePatch) string {
	var names []string
	for _, f := range []struct {
		set  bool
		name string
	}{
		{p.Name != nil, "name"}, {p.IP != nil, "ip"}, {p.Group != nil, "group"},
		{p.Assignee != nil, "assignee"}, {p.ReadOnly != nil, "read_only"}, {p.Password != nil, "password"},
	} {
		if f.set {
			names = append(names, f.name)
		}
	}
	return "поля: " + strings.Join(names, ", ")
}
