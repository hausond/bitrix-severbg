package routers

import (
	"context"
	"errors"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Обслуживание роутеров (шаг 10.22): бэкапы, перезагрузка, обновление RouterOS и прошивки. Порядок любого действия
// записи — как в write.go: защита записи → защиты 10.18 → условия обслуживания → один SSH-сеанс (проверка, снимок «до»,
// команда) → итог и аудит. Тяжёлые операции (перезагрузка, обновление, прошивка) после запуска ждут возврата роутера
// в фоне; замок роутера и общий замок парка держатся до итога.

// MaintConfig — настройки обслуживания. Нули заменяются значениями по умолчанию.
type MaintConfig struct {
	BackupMaxBytes int64
	BackupKeep     int
	RebootWait     time.Duration
	UpdateWait     time.Duration
	RebootCooldown time.Duration
	// MinFree — минимум свободного места для обновления RouterOS, байт.
	MinFree int64
	// PollReboot и PollUpdate — как часто пробовать подключиться, пока роутер не вернулся.
	PollReboot, PollUpdate time.Duration
	// NotStartedAfter — через сколько без обрыва и сброса аптайма считать, что перезагрузка не началась.
	NotStartedAfter time.Duration
	// BackupInterval — интервал плановых бэкапов (0 — выключены); BackupRetry — повтор после неудачи.
	BackupInterval time.Duration
	BackupRetry    time.Duration
}

func (c MaintConfig) withDefaults() MaintConfig {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.RebootWait, 5*time.Minute)
	def(&c.UpdateWait, 15*time.Minute)
	def(&c.RebootCooldown, 10*time.Minute)
	def(&c.PollReboot, 5*time.Second)
	def(&c.PollUpdate, 10*time.Second)
	def(&c.NotStartedAfter, 90*time.Second)
	def(&c.BackupRetry, time.Hour)
	if c.BackupMaxBytes <= 0 {
		c.BackupMaxBytes = domain.DefaultBackupMaxBytes
	}
	if c.BackupKeep <= 0 {
		c.BackupKeep = domain.DefaultBackupKeep
	}
	if c.MinFree <= 0 {
		c.MinFree = 30 << 20
	}
	return c
}

// Ошибки обслуживания.
var (
	// ErrMaintDisabled — обслуживание не подключено (нет исполнителя).
	ErrMaintDisabled = errors.New("обслуживание роутеров не подключено")
)

// MaintStore — то, что нужно обслуживанию от базы сверх Store (реализация — store.Store).
type MaintStore interface {
	SetMaintenanceAccess(ctx context.Context, id string, enabled bool, now time.Time, a domain.AuditRecord) (domain.Router, error)
	SaveBackup(ctx context.Context, id string, b domain.BackupSave, now time.Time, a domain.AuditRecord) (domain.RouterBackup, error)
	ListBackupDue(ctx context.Context, interval, retry time.Duration, now time.Time) ([]string, error)
	MarkBackupAttempt(ctx context.Context, id string, now time.Time, errCode string) error
	StartMaintenance(ctx context.Context, op domain.MaintenanceOp, now time.Time, a domain.AuditRecord) (int64, error)
	FinishMaintenance(ctx context.Context, opID int64, f store.MaintFinish, now time.Time, a domain.AuditRecord) (domain.MaintenanceOp, error)
	LatestMaintenance(ctx context.Context, routerID string) (*domain.MaintenanceOp, error)
	LatestMaintenanceAll(ctx context.Context) (map[string]domain.MaintenanceOp, error)
	LastMaintenanceEnd(ctx context.Context, routerID string) (*time.Time, error)
	HasOpenEvent(ctx context.Context, routerID, kind string) (bool, error)
	InterruptRunningMaintenance(ctx context.Context, now time.Time) (int, error)
	ListApprovedVersions(ctx context.Context) ([]domain.ApprovedVersion, error)
	SetApprovedVersion(ctx context.Context, major int, version, by string, now time.Time, a domain.AuditRecord) (domain.ApprovedVersion, error)
	SaveUpdateInfo(ctx context.Context, id string, u domain.UpdateInfo, a domain.AuditRecord, now time.Time) error
	GetUpdateInfo(ctx context.Context, id string) (*domain.UpdateInfo, error)
	ListUpdateRows(ctx context.Context) ([]domain.UpdateRow, error)
	LastBackupTimes(ctx context.Context) (map[string]time.Time, error)
}

