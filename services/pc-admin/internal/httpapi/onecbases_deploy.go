package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"bitrix-auto/libs/go/problem"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/onecbases"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// Назначение баз машинам и прописывание общего списка на ПК (шаг 10.17b). Назначения — данные сервиса (на ПК не
// пишут); применение и откат — запись на машине (защита записи, один сеанс на машину, аудит без значений и имён баз).
// Запросы принимают только идентификаторы машин и баз каталога: значения Connect, пути и версии в теле не берутся.

// Bases — прописывание баз 1С (реализация — onecbases.Service).
type Bases interface {
	Info(ctx context.Context, m domain.Machine) (onecbases.Info, error)
	Overview(ctx context.Context, rows []onec.Row, f onecbases.Filter) ([]onecbases.Row, error)
	Preview(ctx context.Context, m domain.Machine) (onecbases.Preview, error)
	Apply(ctx context.Context, who remote.Who, m domain.Machine, auto bool) (onecbases.Outcome, error)
	Remove(ctx context.Context, who remote.Who, m domain.Machine) (onecbases.Outcome, error)
	Verify(ctx context.Context, who remote.Who, m domain.Machine) (onecbases.VerifyOutcome, error)
	ApplyBulk(who remote.Who, machines []domain.Machine) (int, error)
	BulkRunning() bool
	ListPath() string
	// WriteAllowed — защита записи разрешает действия на машинах (PC_ADMIN_WRITE_MODE=all).
	WriteAllowed() error
}

// errBasesDisabled — прописывание баз выключено (нет зависимостей сервиса).
var errBasesDisabled = &conflictError{detail: "прописывание баз 1С не настроено"}

func (s *Server) bases() (Bases, error) {
	if s.o.Bases == nil {
		return nil, errBasesDisabled
	}
	return s.o.Bases, nil
}

const basesApplyTimeout = 90 * time.Second // SSH-вход + команда записи + самопроверка

// basesRefusalDetails — понятные тексты отказов прописывания (без значений); остальные коды — из refusalDetails.
var basesRefusalDetails = map[string]string{
	domain.BasesErrPlatformNotCurrent: "платформа 1С на машине не актуальна: сначала обновите 1С",
	domain.BasesErrNoAssignments:      "машине не назначено ни одной включённой базы",
	domain.BasesErrCommonConflict:     "на ПК уже задан другой общий список баз (CommonInfoBases): он не перезаписывается",
	domain.BasesErrNoPlatform:         "на ПК не найдена папка conf платформы 1С",
	domain.BasesErrCfgUnsupported:     "1cestart.cfg в кодировке UTF-16: правка не поддерживается",
	domain.BasesErrBulkRunning:        "на машине уже идёт применение баз",
	domain.BasesErrBaseAssigned:       "база назначена машинам: сначала снимите назначения",
	domain.BasesErrNotApplied:         "на ПК нет нашего общего списка: откатывать нечего",
	"write_mode_off":                  "запись на машинах выключена (PC_ADMIN_WRITE_MODE)",
}

func basesRefusalSpec(code string) spec {
	d := basesRefusalDetails[code]
	if d == "" {
		d = refusalDetails[code]
	}
	if d == "" {
		d = "прописывание баз не начато: " + code
	}
	return spec{status: http.StatusConflict, code: problem.Code(code), title: "Прописывание баз не начато", detail: d}
}

// basesFailureDetail — пояснение отказа команды на машине (после проверки; на ПК могли остаться частичные изменения).
func basesFailureDetail(code string) string {
	switch code {
	case domain.BasesErrContentMismatch:
		return "команда на машине отказала: содержимое списка не совпало с ожидаемым; на ПК ничего не записано"
	case domain.BasesErrInvalidParams:
		return "команда на машине отказала: значения не прошли проверку; на ПК ничего не записано"
	}
	return "запись на машине не прошла самопроверку: проверьте машину кнопкой «Проверить на ПК»"
}

func toOnecBasesRefs(items []domain.OneCBaseCatalogItem) []gen.OnecBasesRef {
	out := make([]gen.OnecBasesRef, 0, len(items))
	for _, c := range items {
		out = append(out, gen.OnecBasesRef{Id: uuid.MustParse(c.ID), Name: c.Name, Enabled: c.Enabled})
	}
	return out
}

func toOnecBasesWarnings(ws []onecbases.Warning) []gen.OnecBasesWarning {
	out := make([]gen.OnecBasesWarning, 0, len(ws))
	for _, w := range ws {
		item := gen.OnecBasesWarning{Code: w.Code, Profiles: w.Profiles}
		if w.BaseID != "" {
			id := w.BaseID
			item.BaseId = &id
		}
		out = append(out, item)
	}
	return out
}

