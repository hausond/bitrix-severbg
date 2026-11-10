package remote

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Метрики опросов и запусков команд (метки — низкой кардинальности).
const (
	metricRuns     = "pc_admin_ssh_runs_total"
	metricDuration = "pc_admin_ssh_run_duration_seconds"
)

// Ошибки действий.
var (
	// ErrNotConfigured — нет способа войти на машину: у неё нет своего пароля, у сервиса —
	// эталонного пароля и ключа.
	ErrNotConfigured = errors.New("SSH не настроен: нет ни пароля машины, ни эталонного пароля или ключа")
	// ErrKeyNotConfigured — служебный ключ сервиса не настроен (PC_ADMIN_SSH_KEY_FILE).
	ErrKeyNotConfigured = errors.New("служебный ключ сервиса не настроен")
	// ErrBulkRunning — опрос всех машин уже идёт.
	ErrBulkRunning = errors.New("опрос всех машин уже идёт")
)

// Store — база сервиса (реализация — store.Store).
type Store interface {
	// Снимки портов и брандмауэра (этап б).
	commandStore
	ListMachines(ctx context.Context, f store.MachineFilter) ([]domain.Machine, error)
	SaveStatus(ctx context.Context, st domain.MachineStatus) error
	GetStatus(ctx context.Context, machineID string) (domain.MachineStatus, bool, error)
	// RecordPoll записывает итог попытки опроса вида kind и ведёт паузу автоопроса (шаг 10.15).
	RecordPoll(ctx context.Context, machineID string, kind domain.PollKind, at time.Time, code string) (domain.PollChange, error)
	// ReplaceSoftware атомарно заменяет список ПО машины; MarkSoftwareError записывает причину неудачи,
	// не трогая список (этап г).
	ReplaceSoftware(ctx context.Context, machineID string, at time.Time, inv domain.SoftwareInventory) error
	MarkSoftwareError(ctx context.Context, machineID, code string) error
	GetSoftwareState(ctx context.Context, machineID string) (domain.SoftwareState, error)
	ListSoftwareStates(ctx context.Context) (map[string]domain.SoftwareState, error)
	ListOneCSoftware(ctx context.Context) (map[string][]domain.SoftwareItem, error)
	// Базы 1С машин (шаг 10.17a): снимок заменяется целиком только при успехе.
	ReplaceOneCBases(ctx context.Context, machineID string, at time.Time, col domain.OneCBasesCollected) error
	MarkOneCBasesError(ctx context.Context, machineID string, at time.Time, code string) error
	GetOneCBasesState(ctx context.Context, machineID string) (domain.OneCBasesState, error)
	PinHostKey(ctx context.Context, machineID, fingerprint string) (bool, error)
	// MarkKeyInstalled ставит флаг установки ключа и стирает пароль машины (в одной транзакции).
	MarkKeyInstalled(ctx context.Context, machineID string, now time.Time, a domain.AuditRecord) error
	// RevealPassword расшифровывает пароль машины (Machine.SSHPassword) в момент SSH-входа.
	RevealPassword(stored domain.Secret) (string, error)
	GetMachine(ctx context.Context, id string) (domain.Machine, error)
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
}

// Transport — SSH-клиент: запуск скриптов и проверка, есть ли способ входа
// (для входа по паролю — с собственным паролем машины).
type Transport interface {
	sshx.Runner
	CanAuth(a sshx.Auth, machinePassword string) bool
}

// Options — зависимости сервиса.
type Options struct {
	Store     Store
	Transport Transport
	Guard     domain.Guard
	// PublicKey — публичный ключ сервиса («ssh-ed25519 … pc-admin»); пусто — не настроен.
	PublicKey string
	// CommonListPath — путь нашего файла общего списка баз 1С на машинах (шаг 10.17b); пусто — по умолчанию.
	CommonListPath string
	// AutoInstall — класть служебный ключ на добавленные машины сразу после добавления (AutoInstall).
	AutoInstall bool
	// Now — часы; nil — time.Now.
	Now     func() time.Time
	Metrics *metrics.Registry
	Logger  *slog.Logger
}

// Who — кто и в каком запросе выполняет действие (для аудита).
type Who struct {
	Actor     string
	Caller    string
	RequestID string
	// Quiet — опрос по расписанию (автоопрос): обращения в аудит не пишутся (только переходы состояния),
	// удачные опросы в журнал идут на уровне debug.
	Quiet bool
}

// Service — действия на машинах. Безопасен для горутин; Close ждёт фоновый опрос.
type Service struct {
	o       Options
	bg      context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	running atomic.Bool
	// swRunning — идёт фоновый опрос ПО всех машин (отдельный от опроса состояния).
	swRunning atomic.Bool
	// basesRunning — идёт сбор баз 1С со всех машин (шаг 10.17a).
	basesRunning atomic.Bool
	// portsRunning — идёт фоновый опрос портов всех машин.
	portsRunning atomic.Bool
	// locks — не больше одного сеанса на машину: ручные действия и автоопрос занимают её по очереди.
	locks machineLocks
}