var _ MaintStore = (*store.Store)(nil)

func (s *Service) maintStore() (MaintStore, error) {
	ms, ok := s.o.Store.(MaintStore)
	if !ok || s.o.Maint == nil || s.o.Writer == nil {
		return nil, ErrMaintDisabled
	}
	return ms, nil
}

func (s *Service) maintCfg() MaintConfig { return s.o.MaintCfg.withDefaults() }

// maintReady — условия обслуживания роутера, общие для всех действий: вход по ключу и включённые права обслуживания.
func maintReady(r domain.Router) error {
	switch {
	case r.Access == nil:
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "доступ к роутеру по ключу не установлен: обслуживание требует пользователя pcadmin"}
	case !r.Access.Maintenance:
		return &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "права обслуживания у pcadmin не включены: включите обслуживание"}
	}
	return nil
}

func (s *Service) maintHooks(id, reason string) routeros.WriteHooks {
	h := s.hooks(id)
	h.PostChange = nil // роутер перезагружается: снимок после команды не имеет смысла
	h.Backup = func(ctx context.Context, b routeros.BackupData) error {
		ms, err := s.maintStore()
		if err != nil {
			return err
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		_, err = ms.SaveBackup(sctx, id, domain.BackupSave{Reason: reason, Content: b.Content, SHA256: b.SHA256, Keep: s.maintCfg().BackupKeep}, s.o.Now(), domain.AuditRecord{})
		return err
	}
	return h
}

// ---- Права обслуживания ----

// MaintAccessConfirm — слово подтверждения включения и выключения прав обслуживания.
const MaintAccessConfirm = "maintenance"

// SetMaintenanceAccess включает или выключает права обслуживания у группы pcadmin. Вход — администратором по паролю из
// реестра (после установки доступа по ключу пароль обычно стёрт: его нужно задать заново).
func (s *Service) SetMaintenanceAccess(ctx context.Context, who Who, id string, enable bool, confirm string, dryRun bool) (WriteOutcome, error) {
	ms, err := s.maintStore()
	if err != nil {
		return WriteOutcome{}, err
	}
	if confirm != MaintAccessConfirm {
		return WriteOutcome{}, &domain.FieldError{Field: "confirm", Reason: "ожидается слово подтверждения " + MaintAccessConfirm}
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return WriteOutcome{}, err
	}
	switch {
	case cur.Access == nil:
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotConfigured, Detail: "сначала установите доступ по ключу"}
	case !cur.PasswordSet:
		return WriteOutcome{}, &domain.WriteRefusal{Code: domain.RefuseNotConfigured, Detail: "пароль администратора не задан: задайте его заново, права группы меняются только им"}
	}
	p, done, err := s.begin(ctx, who, id, domain.ActionRouterMaintAccess, false)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer done()
	pw, perr := s.o.Store.RouterPassword(ctx, id)
	if perr != nil {
		return WriteOutcome{}, &SecretsError{Err: perr}
	}
	p.pw = pw
	res, cerr := s.o.Maint.SetMaintenance(ctx, p.passwordTarget(), enable, dryRun, s.hooks(id))
	out := WriteOutcome{Status: res.Status, ObjectID: res.ObjectID, Items: res.Items}
	router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterMaintAccess, res.Result, cerr, res.Status)
	if ferr != nil {
		return WriteOutcome{}, ferr
	}
	if cerr == nil && (res.Status == domain.WriteApplied || res.Status == domain.WriteAlreadyApplied) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if router, err = ms.SetMaintenanceAccess(sctx, id, enable, s.o.Now(), domain.AuditRecord{}); err != nil {
			return WriteOutcome{}, err
		}
	}
	return result(router, cerr, timedOut, out)
}