func deployFields(info onecbases.Info) (applied, attempt *string, ecode *string) {
	return formatOptTime(info.Deploy.AppliedAt), formatOptTime(info.Deploy.LastAttemptAt), optString(info.Deploy.ErrorCode)
}

func toOnecBasesAssigned(machineID string, info onecbases.Info) gen.OnecBasesAssigned {
	applied, attempt, ecode := deployFields(info)
	return gen.OnecBasesAssigned{
		MachineId: machineID, Bases: toOnecBasesRefs(info.Assigned), SetHash: info.DesiredHash,
		DeployState: gen.OnecBasesDeployState(info.State), AppliedAt: applied, LastAttemptAt: attempt, ErrorCode: ecode,
		Verified: info.Deploy.Verified, BlockedReason: optString(info.Blocked),
	}
}

// ListOnecBasesMachines — машины с 1С: назначенные базы и состояние прописывания; по SSH не ходит.
func (s *Server) ListOnecBasesMachines(ctx context.Context, req gen.ListOnecBasesMachinesRequestObject) (gen.ListOnecBasesMachinesResponseObject, error) {
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	if s.o.OneC == nil {
		return nil, errBasesDisabled
	}
	p := req.Params
	q := onec.Query{Limit: 100000}
	if p.Group != nil {
		if *p.Group == "" || utf8.RuneCountInString(*p.Group) > maxOnecText {
			return nil, &domain.FieldError{Field: "group", Reason: "ожидается непустая строка до 100 символов"}
		}
		q.Group = p.Group
	}
	if p.Q != nil {
		t := strings.TrimSpace(*p.Q)
		if t == "" || utf8.RuneCountInString(t) > maxOnecText {
			return nil, &domain.FieldError{Field: "q", Reason: "ожидается непустая строка до 100 символов"}
		}
		q.Text = strings.ToLower(t)
	}
	f := onecbases.Filter{}
	if p.State != nil {
		if !domain.ValidDeployState(string(*p.State)) {
			return nil, &domain.FieldError{Field: "state", Reason: "ожидается never, pending, applied, drift, failed или blocked"}
		}
		f.State = string(*p.State)
	}
	limit, err := domain.PageLimit(p.Limit)
	if err != nil {
		return nil, err
	}
	offset, err := domain.OffsetCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	rows, _, err := s.o.OneC.Machines(ctx, q)
	if err != nil {
		return nil, err
	}
	all, err := bs.Overview(ctx, rows, f)
	if err != nil {
		return nil, err
	}
	page, next := listPage(all, offset, limit)
	out := gen.OnecBasesMachineList{Items: make([]gen.OnecBasesMachine, 0, len(page)), NextCursor: next, BulkRunning: bs.BulkRunning()}
	for _, r := range page {
		applied, attempt, ecode := deployFields(r.Info)
		out.Items = append(out.Items, gen.OnecBasesMachine{
			Id: r.Machine.ID, Name: r.Machine.Name, Ip: r.Machine.IP, Group: r.Machine.Group, Online: r.Machine.Online,
			PlatformStatus: gen.OnecStatus(r.PlatformStatus), OsFamily: gen.OnecOSFamily(domain.ClassifyOS(r.OSName)),
			Assigned: toOnecBasesRefs(r.Assigned), SetHash: r.DesiredHash, DeployState: gen.OnecBasesDeployState(r.State),
			AppliedAt: applied, LastAttemptAt: attempt, ErrorCode: ecode, Verified: r.Deploy.Verified, BlockedReason: optString(r.Blocked),
		})
	}
	return newJSON(http.StatusOK, out)
}

// GetMachineOnecBasesAssigned — назначенные машине базы и состояние прописывания; по SSH не ходит.
func (s *Server) GetMachineOnecBasesAssigned(ctx context.Context, req gen.GetMachineOnecBasesAssignedRequestObject) (gen.GetMachineOnecBasesAssignedResponseObject, error) {
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	info, err := bs.Info(ctx, m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toOnecBasesAssigned(m.ID, info))
}

