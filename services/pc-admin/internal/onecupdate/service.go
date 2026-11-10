// Package onecupdate — обновление платформы 1С на машинах (шаг 10.16b): расчёт манифеста целостности эталонной
// версии, проверка готовности машины, очередь задач и их выполнение (копирование с обменки, установка, сверка).
// Версия всегда эталонная (onec_reference); версию, пути и учётные данные вызывающий не задаёт. На обменке пакет только
// читает, на машинах — через команды каталога pc-admin.
package onecupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/smbshare"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Метрики (метки низкой кардинальности: режим и итог; имён машин и версий нет).
const (
	metricJobs   = "pc_admin_onec_update_jobs_total"
	metricActive = "pc_admin_onec_update_jobs_active"
)

// Периоды цикла по умолчанию.
const (
	defaultTick = 2 * time.Second
	defaultPoll = 10 * time.Second
)

// RefusedError — обновление не начато: причина — код из domain.UpdErr* (в HTTP — 409 conflict с этим кодом).
type RefusedError struct{ Code string }

func (e *RefusedError) Error() string { return "обновление 1С не начато: " + e.Code }

// Store — что сервису нужно из базы (реализация — store.Store).
type Store interface {
	GetOneCReference(ctx context.Context) (domain.OneCReference, bool, error)
	GetManifest(ctx context.Context, version string) (domain.Manifest, bool, error)
	LoadManifestFiles(ctx context.Context, version string) ([]domain.ManifestFile, error)
	BeginManifest(ctx context.Context, version string, sourceMTime *time.Time) error
	SaveManifestReady(ctx context.Context, version string, files []domain.ManifestFile, at time.Time) error
	SaveManifestFailed(ctx context.Context, version, code string, sourceMTime *time.Time, at time.Time) error

	CreateJob(ctx context.Context, j domain.Job, a domain.AuditRecord, now time.Time) error
	GetJob(ctx context.Context, id string) (domain.Job, error)
	LatestJob(ctx context.Context, machineID string) (domain.Job, bool, error)
	ListLatestJobs(ctx context.Context) (map[string]domain.Job, error)
	ListJobs(ctx context.Context, state domain.JobState, limit, offset int) ([]domain.Job, error)
	JobsInStates(ctx context.Context, states ...domain.JobState) ([]domain.Job, error)
	CountActiveJobs(ctx context.Context) (int, error)
	ClaimQueuedJobs(ctx context.Context, n int, now time.Time) ([]domain.Job, error)
	UpdateJob(ctx context.Context, j domain.Job, audit *domain.AuditRecord, now time.Time) error

	GetMachine(ctx context.Context, id string) (domain.Machine, error)
	GetSoftwareState(ctx context.Context, machineID string) (domain.SoftwareState, error)
	GetStatus(ctx context.Context, machineID string) (domain.MachineStatus, bool, error)
	ListOneCSoftware(ctx context.Context) (map[string][]domain.SoftwareItem, error)
}

// Remote — SSH-вызовы на машине (реализация — remote.Service).
type Remote interface {
	OnecPreflight(ctx context.Context, m domain.Machine, kind domain.JobKind) (domain.PreflightFacts, error)
	OnecJobStatus(ctx context.Context, m domain.Machine, jobID, stagingDir string) (domain.RemoteJobStatus, error)
	OnecStage(ctx context.Context, m domain.Machine, params map[string]any, timeout time.Duration) (domain.CommandResult, error)
	OnecInstallStart(ctx context.Context, m domain.Machine, params map[string]any) (domain.CommandResult, error)
	OnecCleanup(ctx context.Context, m domain.Machine, params map[string]any) (domain.CommandResult, error)
	RefreshSoftware(ctx context.Context, who remote.Who, m domain.Machine) (domain.SoftwareState, error)
}

// Share — обменка и её предохранитель (реализация — onec.Service).
type Share interface {
	Configured() bool
	PausedReason() string
	ReportAuthFailure(ctx context.Context, requestID string)
	Config() config.OneC
	ShareParams() smbshare.Params
	Dialer() smbshare.Dialer
}

