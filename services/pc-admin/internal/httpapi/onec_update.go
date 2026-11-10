package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Обновление платформы 1С на машинах (шаг 10.16b). Чтение (GET) идёт из базы; проверка готовности (…/onec/preflight)
// читает состояние машины по SSH (команда чтения). Запрос на обновление (POST) — запись на машине: после защиты и
// проверок ставит задачу в очередь, дальше задача идёт в фоне (пакет onecupdate).

// OneCUpdater — обновление платформы 1С (реализация — onecupdate.Service).
type OneCUpdater interface {
	Preflight(ctx context.Context, m domain.Machine, stageOnly bool) (onecupdate.Preflight, error)
	PreflightKind(ctx context.Context, m domain.Machine, stageOnly bool, want domain.JobKind) (onecupdate.Preflight, error)
	InstallBlocker(ctx context.Context) (func(m domain.Machine, osName string) string, error)
	Request(ctx context.Context, who remote.Who, m domain.Machine, stageOnly bool) (onecupdate.Accepted, error)
	Job(ctx context.Context, id string) (domain.Job, error)
	LatestJob(ctx context.Context, machineID string) (domain.Job, bool, error)
	LatestJobs(ctx context.Context) (map[string]domain.Job, error)
	Jobs(ctx context.Context, state domain.JobState, limit, offset int) ([]domain.Job, error)
	ActiveCount(ctx context.Context) (int, error)
	Manifest(ctx context.Context, version string) (domain.Manifest, bool, error)
}

// disabledUpdater — обновление не подключено (контроль версий 1С не настроен).
type disabledUpdater struct{}

func (disabledUpdater) Preflight(context.Context, domain.Machine, bool) (onecupdate.Preflight, error) {
	return onecupdate.Preflight{FreeBytes: -1, Checks: []domain.PreflightCheck{{Code: domain.UpdErrNotConfigured}}}, nil
}
func (disabledUpdater) PreflightKind(context.Context, domain.Machine, bool, domain.JobKind) (onecupdate.Preflight, error) {
	return onecupdate.Preflight{FreeBytes: -1, Checks: []domain.PreflightCheck{{Code: domain.UpdErrNotConfigured}}}, nil
}
func (disabledUpdater) InstallBlocker(context.Context) (func(domain.Machine, string) string, error) {
	return func(domain.Machine, string) string { return "reference_unknown" }, nil
}
func (disabledUpdater) Request(context.Context, remote.Who, domain.Machine, bool) (onecupdate.Accepted, error) {
	return onecupdate.Accepted{}, &onecupdate.RefusedError{Code: domain.UpdErrNotConfigured}
}
func (disabledUpdater) Job(context.Context, string) (domain.Job, error) {
	return domain.Job{}, store.ErrNotFound
}
func (disabledUpdater) LatestJob(context.Context, string) (domain.Job, bool, error) {
	return domain.Job{}, false, nil
}
func (disabledUpdater) LatestJobs(context.Context) (map[string]domain.Job, error) { return nil, nil }
func (disabledUpdater) Jobs(context.Context, domain.JobState, int, int) ([]domain.Job, error) {
	return nil, nil
}
func (disabledUpdater) ActiveCount(context.Context) (int, error) { return 0, nil }
func (disabledUpdater) Manifest(context.Context, string) (domain.Manifest, bool, error) {
	return domain.Manifest{}, false, nil
}

// onecRequestTimeout — срок запроса на обновление: свежее чтение состояния машины по SSH и постановка в очередь.
const onecRequestTimeout = 2 * time.Minute

// noUpdateError — у машины не было задач обновления (404).
type noUpdateError struct{}

func (noUpdateError) Error() string {
	return "у машины нет задач обновления 1С"
}

// GetMachineOnecPreflight — проверка готовности машины к обновлению. Читает состояние машины по SSH (только
// чтение), режимом записи не ограничена, в аудит не пишется.
func (s *Server) GetMachineOnecPreflight(ctx context.Context, req gen.GetMachineOnecPreflightRequestObject) (gen.GetMachineOnecPreflightResponseObject, error) {
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	var want domain.JobKind
	if p := req.Params.Kind; p != nil {
		if want = domain.JobKind(*p); !domain.ValidJobKind(string(want)) {
			return nil, &domain.FieldError{Field: "kind", Reason: "ожидается update или install"}
		}
	}
	pf, err := s.o.OneCUpdate.PreflightKind(ctx, m, false, want)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, toOnecPreflight(m.ID, pf))
}

