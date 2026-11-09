package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/onec"
)

// Контроль версий 1С (шаг 10.16a). GET-запросы читают только базу сервиса: ни по SMB, ни по SSH они не ходят. Ручная
// проверка (POST /v1/onec/check) читает каталог обменки по SMB и ничего на ней не меняет.

// OneC — контроль версий 1С (реализация — onec.Service).
type OneC interface {
	Configured() bool
	Overview(ctx context.Context) (onec.Overview, error)
	Machines(ctx context.Context, q onec.Query) ([]onec.Row, int, error)
	Check(ctx context.Context, requestID string) (onec.Outcome, error)
}

// disabledOneC — контроль версий не подключён: функция выключена.
type disabledOneC struct{}

func (disabledOneC) Configured() bool { return false }
func (disabledOneC) Overview(context.Context) (onec.Overview, error) {
	return onec.Overview{}, nil
}
func (disabledOneC) Machines(context.Context, onec.Query) ([]onec.Row, int, error) {
	return nil, 0, nil
}
func (disabledOneC) Check(context.Context, string) (onec.Outcome, error) {
	return onec.Outcome{}, onec.ErrNotConfigured
}

// checkOnecTimeout — срок ручной проверки обменки: соединение и чтение каталога по SMB.
const checkOnecTimeout = 2 * time.Minute

// maxOnecText — предел фильтров group и q.
const maxOnecText = 100

// GetOnec — эталон и сводка по машинам.
func (s *Server) GetOnec(ctx context.Context, _ gen.GetOnecRequestObject) (gen.GetOnecResponseObject, error) {
	ov, err := s.o.OneC.Overview(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.OnecInfo{
		Configured: ov.Configured, CheckIntervalSeconds: seconds(ov.Interval),
		AutoCheckPausedReason: optString(ov.PausedReason),
		Summary: gen.OnecSummary{Total: ov.Summary.Total, Current: ov.Summary.Current, Outdated: ov.Summary.Outdated,
			Ahead: ov.Summary.Ahead, NoData: ov.Summary.NoData, None: ov.Summary.None},
	}
	if ov.Reference != nil {
		r := toOnecReference(*ov.Reference)
		out.Reference = &r
		if err := s.addManifest(ctx, &out, ov.Reference.Version); err != nil {
			return nil, err
		}
	}
	active, err := s.o.OneCUpdate.ActiveCount(ctx)
	if err != nil {
		return nil, err
	}
	out.ActiveUpdates = &active
	return newJSON(http.StatusOK, out)
}

// addManifest добавляет состояние манифеста эталонной версии (из базы).
func (s *Server) addManifest(ctx context.Context, out *gen.OnecInfo, version string) error {
	if version == "" {
		return nil
	}
	man, ok, err := s.o.OneCUpdate.Manifest(ctx, version)
	if err != nil || !ok {
		return err
	}
	m := toOnecManifest(man)
	out.Manifest = &m
	return nil
}

func toOnecReference(r domain.OneCReference) gen.OnecReference {
	return gen.OnecReference{
		Version: optString(r.Version), SourceRelPath: optString(r.SourceRelPath), SourceKind: optString(r.SourceKind),
		DetectedAt: formatOptTime(r.DetectedAt), PreviousVersion: optString(r.PreviousVersion),
		CheckedAt: formatOptTime(r.CheckedAt), Stale: r.Stale, ErrorCode: optString(r.ErrorCode),
	}
}

// ListOnecMachines — версии 1С на машинах и статусы; ответственных в выдаче нет.
func (s *Server) ListOnecMachines(ctx context.Context, req gen.ListOnecMachinesRequestObject) (gen.ListOnecMachinesResponseObject, error) {
	p := req.Params
	q := onec.Query{}
	if p.Status != nil {
		if !domain.ValidOneCStatus(string(*p.Status)) {
			return nil, &domain.FieldError{Field: "status", Reason: "ожидается current, outdated, ahead, no_data или none"}
		}
		q.Status = string(*p.Status)
	}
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
	q.IncludeNone = p.IncludeNone != nil && *p.IncludeNone
	var err error
	if q.Limit, err = domain.PageLimit(p.Limit); err != nil {
		return nil, err
	}
	if q.Offset, err = domain.OffsetCursor(p.Cursor); err != nil {
		return nil, err
	}
	rows, next, err := s.o.OneC.Machines(ctx, q)
	if err != nil {
		return nil, err
	}
	jobs, err := s.o.OneCUpdate.LatestJobs(ctx)
	if err != nil {
		return nil, err
	}
	blocker, err := s.o.OneCUpdate.InstallBlocker(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.OnecMachineList{Items: make([]gen.OnecMachine, 0, len(rows))}
	if next > 0 {
		c := strconv.Itoa(next)
		out.NextCursor = &c
	}
	for _, r := range rows {
		item := gen.OnecMachine{
			Id: r.Machine.ID, Name: r.Machine.Name, Ip: r.Machine.IP, Group: r.Machine.Group, Online: r.Machine.Online,
			Status: gen.OnecStatus(r.Class.Status), StatusReason: optString(r.Class.Reason),
			SoftwareCollectedAt: formatOptTime(r.CollectedAt), Installed: make([]gen.OnecInstall, 0, len(r.Installed)),
			OsFamily: gen.OnecOSFamily(domain.ClassifyOS(r.OSName)), OsCaption: optString(domain.OSCaption(r.OSName)),
		}
		if r.Class.Status == domain.OneCNone {
			item.InstallBlockedReason = optString(blocker(r.Machine, r.OSName))
		}
		if j, ok := jobs[r.Machine.ID]; ok {
			lj := toOnecJob(j)
			item.LastUpdate = &lj
		}
		for _, in := range r.Installed {
			item.Installed = append(item.Installed, gen.OnecInstall{Version: in.Version.String(), Arch: gen.OnecInstallArch(in.Arch)})
		}
		out.Items = append(out.Items, item)
	}
	return newJSON(http.StatusOK, out)
}

// CheckOnec — проверка обменки сейчас (только чтение). Результат пишется в аудит (ok/error и код причины).
func (s *Server) CheckOnec(ctx context.Context, req gen.CheckOnecRequestObject) (gen.CheckOnecResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	m := mutation{op: domain.OpCheckOnec, key: req.Params.IdempotencyKey, target: "onec", body: struct{}{},
		timeout: checkOnecTimeout,
		audit:   domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCCheck, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		res, err := s.o.OneC.Check(ctx, a.RequestID)
		if errors.Is(err, onec.ErrNotConfigured) {
			return jsonResponse{}, &conflictError{detail: "контроль версий 1С не настроен: заданы не все PC_ADMIN_SMB_* и PC_ADMIN_1C_SHARE_*"}
		}
		if err != nil {
			return jsonResponse{}, err
		}
		if res.ErrorCode != "" {
			a.Result, a.Detail = domain.ResultError, res.ErrorCode
		}
		if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, gen.OnecCheck{Ok: res.ErrorCode == "", ErrorCode: optString(res.ErrorCode),
			Reference: toOnecReference(res.Reference)})
	})
}
