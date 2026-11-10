// Package onecbases — назначение баз 1С машинам и прописывание общего списка баз на ПК (шаг 10.17b). Желаемое
// состояние — набор баз каталога, назначенных машине; файл списка генерирует сервис из каталога (значения из запросов не
// берутся). На ПК пишутся два небольших файла: наш список ibases.v8i и строка CommonInfoBases в 1cestart.cfg. Порядок
// записи: защита записи → условия → аудит «начато» → команда на машине → самопроверка → состояние → аудит результата.
package onecbases

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Store — что сервису нужно из базы (реализация — store.Store).
type Store interface {
	GetOneCReference(ctx context.Context) (domain.OneCReference, bool, error)
	GetSoftwareState(ctx context.Context, machineID string) (domain.SoftwareState, error)
	ListOneCSoftware(ctx context.Context) (map[string][]domain.SoftwareItem, error)
	GetStatus(ctx context.Context, machineID string) (domain.MachineStatus, bool, error)
	GetMachine(ctx context.Context, id string) (domain.Machine, error)
	ListMachineAssignedBases(ctx context.Context, machineID string) ([]domain.OneCBaseCatalogItem, error)
	ListAssignedBases(ctx context.Context) (map[string][]domain.OneCBaseCatalogItem, error)
	ListMachineOneCBases(ctx context.Context, machineID string) ([]domain.OneCBase, error)
	GetBasesDeploy(ctx context.Context, machineID string) (domain.BasesDeploy, error)
	ListBasesDeploys(ctx context.Context) (map[string]domain.BasesDeploy, error)
	SaveBasesDeploy(ctx context.Context, d domain.BasesDeploy) error
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
}

// Remote — SSH-вызовы (реализация — remote.Service).
type Remote interface {
	VerifyOneCBases(ctx context.Context, who remote.Who, m domain.Machine) (remote.VerifyResult, error)
	OnecBasesApply(ctx context.Context, m domain.Machine, params map[string]any) (domain.BasesApplyResult, error)
	OnecBasesRemove(ctx context.Context, m domain.Machine, params map[string]any) (domain.BasesApplyResult, error)
}

// Options — зависимости сервиса.
type Options struct {
	Store  Store
	Remote Remote
	Guard  domain.Guard
	// ListPath — путь файла общего списка на машинах; пусто — domain.DefaultCommonListPath.
	ListPath string
	// AllowServerOS — разрешить прописывание на серверные ОС (PC_ADMIN_1C_ALLOW_SERVER_OS).
	AllowServerOS bool
	// Concurrency — сколько машин применяется одновременно при массовом применении (1 и больше).
	Concurrency int
	Logger      *slog.Logger
	// Now — часы; nil — time.Now.
	Now func() time.Time
}

// Service — прописывание баз 1С. Безопасен для горутин.
type Service struct {
	o       Options
	bg      context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]bool
	bulk    atomic.Bool
}

// New создаёт сервис.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Remote == nil || o.Logger == nil {
		return nil, errors.New("onecbases: не заданы зависимости")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ListPath == "" {
		o.ListPath = domain.DefaultCommonListPath
	}
	if !domain.ValidCommonListPath(o.ListPath) {
		return nil, errors.New("onecbases: недопустимый путь файла списка")
	}
	if o.Concurrency < 1 {
		o.Concurrency = 1
	}
	bg, stop := context.WithCancel(context.Background())
	return &Service{o: o, bg: bg, stop: stop, running: map[string]bool{}}, nil
}

// Close останавливает фоновое применение и ждёт его завершения.
func (s *Service) Close() {
	s.stop()
	s.wg.Wait()
}

// Wait дожидается завершения фоновых применений (для тестов).
func (s *Service) Wait() { s.wg.Wait() }

// BulkRunning — идёт массовое применение.
func (s *Service) BulkRunning() bool { return s.bulk.Load() }

// WriteAllowed — защита записи разрешает действия на машинах.
func (s *Service) WriteAllowed() error { return s.o.Guard.AllowWrite(domain.Machine{}) }

// ListPath — путь файла общего списка на машинах.
func (s *Service) ListPath() string { return s.o.ListPath }

func (s *Service) begin(machineID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[machineID] {
		return false
	}
	s.running[machineID] = true
	return true
}

func (s *Service) end(machineID string) {
	s.mu.Lock()
	delete(s.running, machineID)
	s.mu.Unlock()
}

// Info — состояние прописывания баз на машине для показа.
type Info struct {
	Assigned    []domain.OneCBaseCatalogItem
	DesiredHash string
	Deploy      domain.BasesDeploy
	State       string
	// Blocked — причина, по которой применение сейчас недоступно (пусто — доступно).
	Blocked        string
	PlatformStatus domain.OneCStatus
}