// ---- Бэкапы ----

// BackupOutcome — итог создания бэкапа.
type BackupOutcome struct {
	Router domain.Router
	Status string
	Backup *domain.RouterBackup
}

// CreateBackup создаёт бинарный бэкап роутера (manual или scheduled). Защиты записи и права обслуживания обязательны.
func (s *Service) CreateBackup(ctx context.Context, who Who, id, reason string, dryRun bool) (BackupOutcome, error) {
	ms, err := s.maintStore()
	if err != nil {
		return BackupOutcome{}, err
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return BackupOutcome{}, err
	}
	if err := maintReady(cur); err != nil {
		return BackupOutcome{}, err
	}
	p, done, err := s.begin(ctx, who, id, domain.ActionRouterBackupCreate, false)
	if err != nil {
		return BackupOutcome{}, err
	}
	defer done()
	cfg := s.maintCfg()
	var saved domain.RouterBackup
	h := s.hooks(id)
	h.Backup = func(hctx context.Context, b routeros.BackupData) error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(hctx), 60*time.Second)
		defer cancel()
		var serr error
		saved, serr = ms.SaveBackup(sctx, id, domain.BackupSave{Reason: reason, Content: b.Content, SHA256: b.SHA256, Keep: cfg.BackupKeep}, s.o.Now(), domain.AuditRecord{})
		return serr
	}
	res, cerr := s.o.Maint.CreateBackup(ctx, p.target(), routeros.BackupSpec{Base: domain.BackupFileBase(s.o.Now()), MaxBytes: cfg.BackupMaxBytes, DryRun: dryRun}, h)
	router, timedOut, ferr := s.finish(ctx, p, id, domain.ActionRouterBackupCreate, res.Result, cerr, res.Status)
	if ferr != nil {
		return BackupOutcome{}, ferr
	}
	out := BackupOutcome{Router: router, Status: res.Status}
	if cerr == nil && res.Status == domain.WriteApplied {
		out.Backup = &saved
	}
	if cerr != nil && timedOut {
		return out, &TimeoutError{Err: cerr}
	}
	return out, cerr
}

// BackupDue — роутеры, которым пора делать плановый бэкап (интервал задан, запись разрешена, права включены).
func (s *Service) BackupDue(ctx context.Context) ([]string, error) {
	cfg := s.maintCfg()
	ms, err := s.maintStore()
	if err != nil || cfg.BackupInterval <= 0 {
		return nil, err
	}
	return ms.ListBackupDue(ctx, cfg.BackupInterval, cfg.BackupRetry, s.o.Now())
}

// ScheduledBackup делает плановый бэкап роутера теми же защитами и тем же путём, что ручной. Ошибка не ставит роутер на
// паузу, кроме отказа пароля (его ставит общий итог подключения). Попытка запоминается до подключения.
func (s *Service) ScheduledBackup(ctx context.Context, id string) error {
	ms, err := s.maintStore()
	if err != nil {
		return err
	}
	if err := ms.MarkBackupAttempt(ctx, id, s.o.Now(), "pending"); err != nil {
		return err
	}
	_, berr := s.CreateBackup(ctx, Who{Actor: "scheduler", Caller: "scheduler", Quiet: true}, id, domain.BackupScheduled, false)
	code := ""
	if berr != nil {
		code = writeKind(berr)
	}
	if err := ms.MarkBackupAttempt(context.WithoutCancel(ctx), id, s.o.Now(), code); err != nil {
		s.o.Logger.WarnContext(ctx, "попытка планового бэкапа не записана", "router_id", id, "err", err.Error())
	}
	return berr
}

// ---- Проверка обновлений ----

// UpdateOutcome — итог проверки обновлений.
type UpdateOutcome struct {
	Router domain.Router
	Info   domain.UpdateInfo
	State  string
}