func toOnecPreflight(machineID string, pf onecupdate.Preflight) gen.OnecPreflight {
	kind := pf.Kind
	if kind == "" {
		kind = domain.KindUpdate
	}
	out := gen.OnecPreflight{MachineId: machineID, Kind: gen.OnecJobKind(kind), Version: optString(pf.Version), Ready: pf.Ready, AlreadyCurrent: pf.AlreadyCurrent,
		Checks: make([]gen.OnecPreflightCheck, 0, len(pf.Checks)), RequiredFreeBytes: pf.RequiredFreeBytes}
	if pf.DistributionBytes > 0 {
		out.DistributionBytes = &pf.DistributionBytes
	}
	if pf.FreeBytes >= 0 {
		out.FreeBytes = &pf.FreeBytes
	}
	for _, c := range pf.Checks {
		item := gen.OnecPreflightCheck{Code: c.Code, Ok: c.OK}
		if c.Detail != "" {
			d := &c.Detail
			item.Detail = &d
		}
		out.Checks = append(out.Checks, item)
	}
	return out
}

// GetMachineOnecUpdate — последняя задача обновления машины (из базы).
func (s *Server) GetMachineOnecUpdate(ctx context.Context, req gen.GetMachineOnecUpdateRequestObject) (gen.GetMachineOnecUpdateResponseObject, error) {
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	if _, err := s.o.Store.GetMachine(ctx, req.MachineId); err != nil {
		return nil, err
	}
	j, ok, err := s.o.OneCUpdate.LatestJob(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, noUpdateError{}
	}
	return newJSON(http.StatusOK, toOnecJob(j))
}

// ListOnecUpdates — задачи обновления, новые сверху (из базы).
func (s *Server) ListOnecUpdates(ctx context.Context, req gen.ListOnecUpdatesRequestObject) (gen.ListOnecUpdatesResponseObject, error) {
	var state domain.JobState
	if p := req.Params.State; p != nil {
		if state = domain.JobState(*p); !domain.ValidJobState(string(state)) {
			return nil, &domain.FieldError{Field: "state", Reason: "ожидается queued, running, succeeded, failed или unknown"}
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
	jobs, err := s.o.OneCUpdate.Jobs(ctx, state, limit+1, offset)
	if err != nil {
		return nil, err
	}
	out := gen.OnecUpdateList{Items: make([]gen.OnecUpdateJob, 0, min(len(jobs), limit))}
	if len(jobs) > limit {
		jobs = jobs[:limit]
		c := strconv.Itoa(offset + limit)
		out.NextCursor = &c
	}
	for _, j := range jobs {
		out.Items = append(out.Items, toOnecJob(j))
	}
	return newJSON(http.StatusOK, out)
}

// UpdateMachineOnec — запрос на обновление платформы 1С на машине (запись на машине).
func (s *Server) UpdateMachineOnec(ctx context.Context, req gen.UpdateMachineOnecRequestObject) (gen.UpdateMachineOnecResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if err := machineIDOK(req.MachineId); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "ожидается тело запроса"}
	}
	stageOnly := req.Body.StageOnly != nil && *req.Body.StageOnly
	body := struct {
		StageOnly bool `json:"stage_only"`
	}{stageOnly}
	m := mutation{op: domain.OpUpdateOnec, key: req.Params.IdempotencyKey, target: req.MachineId, body: body, timeout: onecRequestTimeout,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionOneCUpdate, MachineID: req.MachineId, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		acc, err := s.o.OneCUpdate.Request(ctx, whoFrom(a), machine, stageOnly)
		if err != nil {
			return jsonResponse{}, err
		}
		if acc.Current {
			a.Detail = "уже установлена эталонная версия " + acc.Version
			if err := s.o.Store.AppendAudit(ctx, a, s.o.Now()); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusOK, gen.OnecUpdateCurrent{Status: gen.AlreadyCurrent, Version: acc.Version})
		}
		return newJSON(http.StatusAccepted, toOnecJob(acc.Job))
	})
}

func toOnecJob(j domain.Job) gen.OnecUpdateJob {
	return gen.OnecUpdateJob{
		Id: j.ID, MachineId: j.MachineID, Kind: gen.OnecJobKind(jobKind(j)), Version: j.Version, Mode: gen.OnecUpdateJobMode(j.Mode), State: gen.OnecUpdateState(j.State),
		Phase: gen.OnecUpdatePhase(j.Phase), CreatedAt: j.CreatedAt.UTC(), StartedAt: formatOptTime(j.StartedAt),
		FinishedAt: formatOptTime(j.FinishedAt), ExitCode: j.ExitCode, ErrorCode: optString(j.ErrorCode), Warning: optString(j.Warning),
		RebootRequired: j.RebootRequired, Verified: j.Verified, Actor: j.Actor,
	}
}