// Options — зависимости сервиса.
type Options struct {
	Store  Store
	Remote Remote
	Share  Share
	Guard  domain.Guard
	// Update — настройки обновления (config.OneC.Update).
	Update  config.OneCUpdate
	Metrics *metrics.Registry
	Logger  *slog.Logger
	// Now — часы; nil — time.Now.
	Now func() time.Time
	// TickEvery — как часто цикл берёт задачи из очереди (0 — 2 с); PollEvery — как часто спрашивает ход установки (0 — 10 с).
	TickEvery, PollEvery time.Duration
	// NewID возвращает идентификатор задачи (32 hex); nil — случайный.
	NewID func() string
	// AfterInstall вызывается после успешной установки или обновления с проверенной версией (шаг 10.17b: прописывание
	// баз 1С, назначенных машине). Результат установки он не меняет. nil — не вызывается.
	AfterInstall func(ctx context.Context, who remote.Who, machineID string)
}

// Service — обновление платформы 1С. Безопасен для горутин.
type Service struct {
	o  Options
	wg sync.WaitGroup
	// active — сколько задач выполняется в этом процессе.
	active atomic.Int64
	// manifestMu — расчёт манифеста идёт по одному.
	manifestMu sync.Mutex
}

// New создаёт сервис.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Remote == nil || o.Share == nil || o.Metrics == nil || o.Logger == nil {
		return nil, errors.New("onecupdate: не заданы зависимости")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.TickEvery <= 0 {
		o.TickEvery = defaultTick
	}
	if o.PollEvery <= 0 {
		o.PollEvery = defaultPoll
	}
	if o.NewID == nil {
		o.NewID = randomID
	}
	o.Metrics.Counter(metricJobs, "Задачи обновления и установки платформы 1С по виду, режиму и итогу.", "kind", "mode", "result")
	o.Metrics.Gauge(metricActive, "Задачи обновления платформы 1С в очереди и в работе.")
	return &Service{o: o}, nil
}