func updateInfoFrom(now time.Time, s routeros.MaintSnapshot) domain.UpdateInfo {
	u := domain.UpdateInfo{CheckedAt: now, Channel: s.Channel, Installed: s.Installed, Latest: s.Latest, StatusText: s.StatusText,
		FirmwareCurrent: s.FWCurrent, FirmwareUpgrade: s.FWUpgrade, Architecture: s.Arch}
	if s.FreeSpace >= 0 {
		v := s.FreeSpace
		u.FreeSpace = &v
	}
	if s.UpdateError() {
		u.ErrorCode = "unreachable_updates"
	}
	return u
}

// CheckUpdates запрашивает у роутера сведения об обновлениях и сохраняет результат. Это не запись в конфигурацию, поэтому
// защита записи не требуется; действуют защиты 10.18 (пауза, интервал, один сеанс) и права обслуживания.
func (s *Service) CheckUpdates(ctx context.Context, who Who, id string) (UpdateOutcome, error) {
	ms, err := s.maintStore()
	if err != nil {
		return UpdateOutcome{}, err
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return UpdateOutcome{}, err
	}
	if err := maintReady(cur); err != nil {
		return UpdateOutcome{}, err
	}
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return UpdateOutcome{}, ErrRefreshInProgress
	}
	defer mu.Unlock()
	p, err := s.prepare(ctx, who, id, domain.ActionRouterUpdateCheck)
	if err != nil {
		return UpdateOutcome{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return UpdateOutcome{}, err
	}
	res, cerr := s.o.Maint.CheckUpdates(ctx, p.target())
	s.release()

	out := outcome(res.Result, cerr)
	if cerr != nil {
		if _, ok := commandFailure(res.Result, cerr); ok {
			out = outcome(res.Result, nil)
		}
	}
	router, err := s.save(ctx, id, out, p.rec)
	if err != nil {
		return UpdateOutcome{}, err
	}
	s.o.Metrics.Inc(metricActions, domain.ActionRouterUpdateCheck, writeKind(cerr))
	if cerr != nil {
		var re *routeros.Error
		if errors.As(cerr, &re) && re.Code == routeros.CodeTimeout && out.ErrorCode == domain.RouterErrTimeout {
			return UpdateOutcome{Router: router}, &TimeoutError{Err: cerr}
		}
		return UpdateOutcome{Router: router}, cerr
	}
	info := updateInfoFrom(s.o.Now(), res.Snapshot)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := ms.SaveUpdateInfo(sctx, id, info, domain.AuditRecord{}, s.o.Now()); err != nil {
		return UpdateOutcome{}, err
	}
	approved, _ := s.approvedFor(ctx, domain.RouterMajor(res.Snapshot.Version))
	return UpdateOutcome{Router: router, Info: info, State: domain.UpdateState(res.Snapshot.Version, approved)}, nil
}

func (s *Service) approvedFor(ctx context.Context, major int) (string, error) {
	ms, err := s.maintStore()
	if err != nil {
		return "", err
	}
	list, err := ms.ListApprovedVersions(ctx)
	if err != nil {
		return "", err
	}
	for _, v := range list {
		if v.Major == major {
			return v.Version, nil
		}
	}
	return "", nil
}

// ApproveVersion утверждает «разрешённую версию» линейки. Версия — стабильная, мажор совпадает с линейкой.
func (s *Service) ApproveVersion(ctx context.Context, who Who, major int, version string) (domain.ApprovedVersion, error) {
	ms, err := s.maintStore()
	if err != nil {
		return domain.ApprovedVersion{}, err
	}
	v, err := domain.CheckApprovedVersion(major, version)
	if err != nil {
		return domain.ApprovedVersion{}, err
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, RequestID: who.RequestID, Action: domain.ActionRouterUpdateApprove, Result: domain.ResultOK}
	return ms.SetApprovedVersion(ctx, major, v, who.Actor, s.o.Now(), rec)
}

// FleetUpdates — сводка парка: строки со статусом относительно разрешённой версии, последним бэкапом и последней операцией.
type FleetUpdates struct {
	Rows      []domain.UpdateRow
	Approved  []domain.ApprovedVersion
	Counts    map[string]int
	Busy      bool
	WriteMode domain.WriteMode
}