// jobKind — вид задачи; пустой (запись без вида) — update.
func jobKind(j domain.Job) domain.JobKind {
	if j.Kind == "" {
		return domain.KindUpdate
	}
	return j.Kind
}

func toOnecManifest(m domain.Manifest) gen.OnecManifest {
	return gen.OnecManifest{Version: m.Version, State: gen.OnecManifestState(m.State), ErrorCode: optString(m.ErrorCode), Files: m.Files,
		Bytes: m.Bytes, BuiltAt: formatOptTime(m.BuiltAt)}
}

// refusalDetails — пояснения к кодам отказа 409 (без значений и имён).
var refusalDetails = map[string]string{
	domain.UpdErrReferenceUnknown:       "эталонная версия 1С ещё не определена: проверьте обменку",
	domain.UpdErrManifestNotReady:       "манифест дистрибутива не готов: хэши файлов эталонной версии ещё не рассчитаны или расчёт не удался",
	domain.UpdErrSMBAuthFailed:          "учётная запись обменки не принята: работа с обменкой остановлена до ручной проверки",
	domain.UpdErrSMBCredentialsConflict: "на машине уже есть подключение к этому серверу под другой учётной записью",
	domain.UpdErrMachineOffline:         "машина не в сети по последнему опросу",
	domain.UpdErrApplicationRunning:     "на машине запущен клиент 1С",
	domain.UpdErrDiskSpace:              "на системном диске машины не хватает места",
	domain.UpdErrInstallerBusy:          "на машине выполняется другая установка",
	domain.UpdErrServerPresent:          "на машине работает сервер 1С: сервис его не трогает",
	domain.UpdErrUnsupportedOS:          "ОС машины не поддерживается: нужна 64-разрядная Windows с командлетом New-SmbMapping",
	domain.UpdErrInProgress:             "у машины уже есть задача обновления",
	domain.UpdErrUnknownUnresolved:      "исход предыдущей задачи неизвестен: обновите список ПО машины и проверьте её состояние",
	domain.UpdErrNotConfigured:          "контроль версий 1С не настроен",
	domain.UpdErrServerOS:               "серверная ОС: установка 1С с нуля через панель заблокирована (PC_ADMIN_1C_ALLOW_SERVER_OS)",
	domain.UpdErrOSUnknown:              "ОС машины неизвестна: обновите состояние машины",
	domain.UpdErrAlreadyPresent:         "1С на ПК уже есть; обновите список ПО и повторите",
	domain.UpdErrKindMismatch:           "вид задачи не совпадает с состоянием машины",
}

// refusalSpec — ответ 409 с кодом причины (поле code) и пояснением.
func refusalSpec(code string) spec {
	d := refusalDetails[code]
	if d == "" {
		d = "обновление не начато: " + code
	}
	return spec{status: http.StatusConflict, code: problem.Code(code), title: "Обновление не начато", detail: d}
}

// strictBodyRule — путь и допустимые поля тела: версию, пути, значения баз и учётные данные вызывающий не задаёт.
type strictBodyRule struct {
	re     *regexp.Regexp
	fields []string
}

var strictBodyRules = []strictBodyRule{
	{regexp.MustCompile(`^/v1/machines/[^/]+/onec/update$`), []string{"stage_only"}},
	{regexp.MustCompile(`^/v1/machines/[^/]+/onec/bases/(apply|remove)$`), nil},
	{regexp.MustCompile(`^/v1/machines/[^/]+/onec/bases/assigned$`), []string{"base_ids"}},
	{regexp.MustCompile(`^/v1/onec/bases/assignments/bulk$`), []string{"machine_ids", "add", "remove"}},
	{regexp.MustCompile(`^/v1/onec/bases/apply$`), []string{"machine_ids"}},
}

// strictOnecBody отклоняет тело запроса с полями вне списка правила (обновление 1С, назначение и применение баз).
// Сгенерированный сервер лишние поля не отклоняет, поэтому проверка здесь.
func (s *Server) strictOnecBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rule *strictBodyRule
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			for i := range strictBodyRules {
				if strictBodyRules[i].re.MatchString(r.URL.Path) {
					rule = &strictBodyRules[i]
					break
				}
			}
		}
		if rule == nil {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			s.requestError(w, r, err)
			return
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err == nil {
			for name := range fields {
				if !slices.Contains(rule.fields, name) {
					problem.ValidationFailed(w, r, "тело запроса: недопустимое поле (версия, пути, значения баз и учётные данные не принимаются)")
					return
				}
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		next.ServeHTTP(w, r)
	})
}