// baseIDs проверяет и нормализует список идентификаторов баз: UUID, без повторов, не больше предела.
func baseIDs(field string, ids []uuid.UUID) ([]string, error) {
	if len(ids) > domain.MaxBasesBulk {
		return nil, &domain.FieldError{Field: field, Reason: fmt.Sprintf("не больше %d баз", domain.MaxBasesBulk)}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		v := id.String()
		if !domain.ValidMachineID(v) {
			return nil, &domain.FieldError{Field: field, Reason: "ожидаются UUID"}
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out, nil
}

// machineIDList проверяет и нормализует список машин: UUID, без повторов, от 1 до предела.
func machineIDList(ids []string) ([]string, error) {
	if len(ids) < 1 || len(ids) > domain.MaxBasesBulk {
		return nil, &domain.FieldError{Field: "machine_ids", Reason: fmt.Sprintf("ожидается от 1 до %d машин", domain.MaxBasesBulk)}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !domain.ValidMachineID(id) {
			return nil, &domain.FieldError{Field: "machine_ids", Reason: "ожидаются UUID"}
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// PutMachineOnecBasesAssigned задаёт набор баз машины целиком; на ПК не пишет.
func (s *Server) PutMachineOnecBasesAssigned(ctx context.Context, req gen.PutMachineOnecBasesAssignedRequestObject) (gen.PutMachineOnecBasesAssignedResponseObject, error) {
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	ids, err := baseIDs("base_ids", req.Body.BaseIds)
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpPutOnecBasesAssigned, key: req.Params.IdempotencyKey, target: req.MachineId, body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBasesAssign, MachineID: req.MachineId, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		_, _, err = s.o.Store.SetMachineAssignments(ctx, req.MachineId, ids, a.Actor, s.o.Now().UTC(), func(added, removed int) domain.AuditRecord {
			a.Detail = fmt.Sprintf("назначено баз: добавлено %d, снято %d", added, removed)
			return a
		})
		if err != nil {
			return jsonResponse{}, err
		}
		info, err := bs.Info(ctx, machine)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toOnecBasesAssigned(machine.ID, info))
	})
}

// BulkAssignOnecBases добавляет и снимает назначения баз у нескольких машин; на ПК не пишет.
func (s *Server) BulkAssignOnecBases(ctx context.Context, req gen.BulkAssignOnecBasesRequestObject) (gen.BulkAssignOnecBasesResponseObject, error) {
	if _, err := s.bases(); err != nil {
		return nil, err
	}
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	machines, err := machineIDList(req.Body.MachineIds)
	if err != nil {
		return nil, err
	}
	var addRaw, removeRaw []uuid.UUID
	if req.Body.Add != nil {
		addRaw = *req.Body.Add
	}
	if req.Body.Remove != nil {
		removeRaw = *req.Body.Remove
	}
	add, err := baseIDs("add", addRaw)
	if err != nil {
		return nil, err
	}
	remove, err := baseIDs("remove", removeRaw)
	if err != nil {
		return nil, err
	}
	if len(add) == 0 && len(remove) == 0 {
		return nil, &domain.FieldError{Field: "body", Reason: "нужны add или remove"}
	}
	body := struct {
		Machines []string `json:"machines"`
		Add      []string `json:"add"`
		Remove   []string `json:"remove"`
	}{machines, add, remove}
	m := mutation{op: domain.OpBulkAssignOnecBases, key: req.Params.IdempotencyKey, target: "onec-bases", body: body,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBasesAssign, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.Store.BulkAssign(ctx, machines, add, remove, a.Actor, s.o.Now().UTC(), func(_ string, added, removed int) domain.AuditRecord {
			r := a
			r.Detail = fmt.Sprintf("назначено баз (массово): добавлено %d, снято %d", added, removed)
			return r
		})
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, gen.OnecBasesBulkAssignResult{Machines: res.Machines, Added: res.Added, Removed: res.Removed})
	})
}