// New создаёт сервис. Фоновые задачи живут, пока не вызван Close.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Transport == nil || o.Metrics == nil || o.Logger == nil {
		return nil, errors.New("remote: не заданы зависимости")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Metrics.Counter(metricRuns, "Запуски команд каталога на машинах по результатам.", "command", "result")
	o.Metrics.Histogram(metricDuration, "Длительность запуска команды каталога на машине.", metrics.DurationBuckets, "command")
	bg, stop := context.WithCancel(context.Background())
	return &Service{o: o, bg: bg, stop: stop}, nil
}

// Wait дожидается завершения текущих фоновых задач (опрос, автоустановка ключей), не останавливая сервис.
func (s *Service) Wait() { s.wg.Wait() }

// Close останавливает фоновый опрос и дожидается его завершения.
func (s *Service) Close() {
	s.stop()
	s.wg.Wait()
}

// AutoInstallEnabled — установка служебного ключа на добавленные машины включена.
func (s *Service) AutoInstallEnabled() bool { return s.o.AutoInstall }

// KeyConfigured — служебный ключ сервиса настроен.
func (s *Service) KeyConfigured() bool { return s.o.PublicKey != "" }

// authFor выбирает способ входа: ключ, если он установлен на машине, иначе пароль
// (свой пароль машины, эталонный пароль конфигурации — резерв). Перехода между
// способами при отказе нет. ok — есть учётные данные для этого способа. Для входа по
// паролю возвращает расшифрованный пароль машины (пусто — своего пароля нет): он
// живёт только до конца SSH-входа. Пароль не расшифровался (нет ключа шифрования,
// повреждение) — ok == false; в журнал идёт только id машины и код причины.
func (s *Service) authFor(m domain.Machine) (a sshx.Auth, password string, ok bool) {
	a = sshx.AuthPassword
	if m.SSHKeyInstalled {
		return sshx.AuthKey, "", s.o.Transport.CanAuth(sshx.AuthKey, "")
	}
	pw, err := s.o.Store.RevealPassword(m.SSHPassword)
	if err != nil {
		s.o.Logger.WarnContext(s.bg, "пароль машины не расшифровался", "machine_id", m.ID, "error_code", secretErrorCode(err))
		return a, "", false
	}
	return a, pw, s.o.Transport.CanAuth(a, pw)
}

// secretErrorCode — короткий код причины, почему пароль машины недоступен (без значений).
func secretErrorCode(err error) string {
	if errors.Is(err, store.ErrSecretsDisabled) {
		return "secrets_disabled"
	}
	return "secret_invalid"
}

func target(m domain.Machine, a sshx.Auth, password, hostKey string) sshx.Target {
	return sshx.Target{Host: m.IP, Auth: a, Password: password, HostKeySHA256: hostKey}
}

// Refresh опрашивает машину по SSH (команда system_status) и обновляет снимок.
// Недоступная машина — не ошибка: в снимке online = false и код причины. Ошибка —
// когда опрос невозможен (ErrNotConfigured) или не сохранился снимок.
func (s *Service) Refresh(ctx context.Context, who Who, m domain.Machine) (domain.MachineStatus, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.MachineStatus{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.MachineStatus{}, err
	}
	defer unlock()
	st, ok := s.poll(ctx, who, m, auth, pw)
	if !ok {
		return domain.MachineStatus{}, context.Cause(ctx)
	}
	if err := s.o.Store.SaveStatus(ctx, st); err != nil {
		return domain.MachineStatus{}, err
	}
	saved, _, err := s.o.Store.GetStatus(ctx, m.ID)
	if err != nil {
		return domain.MachineStatus{}, err
	}
	return saved, nil
}

// poll выполняет system_status и собирает снимок. ok == false — опрос прерван
// отменой контекста, снимок не меняется.
func (s *Service) poll(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, password string) (domain.MachineStatus, bool) {
	start := s.o.Now()
	st := domain.MachineStatus{MachineID: m.ID, CollectedAt: start.UTC()}
	res, err := s.o.Transport.Run(ctx, target(m, auth, password, m.SSHHostKeySHA256), catalog.SystemStatus.Script, nil)
	s.pinHostKey(ctx, m, res)
	code, detail, scriptMsg := "", "опрос состояния", ""
	if err == nil {
		sys, perr := domain.ParseSystemStatus(res.Stdout)
		if perr == nil {
			st.Online, st.System = true, &sys
		} else {
			code = domain.StatusErrBadOutput
		}
	} else {
		code = codeOf(err)
		if code == string(sshx.CodeScriptFailed) {
			// Причина падения скрипта на машине — для диагностики: сообщение исключения, не вывод скрипта.
			if scriptMsg = sshx.ScriptMessage(res.Stderr); scriptMsg != "" {
				detail = code + ": " + scriptMsg
			}
		}
	}
	if code == string(sshx.CodeCanceled) {
		return st, false
	}
	st.ErrorCode = code
	s.observe(catalog.SystemStatus.Name, code, start)
	s.audit(ctx, who, m.ID, domain.ActionStatusRefresh, st.Online, code, detail)
	s.recordPoll(ctx, m.ID, domain.PollStatus, start, code)
	s.auditOnlineChange(ctx, m, st)
	s.logPoll(ctx, who, st.Online, "опрос машины", "machine_id", m.ID, "online", st.Online, "error_code", code,
		"script_error", scriptMsg, "request_id", who.RequestID)
	return st, true
}