// Wait дожидается завершения запущенных задач (для тестов и остановки).
func (s *Service) Wait() { s.wg.Wait() }

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("onecupdate: нет случайных чисел: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// Preflight — результат проверки готовности машины к обновлению.
type Preflight struct {
	// Kind — вид задачи, определённый по состоянию машины (none → install, иначе update).
	Kind    domain.JobKind
	Version string
	// Ready — все проверки пройдены, обновление можно начинать.
	Ready bool
	// AlreadyCurrent — на машине уже стоит эталонная версия (по сохранённому списку ПО).
	AlreadyCurrent bool
	Checks         []domain.PreflightCheck
	// Размеры в байтах; FreeBytes == -1 — не прочитано (машина не опрошена).
	DistributionBytes, RequiredFreeBytes, FreeBytes int64
}

// Reason — код первой непройденной проверки; пусто — готова.
func (p Preflight) Reason() string {
	if c, bad := domain.FirstFailed(p.Checks); bad {
		return c.Code
	}
	return ""
}

// Preflight проверяет готовность машины: эталон и манифест, предохранитель обменки, машина онлайн по последнему
// опросу, активные задачи и состояние
// самой машины (команда onec_preflight, только чтение; нет связи — ошибка *remote.RunError). stageOnly — для
// копирования без установки проверяются только ОС и место на диске. Машина без способа входа — remote.ErrNotConfigured.
func (s *Service) Preflight(ctx context.Context, m domain.Machine, stageOnly bool) (Preflight, error) {
	return s.PreflightKind(ctx, m, stageOnly, "")
}

// PreflightKind — Preflight с проверкой вида: want не пуст и не совпадает с определённым по состоянию машины — проверка
// kind_mismatch не пройдена.
func (s *Service) PreflightKind(ctx context.Context, m domain.Machine, stageOnly bool, want domain.JobKind) (Preflight, error) {
	out := Preflight{FreeBytes: -1}
	if !s.o.Share.Configured() {
		out.Checks = []domain.PreflightCheck{{Code: domain.UpdErrNotConfigured}}
		return out, nil
	}
	checks, dist, err := s.serviceChecks(ctx, m, want, &out)
	if err != nil {
		return Preflight{}, err
	}
	out.Checks, out.DistributionBytes = checks, dist
	out.RequiredFreeBytes = domain.RequiredFreeBytes(dist)
	if _, bad := domain.FirstFailed(checks); bad || (out.AlreadyCurrent && !stageOnly) {
		return out, nil
	}
	facts, err := s.o.Remote.OnecPreflight(ctx, m, out.Kind)
	if err != nil {
		return Preflight{}, err
	}
	out.FreeBytes = facts.FreeBytes
	out.Checks = append(out.Checks, machineChecks(facts, out.RequiredFreeBytes, stageOnly, out.Kind)...)
	out.Ready = true
	if _, bad := domain.FirstFailed(out.Checks); bad {
		out.Ready = false
	}
	return out, nil
}

// machineChecks — проверки по фактам машины; при копировании без установки — только ОС и место (остальное мешает
// установке, но не копированию файлов).
func machineChecks(f domain.PreflightFacts, required int64, stageOnly bool, kind domain.JobKind) []domain.PreflightCheck {
	all := f.ChecksFor(kind, required)
	if !stageOnly {
		return all
	}
	keep := make([]domain.PreflightCheck, 0, len(all))
	for _, c := range all {
		if c.Code == domain.UpdErrUnsupportedOS || c.Code == domain.UpdErrDiskSpace || c.Code == domain.UpdErrAlreadyPresent {
			keep = append(keep, c)
		}
	}
	return keep
}

// serviceChecks — проверки, не требующие входа на машину. Наполняет out.Version и out.AlreadyCurrent.
func (s *Service) serviceChecks(ctx context.Context, m domain.Machine, want domain.JobKind, out *Preflight) ([]domain.PreflightCheck, int64, error) {
	var checks []domain.PreflightCheck
	add := func(code string, ok bool) { checks = append(checks, domain.PreflightCheck{Code: code, OK: ok}) }
	ref, ok, err := s.o.Store.GetOneCReference(ctx)
	if err != nil {
		return nil, 0, err
	}
	if out.Kind, err = s.kindOf(ctx, m); err != nil {
		return nil, 0, err
	}
	known := ok && ref.Version != ""
	add(domain.UpdErrReferenceUnknown, known)
	if !known {
		return checks, 0, nil
	}
	out.Version = ref.Version
	if want != "" {
		add(domain.UpdErrKindMismatch, want == out.Kind)
	}
	if out.Kind == domain.KindInstall {
		fam, err := s.osFamily(ctx, m.ID)
		if err != nil {
			return nil, 0, err
		}
		add(domain.UpdErrOSUnknown, fam != domain.OSUnknown)
		add(domain.UpdErrServerOS, fam != domain.OSServer || s.o.Update.AllowServerOS)
	}
	man, found, err := s.o.Store.GetManifest(ctx, ref.Version)
	if err != nil {
		return nil, 0, err
	}
	add(domain.UpdErrManifestNotReady, found && man.Ready())
	add(domain.UpdErrSMBAuthFailed, s.o.Share.PausedReason() == "")
	add(domain.UpdErrMachineOffline, m.Online == nil || *m.Online)
	busy, unresolved, err := s.jobBlocks(ctx, m.ID)
	if err != nil {
		return nil, 0, err
	}
	add(domain.UpdErrInProgress, !busy)
	add(domain.UpdErrUnknownUnresolved, !unresolved)
	if out.AlreadyCurrent, err = s.alreadyCurrent(ctx, m.ID, ref.Version); err != nil {
		return nil, 0, err
	}
	return checks, man.Bytes, nil
}

// jobBlocks — у машины есть активная задача (busy) или последняя задача закончилась неизвестным исходом, а список ПО
// после неё не обновлялся (unresolved): сначала надо прочитать фактическое состояние машины (стандарт §4.3).
func (s *Service) jobBlocks(ctx context.Context, machineID string) (busy, unresolved bool, err error) {
	j, ok, err := s.o.Store.LatestJob(ctx, machineID)
	if err != nil || !ok {
		return false, false, err
	}
	switch {
	case j.Active():
		return true, false, nil
	case j.State != domain.JobUnknown:
		return false, false, nil
	}
	st, err := s.o.Store.GetSoftwareState(ctx, machineID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, false, err
	}
	fresh := st.CollectedAt != nil && j.FinishedAt != nil && st.CollectedAt.After(*j.FinishedAt)
	return false, !fresh, nil
}

// kindOf определяет вид задачи по сохранённому состоянию машины: платформы 1С нет (статус none) — установка с нуля,
// иначе обновление. Вид клиент не задаёт. Машина без свежего снимка ПО (no_data) установкой с нуля не считается.
func (s *Service) kindOf(ctx context.Context, m domain.Machine) (domain.JobKind, error) {
	cls, err := s.classify(ctx, m.ID)
	if err != nil {
		return "", err
	}
	if cls.Status == domain.OneCNone {
		return domain.KindInstall, nil
	}
	return domain.KindUpdate, nil
}

// classify вычисляет статус машины так же, как контроль версий 1С (по сохранённому списку ПО и эталону).
func (s *Service) classify(ctx context.Context, machineID string) (domain.OneCClass, error) {
	var refVer *domain.OneCVersion
	if ref, ok, err := s.o.Store.GetOneCReference(ctx); err != nil {
		return domain.OneCClass{}, err
	} else if ok {
		if v, vok := ref.ParsedVersion(); vok {
			refVer = &v
		}
	}
	st, err := s.o.Store.GetSoftwareState(ctx, machineID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return domain.OneCClass{}, err
	}
	items, err := s.o.Store.ListOneCSoftware(ctx)
	if err != nil {
		return domain.OneCClass{}, err
	}
	return domain.ClassifyOneC(refVer, domain.OneCInstalls(items[machineID]), st.CollectedAt, st.ErrorCode), nil
}

// osFamily — семейство ОС машины по последнему снимку состояния (нет снимка — unknown).
func (s *Service) osFamily(ctx context.Context, machineID string) (domain.OSFamily, error) {
	st, ok, err := s.o.Store.GetStatus(ctx, machineID)
	if err != nil || !ok || st.System == nil {
		return domain.OSUnknown, err
	}
	return domain.ClassifyOS(st.System.OS.Name), nil
}

// InstallBlocker возвращает функцию «почему установка с нуля на машине недоступна» (пусто — доступна); общие данные
// (эталон, манифест, предохранитель обменки) читаются один раз. Порядок причин: серверная или неизвестная ОС, машина не
// в сети, защита записи, эталон, манифест, предохранитель обменки.
func (s *Service) InstallBlocker(ctx context.Context) (func(m domain.Machine, osName string) string, error) {
	ref, ok, err := s.o.Store.GetOneCReference(ctx)
	if err != nil {
		return nil, err
	}
	refKnown := s.o.Share.Configured() && ok && ref.Version != ""
	manReady := false
	if refKnown {
		man, found, err := s.o.Store.GetManifest(ctx, ref.Version)
		if err != nil {
			return nil, err
		}
		manReady = found && man.Ready()
	}
	paused := s.o.Share.Configured() && s.o.Share.PausedReason() != ""
	return func(m domain.Machine, osName string) string {
		switch fam := domain.ClassifyOS(osName); {
		case fam == domain.OSUnknown:
			return "os_unknown"
		case fam == domain.OSServer && !s.o.Update.AllowServerOS:
			return "server_os"
		case m.Online != nil && !*m.Online:
			return "offline"
		case s.o.Guard.Mode() != domain.WriteAll:
			return "write_mode_off"
		case m.ReadOnly:
			return "read_only"
		case !refKnown:
			return "reference_unknown"
		case !manReady:
			return "manifest_not_ready"
		case paused:
			return "smb_paused"
		}
		return ""
	}, nil
}

// alreadyCurrent — в сохранённом списке ПО машины есть эталонная версия.
func (s *Service) alreadyCurrent(ctx context.Context, machineID, version string) (bool, error) {
	ref, ok := domain.ParseOneCVersion(version)
	if !ok {
		return false, nil
	}
	items, err := s.o.Store.ListOneCSoftware(ctx)
	if err != nil {
		return false, err
	}
	for _, in := range domain.OneCInstalls(items[machineID]) {
		if in.Version == ref {
			return true, nil
		}
	}
	return false, nil
}

// Accepted — итог запроса на обновление.
type Accepted struct {
	// Current — эталонная версия уже стоит: задача не создавалась.
	Current bool
	Version string
	Job     domain.Job
}

// Request ставит обновление машины в очередь. Порядок: защита записи → проверка готовности (в том числе свежее
// чтение состояния машины) → задача и запись аудита «начато» в одной транзакции. Отказ — *RefusedError с кодом
// причины или *domain.GuardError; машина без способа входа — remote.ErrNotConfigured. Версия — всегда эталонная.
func (s *Service) Request(ctx context.Context, who remote.Who, m domain.Machine, stageOnly bool) (Accepted, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		return Accepted{}, err
	}
	pf, err := s.Preflight(ctx, m, stageOnly)
	if err != nil {
		return Accepted{}, err
	}
	if code := pf.Reason(); code != "" {
		return Accepted{}, &RefusedError{Code: code}
	}
	if pf.AlreadyCurrent && !stageOnly {
		return Accepted{Current: true, Version: pf.Version}, nil
	}
	mode := domain.ModeInstall
	if stageOnly {
		mode = domain.ModeStageOnly
	}
	job := domain.Job{ID: s.o.NewID(), MachineID: m.ID, Kind: pf.Kind, Version: pf.Version, Mode: mode, Actor: who.Actor}
	if err := job.CheckNew(); err != nil {
		return Accepted{}, err
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: domain.ActionOneCUpdate, MachineID: m.ID,
		Result: domain.ResultOK, Detail: "начато: вид " + string(pf.Kind) + ", " + string(mode) + " " + pf.Version + " задача " + job.ID, RequestID: who.RequestID}
	now := s.o.Now()
	switch err := s.o.Store.CreateJob(ctx, job, rec, now); {
	case errors.Is(err, store.ErrJobActive):
		return Accepted{}, &RefusedError{Code: domain.UpdErrInProgress}
	case err != nil:
		return Accepted{}, err
	}
	stored, err := s.o.Store.GetJob(ctx, job.ID)
	if err != nil {
		return Accepted{}, err
	}
	s.setActiveGauge(ctx)
	return Accepted{Version: pf.Version, Job: stored}, nil
}