// UpdatesStatus собирает сводку парка по версиям RouterOS.
func (s *Service) UpdatesStatus(ctx context.Context) (FleetUpdates, error) {
	ms, err := s.maintStore()
	if err != nil {
		return FleetUpdates{}, err
	}
	rows, err := ms.ListUpdateRows(ctx)
	if err != nil {
		return FleetUpdates{}, err
	}
	approved, err := ms.ListApprovedVersions(ctx)
	if err != nil {
		return FleetUpdates{}, err
	}
	backups, err := ms.LastBackupTimes(ctx)
	if err != nil {
		return FleetUpdates{}, err
	}
	ops, err := ms.LatestMaintenanceAll(ctx)
	if err != nil {
		return FleetUpdates{}, err
	}
	byMajor := map[int]string{}
	for _, a := range approved {
		byMajor[a.Major] = a.Version
	}
	out := FleetUpdates{Approved: approved, Counts: map[string]int{domain.UpdateCurrent: 0, domain.UpdateOutdated: 0, domain.UpdateAhead: 0, domain.UpdateUnknown: 0}}
	for i := range rows {
		r := &rows[i]
		r.State = domain.UpdateState(r.ROSVersion, byMajor[r.Major])
		out.Counts[r.State]++
		if t, ok := backups[r.RouterID]; ok {
			t := t
			r.LastBackup = &t
		}
		if op, ok := ops[r.RouterID]; ok {
			op := op
			r.Op = &op
		}
	}
	out.Rows = rows
	out.Busy, out.WriteMode = s.FleetBusy(), s.o.Guard.Mode()
	return out, nil
}

// MaintStatus — состояние обслуживания роутера для панели: последняя операция, права, замки, кулдаун.
type MaintStatus struct {
	Operation          *domain.MaintenanceOp
	MaintenanceEnabled bool
	FleetBusy          bool
	AttentionOpen      bool
	CooldownUntil      *time.Time
	Update             *domain.UpdateInfo
	Config             MaintConfig
	WriteMode          domain.WriteMode
}

// FleetBusy — идёт тяжёлая операция обслуживания (общий замок парка занят).
func (s *Service) FleetBusy() bool {
	if s.heavy.TryLock() {
		s.heavy.Unlock()
		return false
	}
	return true
}

// MaintenanceStatus возвращает состояние обслуживания роутера.
func (s *Service) MaintenanceStatus(ctx context.Context, id string) (MaintStatus, error) {
	ms, err := s.maintStore()
	if err != nil {
		return MaintStatus{}, err
	}
	r, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return MaintStatus{}, err
	}
	st := MaintStatus{MaintenanceEnabled: r.Access != nil && r.Access.Maintenance, FleetBusy: s.FleetBusy(), Config: s.maintCfg(), WriteMode: s.o.Guard.Mode()}
	if st.Operation, err = ms.LatestMaintenance(ctx, id); err != nil {
		return MaintStatus{}, err
	}
	if st.AttentionOpen, err = ms.HasOpenEvent(ctx, id, domain.EventMaintAttention); err != nil {
		return MaintStatus{}, err
	}
	if st.Update, err = ms.GetUpdateInfo(ctx, id); err != nil {
		return MaintStatus{}, err
	}
	if end, err := ms.LastMaintenanceEnd(ctx, id); err != nil {
		return MaintStatus{}, err
	} else if end != nil {
		if until := end.Add(st.Config.RebootCooldown); until.After(s.o.Now()) {
			st.CooldownUntil = &until
		}
	}
	return st, nil
}

// RecoverMaintenance помечает операции, прерванные перезапуском сервиса, и создаёт события «ожидает осмотра». Вызывается
// один раз при запуске, до начала работы.
func (s *Service) RecoverMaintenance(ctx context.Context) (int, error) {
	ms, err := s.maintStore()
	if err != nil {
		return 0, nil
	}
	return ms.InterruptRunningMaintenance(ctx, s.o.Now())
}