// codeOf возвращает код причины отказа SSH-запуска.
func codeOf(err error) string {
	var se *sshx.Error
	if errors.As(err, &se) {
		return string(se.Code)
	}
	return string(sshx.CodeScriptFailed)
}

// pinHostKey запоминает отпечаток хоста после первого удачного входа (TOFU).
// Запоминается только после входа: неудачные попытки с чужим хостом ничего не фиксируют.
func (s *Service) pinHostKey(ctx context.Context, m domain.Machine, res sshx.Result) {
	if m.SSHHostKeySHA256 != "" || !res.Authenticated || res.HostKeySHA256 == "" {
		return
	}
	if _, err := s.o.Store.PinHostKey(ctx, m.ID, res.HostKeySHA256); err != nil {
		s.o.Logger.ErrorContext(ctx, "отпечаток хоста не запомнен", "machine_id", m.ID, "err", err.Error())
	}
}

func (s *Service) observe(command, code string, start time.Time) {
	result := "ok"
	if code != "" {
		result = code
	}
	s.o.Metrics.Inc(metricRuns, command, result)
	s.o.Metrics.Observe(metricDuration, s.o.Now().Sub(start), command)
}

// audit пишет обращение по SSH в журнал. Ошибка записи не прерывает действие, но
// видна в журнале сервиса.
func (s *Service) audit(ctx context.Context, who Who, machineID, action string, ok bool, code, detail string) {
	if who.Quiet {
		return
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: action, MachineID: machineID,
		RequestID: who.RequestID, Result: domain.ResultOK, Detail: detail}
	if !ok {
		rec.Result = domain.ResultError
		if code != "" && !strings.HasPrefix(detail, code) {
			rec.Detail = code
		}
	}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, s.o.Now()); err != nil {
		s.o.Logger.ErrorContext(ctx, "запись об обращении по SSH не попала в аудит", "machine_id", machineID,
			"err", err.Error())
	}
}

// RefreshAll запускает опрос машин реестра в фоне и возвращает, сколько машин будет
// опрошено. Пока предыдущий опрос идёт — ErrBulkRunning. Машины, для которых нет
// способа войти (нет своего пароля, эталонного пароля и ключа), пропускаются; таких
// всех — ErrNotConfigured.
func (s *Service) RefreshAll(who Who) (int, error) {
	machines, err := s.allMachines(s.bg)
	if err != nil {
		return 0, err
	}
	pollable := make([]domain.Machine, 0, len(machines))
	for _, m := range machines {
		if _, _, ok := s.authFor(m); ok {
			pollable = append(pollable, m)
		}
	}
	if len(pollable) == 0 {
		return 0, ErrNotConfigured
	}
	if !s.running.CompareAndSwap(false, true) {
		return 0, ErrBulkRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.running.Store(false)
		s.pollAll(who, pollable)
	}()
	return len(pollable), nil
}

func (s *Service) allMachines(ctx context.Context) ([]domain.Machine, error) {
	var out []domain.Machine
	after := ""
	for {
		page, err := s.o.Store.ListMachines(ctx, store.MachineFilter{AfterID: after, Limit: 500})
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < 500 {
			return out, nil
		}
		after = page[len(page)-1].ID
	}
}

// pollAll опрашивает машины параллельно; одновременных сессий не больше, чем
// разрешает SSH-клиент (PC_ADMIN_SSH_CONCURRENCY). Отобраны только машины со способом
// входа, поэтому повторная проверка учётных данных не нужна.
func (s *Service) pollAll(who Who, machines []domain.Machine) {
	started := s.o.Now()
	var (
		wg     sync.WaitGroup
		online atomic.Int64
	)
	for _, m := range machines {
		auth, pw, ok := s.authFor(m)
		if !ok {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := s.locks.lock(s.bg, m.ID)
			if err != nil {
				return
			}
			defer unlock()
			st, ok := s.poll(s.bg, who, m, auth, pw)
			if !ok {
				return
			}
			if err := s.o.Store.SaveStatus(s.bg, st); err != nil && !errors.Is(err, store.ErrNotFound) {
				s.o.Logger.ErrorContext(s.bg, "снимок состояния не сохранён", "machine_id", m.ID, "err", err.Error())
				return
			}
			if st.Online {
				online.Add(1)
			}
		}()
	}
	wg.Wait()
	s.o.Logger.InfoContext(s.bg, "опрос всех машин завершён", "machines", len(machines), "online", online.Load(),
		"duration_ms", s.o.Now().Sub(started).Milliseconds(), "request_id", who.RequestID)
}