func (s *Service) setActiveGauge(ctx context.Context) {
	if n, err := s.o.Store.CountActiveJobs(ctx); err == nil {
		s.o.Metrics.Set(metricActive, float64(n))
	}
}

// Job возвращает задачу по id (store.ErrNotFound — нет такой).
func (s *Service) Job(ctx context.Context, id string) (domain.Job, error) {
	return s.o.Store.GetJob(ctx, id)
}

// LatestJob возвращает последнюю задачу машины.
func (s *Service) LatestJob(ctx context.Context, machineID string) (domain.Job, bool, error) {
	return s.o.Store.LatestJob(ctx, machineID)
}

// LatestJobs возвращает последние задачи всех машин (ключ — id машины).
func (s *Service) LatestJobs(ctx context.Context) (map[string]domain.Job, error) {
	return s.o.Store.ListLatestJobs(ctx)
}

// Jobs возвращает задачи от новых к старым; state пусто — любые.
func (s *Service) Jobs(ctx context.Context, state domain.JobState, limit, offset int) ([]domain.Job, error) {
	return s.o.Store.ListJobs(ctx, state, limit, offset)
}

// ActiveCount — сколько задач в очереди или в работе.
func (s *Service) ActiveCount(ctx context.Context) (int, error) {
	return s.o.Store.CountActiveJobs(ctx)
}

// Manifest возвращает манифест версии без списка файлов; ok == false — расчёта не было.
func (s *Service) Manifest(ctx context.Context, version string) (domain.Manifest, bool, error) {
	return s.o.Store.GetManifest(ctx, version)
}