// cfgPlan — план правки 1cestart.cfg для предпросмотра (общий, по SSH не ходит).
func cfgPlan(listPath string) []string {
	backup := listPath
	if i := strings.LastIndex(listPath, `\`); i > 0 {
		backup = listPath[:i]
	}
	return []string{
		`Общий файл настроек окна запуска: C:\ProgramData\1C\1CEStart\1cestart.cfg (папка создаётся установкой платформы).`,
		"В 1cestart.cfg добавляется строка CommonInfoBases=" + listPath + "; нет файла — он создаётся (UTF-8 с BOM). Остальное содержимое не меняется.",
		`Строка CommonInfoBases, записанная ранее в conf платформы (C:\Program Files\1cv8\conf), оттуда убирается: окно запуска её не читает.`,
		"Если в 1cestart.cfg уже задан другой общий список, применение отклоняется (common_list_conflict) и на ПК ничего не меняется.",
		"Файл списка пишется атомарно; предыдущие версии и оригинал 1cestart.cfg сохраняются в " + backup + `\backup.`,
		"Личные списки баз пользователей не затрагиваются; после применения нужен перезапуск 1С на ПК.",
	}
}

// PreviewMachineOnecBases показывает, что будет записано на ПК; по SSH не ходит.
func (s *Server) PreviewMachineOnecBases(ctx context.Context, req gen.PreviewMachineOnecBasesRequestObject) (gen.PreviewMachineOnecBasesResponseObject, error) {
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	pv, err := bs.Preview(ctx, m)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, gen.OnecBasesPreview{
		MachineId: m.ID, ListPath: pv.ListPath, Bases: pv.Bases, Content: pv.Content, ContentSha256: pv.ContentSHA256,
		CfgPlan: cfgPlan(pv.ListPath), Warnings: toOnecBasesWarnings(pv.Warnings),
	})
}

func (s *Server) basesWrite(ctx context.Context, key, actor, machineID, action string, op domain.Operation,
	do func(ctx context.Context, bs Bases, who remote.Who, m domain.Machine) (onecbases.Outcome, error)) (jsonResponse, error) {
	bs, err := s.bases()
	if err != nil {
		return jsonResponse{}, err
	}
	if err := domain.CheckActor(actor); err != nil {
		return jsonResponse{}, err
	}
	if err := machineIDOK(machineID); err != nil {
		return jsonResponse{}, err
	}
	m := mutation{op: op, key: key, target: machineID, body: struct{}{}, timeout: basesApplyTimeout,
		audit: domain.AuditRecord{Actor: actor, Action: action, MachineID: machineID, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, machineID)
		if err != nil {
			return jsonResponse{}, err
		}
		out, err := do(ctx, bs, whoFrom(a), machine)
		if err != nil {
			return jsonResponse{}, &remote.AuditedError{Err: err}
		}
		info, err := bs.Info(ctx, machine)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, gen.OnecBasesApplyResult{
			MachineId: machineID, Verified: out.Verified, Bases: out.Bases, ListChanged: out.ListChanged, CfgChanged: out.CfgChanged,
			Unchanged: out.Unchanged, RestartRequired: out.RestartRequired, Warnings: toOnecBasesWarnings(out.Warnings),
			DeployState: gen.OnecBasesDeployState(info.State),
		})
	})
}

// ApplyMachineOnecBases прописывает общий список баз на ПК (запись на машине).
func (s *Server) ApplyMachineOnecBases(ctx context.Context, req gen.ApplyMachineOnecBasesRequestObject) (gen.ApplyMachineOnecBasesResponseObject, error) {
	return s.basesWrite(ctx, req.Params.IdempotencyKey, req.Params.XActor, req.MachineId, domain.ActionOneCBasesApply, domain.OpApplyOnecBases,
		func(ctx context.Context, bs Bases, who remote.Who, m domain.Machine) (onecbases.Outcome, error) {
			return bs.Apply(ctx, who, m, false)
		})
}

// RemoveMachineOnecBases откатывает общий список баз на ПК (запись на машине).
func (s *Server) RemoveMachineOnecBases(ctx context.Context, req gen.RemoveMachineOnecBasesRequestObject) (gen.RemoveMachineOnecBasesResponseObject, error) {
	return s.basesWrite(ctx, req.Params.IdempotencyKey, req.Params.XActor, req.MachineId, domain.ActionOneCBasesRemove, domain.OpRemoveOnecBases,
		func(ctx context.Context, bs Bases, who remote.Who, m domain.Machine) (onecbases.Outcome, error) {
			return bs.Remove(ctx, who, m)
		})
}

// ApplyOnecBasesBulk запускает массовое применение в фоне.
func (s *Server) ApplyOnecBasesBulk(ctx context.Context, req gen.ApplyOnecBasesBulkRequestObject) (gen.ApplyOnecBasesBulkResponseObject, error) {
	bs, err := s.bases()
	if err != nil {
		return nil, err
	}
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	ids, err := machineIDList(req.Body.MachineIds)
	if err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpApplyOnecBasesBulk, key: req.Params.IdempotencyKey, target: "onec-bases", body: ids,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCBasesApply, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := bs.WriteAllowed(); err != nil {
			a.Result, a.Detail = domain.ResultDenied, "массовое применение: запрещено защитой"
			_ = s.o.Store.AppendAudit(ctx, a, s.o.Now())
			return jsonResponse{}, &remote.AuditedError{Err: err}
		}
		machines := make([]domain.Machine, 0, len(ids))
		for _, id := range ids {
			machine, err := s.o.Store.GetMachine(ctx, id)
			if err != nil {
				return jsonResponse{}, err
			}
			machines = append(machines, machine)
		}
		n, err := bs.ApplyBulk(whoFrom(a), machines)
		if err != nil {
			return jsonResponse{}, err
		}
		a.Detail = fmt.Sprintf("массовое применение баз запущено, машин %d", n)
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusAccepted, gen.RefreshStarted{Machines: n})
	})
}