// platform возвращает статус платформы машины по сохранённому списку ПО (как контроль версий 1С).
func (s *Service) platform(ctx context.Context, machineID string) (domain.OneCStatus, error) {
	var refVer *domain.OneCVersion
	if ref, ok, err := s.o.Store.GetOneCReference(ctx); err != nil {
		return "", err
	} else if ok {
		if v, vok := ref.ParsedVersion(); vok {
			refVer = &v
		}
	}
	st, err := s.o.Store.GetSoftwareState(ctx, machineID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	items, err := s.o.Store.ListOneCSoftware(ctx)
	if err != nil {
		return "", err
	}
	return domain.ClassifyOneC(refVer, domain.OneCInstalls(items[machineID]), st.CollectedAt, st.ErrorCode).Status, nil
}

func (s *Service) osFamily(ctx context.Context, machineID string) (domain.OSFamily, error) {
	st, ok, err := s.o.Store.GetStatus(ctx, machineID)
	if err != nil || !ok || st.System == nil {
		return domain.OSUnknown, err
	}
	return domain.ClassifyOS(st.System.OS.Name), nil
}

// blockedReason — порядок причин: защита записи, read_only, офлайн, серверная ОС, платформа не актуальна, нечего применять.
func (s *Service) blockedReason(m domain.Machine, fam domain.OSFamily, platform domain.OneCStatus, enabledAssigned int) string {
	switch {
	case s.o.Guard.Mode() != domain.WriteAll:
		return "write_mode_off"
	case m.ReadOnly:
		return "read_only"
	case m.Online != nil && !*m.Online:
		return "offline"
	case fam == domain.OSServer && !s.o.AllowServerOS:
		return domain.UpdErrServerOS
	case platform != domain.OneCCurrent && platform != domain.OneCAhead:
		return domain.BasesErrPlatformNotCurrent
	case enabledAssigned == 0:
		return domain.BasesErrNoAssignments
	}
	return ""
}

// Info собирает состояние машины: набор баз, хэш, состояние и причину недоступности применения.
func (s *Service) Info(ctx context.Context, m domain.Machine) (Info, error) {
	assigned, err := s.o.Store.ListMachineAssignedBases(ctx, m.ID)
	if err != nil {
		return Info{}, err
	}
	deploy, err := s.o.Store.GetBasesDeploy(ctx, m.ID)
	if err != nil {
		return Info{}, err
	}
	platform, err := s.platform(ctx, m.ID)
	if err != nil {
		return Info{}, err
	}
	fam, err := s.osFamily(ctx, m.ID)
	if err != nil {
		return Info{}, err
	}
	return s.build(m, assigned, deploy, platform, fam), nil
}

func (s *Service) build(m domain.Machine, assigned []domain.OneCBaseCatalogItem, deploy domain.BasesDeploy, platform domain.OneCStatus, fam domain.OSFamily) Info {
	hash := domain.BasesSetHash(assigned)
	return Info{
		Assigned: assigned, DesiredHash: hash, Deploy: deploy, State: domain.EffectiveDeployState(deploy, hash),
		Blocked: s.blockedReason(m, fam, platform, len(domain.EnabledBases(assigned))), PlatformStatus: platform,
	}
}

// Row — машина с 1С в обзоре «Базы по машинам».
type Row struct {
	Machine domain.Machine
	OSName  string
	Info
}

// Filter — отбор обзора.
type Filter struct {
	State string
}

// Overview строит обзор по строкам контроля версий 1С (машины с 1С): назначенные базы, состояние, причина недоступности.
func (s *Service) Overview(ctx context.Context, rows []onec.Row, f Filter) ([]Row, error) {
	assigned, err := s.o.Store.ListAssignedBases(ctx)
	if err != nil {
		return nil, err
	}
	deploys, err := s.o.Store.ListBasesDeploys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		d, ok := deploys[r.Machine.ID]
		if !ok {
			d = domain.BasesDeploy{MachineID: r.Machine.ID, State: domain.DeployNever}
		}
		info := s.build(r.Machine, assigned[r.Machine.ID], d, r.Class.Status, domain.ClassifyOS(r.OSName))
		if f.State != "" && info.State != f.State {
			continue
		}
		out = append(out, Row{Machine: r.Machine, OSName: r.OSName, Info: info})
	}
	return out, nil
}

// Warning — предупреждение предпросмотра и результата.
type Warning struct {
	Code string
	// BaseID — база каталога, к которой относится предупреждение.
	BaseID string
	// Profiles — сколько профилей пользователей машины уже содержат базу в личном списке (по снимку 10.17a).
	Profiles int
}

// Preview показывает, что будет записано на ПК. По SSH не ходит.
type Preview struct {
	domain.BasesPreview
	Warnings []Warning
	Assigned []domain.OneCBaseCatalogItem
}

// Preview строит предпросмотр по назначенному набору и снимку баз машины.
func (s *Service) Preview(ctx context.Context, m domain.Machine) (Preview, error) {
	assigned, err := s.o.Store.ListMachineAssignedBases(ctx, m.ID)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{Assigned: assigned}
	out.ListPath = s.o.ListPath
	enabled := domain.EnabledBases(assigned)
	out.Bases = len(enabled)
	if len(enabled) > 0 {
		content, err := domain.RenderBasesList(enabled)
		if err != nil {
			return Preview{}, err
		}
		out.Content = string(content[3:])
		out.ContentSHA256 = domain.FileSHA256(content)
	}
	out.Warnings, err = s.warnings(ctx, m.ID, assigned)
	if err != nil {
		return Preview{}, err
	}
	return out, nil
}

func (s *Service) warnings(ctx context.Context, machineID string, assigned []domain.OneCBaseCatalogItem) ([]Warning, error) {
	var out []Warning
	for _, c := range assigned {
		if !c.Enabled {
			out = append(out, Warning{Code: domain.WarnDisabledSkipped, BaseID: c.ID})
		}
	}
	found, err := s.o.Store.ListMachineOneCBases(ctx, machineID)
	if err != nil {
		return nil, err
	}
	for _, c := range assigned {
		if !c.Enabled {
			continue
		}
		for _, b := range found {
			if b.Source == domain.BaseSourceUser && b.Key() == c.Key() {
				out = append(out, Warning{Code: domain.WarnAlreadyInUserList, BaseID: c.ID, Profiles: b.Profiles})
			}
		}
	}
	return out, nil
}

func (s *Service) audit(ctx context.Context, who remote.Who, machineID, action, result, detail string) {
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: action, MachineID: machineID, Result: result,
		Detail: detail, RequestID: who.RequestID}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, s.o.Now()); err != nil {
		s.o.Logger.ErrorContext(ctx, "запись о прописывании баз 1С не попала в аудит", "machine_id", machineID, "err", err.Error())
	}
}
