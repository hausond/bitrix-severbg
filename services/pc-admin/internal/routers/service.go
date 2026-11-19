// Package routers — проверка связи с роутерами MikroTik (шаг 10.18a, только чтение) и защиты от блокировки адреса
// на роутере: типовая настройка MikroTik вносит адрес-источник в чёрный список после нескольких неверных входов SSH,
// поэтому неверный пароль с сервиса означает потерю доступа к роутеру. Защиты:
//   - роутер без пароля не опрашивается никогда;
//   - первая же ошибка входа ставит роутер на паузу без повторов; паузу снимает только смена учётных данных или
//     принятие нового отпечатка ключа;
//   - минимальный интервал между попытками на роутер;
//   - один сеанс на роутер и общий предел параллельности;
//   - в пачке — остановка после двух ошибок входа подряд.
//
// Ни адрес, ни порт, ни логин, ни название роутера, ни пароль в журнал и метрики не попадают — только id и код.
package routers

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Отказы проверки (до подключения к роутеру).
var (
	// ErrNoPassword — у роутера нет пароля: он не опрашивается никогда.
	ErrNoPassword = errors.New("у роутера нет пароля: он не опрашивается")
	// ErrPaused — роутер на паузе: пауза снимается сменой учётных данных или принятием ключа.
	ErrPaused = errors.New("роутер на паузе")
	// ErrCheckInProgress — проверка этого роутера уже идёт.
	ErrCheckInProgress = errors.New("проверка этого роутера уже идёт")
	// ErrCollectInProgress — сеанс сбора с этого роутера уже идёт.
	ErrCollectInProgress = errors.New("сбор с этого роутера уже идёт")
	// ErrRefreshInProgress — с этим роутером уже идёт сеанс (обновление данных, снятие конфигурации или чтение журнала).
	ErrRefreshInProgress = errors.New("с этим роутером уже идёт сеанс")
	// ErrBatchRunning — пачка (проверок или сбора) уже идёт.
	ErrBatchRunning = errors.New("пачка уже идёт")
	// ErrCollectDisabled — сбор не настроен (нет исполнителя).
	ErrCollectDisabled = errors.New("сбор устройств не настроен")
)

// TooSoonError — роутер опрашивали слишком недавно.
type TooSoonError struct{ RetryAfter time.Duration }

func (e *TooSoonError) Error() string {
	return "роутер опрашивали слишком недавно"
}

// TimeoutError — роутер не ответил в срок. Итог (состояние unreachable и аудит) уже записан.
type TimeoutError struct{ Err error }

func (e *TimeoutError) Error() string { return "роутер не ответил в срок" }

// Unwrap возвращает исходную ошибку.
func (e *TimeoutError) Unwrap() error { return e.Err }

// SecretsError — пароль роутера не расшифровать (нет ключа шифрования, другой ключ или повреждение). К роутеру не
// подключались; код secrets_unavailable записан.
type SecretsError struct{ Err error }

func (e *SecretsError) Error() string {
	return "пароль роутера недоступен: " + e.Err.Error()
}

// Unwrap возвращает исходную ошибку.
func (e *SecretsError) Unwrap() error { return e.Err }

// Store — база сервиса (реализация — store.Store).
type Store interface {
	GetRouter(ctx context.Context, id string) (domain.Router, error)
	RouterPassword(ctx context.Context, id string) (domain.Secret, error)
	MarkRouterAttempt(ctx context.Context, id string, now time.Time) error
	SaveRouterCheck(ctx context.Context, id string, o domain.RouterCheckOutcome, now time.Time, a domain.AuditRecord) (domain.Router, error)
	SaveRouterCollect(ctx context.Context, id string, c domain.RouterCollectSave, now time.Time, a domain.AuditRecord) (domain.Router, domain.CollectRun, error)
	SaveRouterConfig(ctx context.Context, id string, o domain.RouterCheckOutcome, cfg *domain.ConfigSave, now time.Time, a domain.AuditRecord) (domain.Router, *domain.ConfigSnapshot, error)
	// Запись на роутеры (шаг 10.19b/c).
	SaveRouterSnapshot(ctx context.Context, id string, cfg domain.ConfigSave, now time.Time) (*domain.ConfigSnapshot, error)
	SaveRouterAccess(ctx context.Context, id string, acc domain.RouterAccess, erasePassword bool, now time.Time, a domain.AuditRecord) (domain.Router, error)
	SetRouterRestrict(ctx context.Context, id, state string, until *time.Time, now time.Time, a domain.AuditRecord) (domain.Router, error)
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
	// SetRouterClientName обновляет название устройства в сохранённом списке (после смены comment аренды на роутере).
	SetRouterClientName(ctx context.Context, routerID, mac, name string) error
	// SaveRouterPollCheck — итог опроса «только проверка связи» с расписанием и событиями (шаги 10.18c, 10.21).
	SaveRouterPollCheck(ctx context.Context, id string, o domain.RouterCheckOutcome, poll domain.PollSave, now time.Time, a domain.AuditRecord) (domain.Router, error)
}

// Who — кто запросил проверку (для аудита). Quiet — не писать запись аудита на каждую проверку (фоновый автоопрос).
type Who struct {
	Actor, Caller, RequestID string
	Quiet                    bool
}

// Options — зависимости и настройки сервиса.
type Options struct {
	Store   Store
	Checker routeros.Checker
	// Collector — сбор устройств (шаг 10.18b); nil — сбор недоступен (Collect и пачка сбора отказывают).
	Collector routeros.Collector
	// Poller — сеанс опроса по расписанию (шаг 10.18c); nil — опрос недоступен (Poll отказывает).
	Poller routeros.Poller
	// StoreConfig — снимки конфигурации можно сохранять (задан ключ шифрования). Нет — профиль конфигурации в опросе
	// не выполняется.
	StoreConfig bool
	// Tools — экспорт конфигурации и журнал по запросу (шаг 10.19a); nil — эти действия недоступны.
	Tools routeros.Tools
	// Writer — запись на роутеры (шаг 10.19b/c); nil — запись недоступна (ErrWriteDisabled).
	Writer routeros.Writer
	// Maint — обслуживание: бэкапы, перезагрузка, обновления (шаг 10.22); nil — обслуживание недоступно (ErrMaintDisabled).
	Maint    routeros.Maintainer
	MaintCfg MaintConfig
	// Keys — закрытые ключи сервиса для роутеров; nil или недоступны — доступ по ключу установить нельзя.
	Keys KeyStore
	// Guard — защита записи: PC_ADMIN_ROUTER_WRITE_MODE и флаг read_only роутера.
	Guard domain.Guard
	// CommentEditAllowed — смена названия устройства (comment аренды) разрешена: роль машины reference или production.
	// Защита записи (Guard, read_only) на это действие не распространяется.
	CommentEditAllowed bool
	// EraseAfterKey — стереть пароль администратора после проверенного входа по ключу.
	EraseAfterKey bool
	// RevertTimeout — срок таймера отката ограничения SSH; SourceAddrs — адреса сервиса (IP или сети).
	RevertTimeout time.Duration
	SourceAddrs   []string
	// ConfigKeep — сколько версий конфигурации хранить на роутер (0 — domain.DefaultConfigKeep).
	ConfigKeep int
	// StoreHostnames — хранить имена хостов из DHCP; false — имя не сохраняется и не отдаётся.
	StoreHostnames bool
	// MaxClients — предел устройств на роутер (0 — domain.DefaultMaxRouterClients).
	MaxClients int
	// ActiveWindow — как недавно DHCP-клиент должен быть виден, чтобы считаться активным (0 — 15 минут).
	ActiveWindow time.Duration
	// MinInterval — минимальный интервал между попытками на один роутер.
	MinInterval time.Duration
	// Concurrency — сколько проверок идёт одновременно (на все роутеры вместе).
	Concurrency int
	Metrics     *metrics.Registry
	Logger      *slog.Logger
	// Now — часы; nil — time.Now.
	Now func() time.Time
}

const (
	metricChecks  = "pc_admin_router_checks_total"
	metricActions = "pc_admin_router_actions_total"
)

// Service — проверка связи с роутерами. Безопасен для горутин.
type Service struct {
	o     Options
	sem   chan struct{}
	locks sync.Map // id роутера → *sync.Mutex
	// heavy — общий замок парка: не больше одной тяжёлой операции обслуживания (перезагрузка, обновление, прошивка) за раз.
	heavy  sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu sync.Mutex
	// running — идёт пачка (любого вида; одновременно не больше одной); batches — последняя пачка каждого вида.
	running bool
	batches map[string]BatchStatus
}

// New создаёт сервис.
func New(o Options) (*Service, error) {
	switch {
	case o.Store == nil || o.Checker == nil || o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("routers: не заданы зависимости")
	case o.MinInterval < 0:
		return nil, errors.New("routers: минимальный интервал не может быть отрицательным")
	case o.Concurrency < 1:
		return nil, errors.New("routers: предел параллельности должен быть не меньше 1")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Metrics.Counter(metricChecks, "Проверки связи с роутерами по коду результата.", "result")
	o.Metrics.Counter(metricActions, "Действия по запросу над роутерами (конфигурация, журнал) по итогу.", "action", "result")
	o.Metrics.Counter(metricPolls, "Опросы роутеров планировщиком по профилю и итогу (ok, partial или код ошибки).", "profile", "result")
	o.Metrics.Counter(metricCollects, "Сборы устройств с роутеров по итогу (ok, partial) или коду ошибки.", "result")
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{o: o, sem: make(chan struct{}, o.Concurrency), ctx: ctx, cancel: cancel}, nil
}

// Close останавливает пачку (текущая проверка доводится до конца по своим срокам) и дожидается её.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// Result — итог проверки.
type Result struct {
	Router  domain.Router
	Outcome domain.RouterCheckOutcome
}

func (s *Service) lockFor(id string) *sync.Mutex {
	m, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// Check проверяет связь с роутером: один вход и команды чтения. До подключения отказывает (ErrNoPassword, ErrPaused,
// *TooSoonError, ErrCheckInProgress, store.ErrRouterNotFound), и тогда к роутеру ничего не отправляется. Неудача
// проверки (нет связи, неверный пароль, другой ключ) — не ошибка вызова: итог в Result.Outcome и в базе; таймаут —
// *TimeoutError (итог тоже записан).
func (s *Service) Check(ctx context.Context, who Who, id string) (Result, error) {
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return Result{}, ErrCheckInProgress
	}
	defer mu.Unlock()

	p, err := s.prepare(ctx, who, id, domain.ActionRouterCheck)
	if err != nil {
		return Result{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return Result{}, err
	}
	res, cerr := s.o.Checker.Check(ctx, p.target())
	s.release()

	out := outcome(res, cerr)
	saved, err := s.save(ctx, id, out, p.rec)
	if err != nil {
		return Result{}, err
	}
	s.o.Metrics.Inc(metricChecks, resultLabel(out))
	s.o.Logger.InfoContext(ctx, "проверка роутера", "router_id", id, "result", resultLabel(out))
	result := Result{Router: saved, Outcome: out}
	if out.ErrorCode == domain.RouterErrTimeout {
		return result, &TimeoutError{Err: cerr}
	}
	return result, nil
}

// prepared — роутер, прошедший защиты до подключения, и всё нужное для входа.
type prepared struct {
	router domain.Router
	pw     domain.Secret
	// signer — закрытый ключ сервиса, если у роутера установлен доступ по ключу (тогда пароль не используется).
	signer ssh.Signer
	rec    domain.AuditRecord
	now    time.Time
}

func (p prepared) target() routeros.Target {
	t := routeros.Target{Host: p.router.Host, Port: p.router.Port, Username: p.router.Username,
		Password: p.pw.Reveal(), HostKeySHA256: p.router.HostKeyFingerprint, Legacy: p.router.LegacySSH}
	if p.signer != nil {
		t.Username, t.Password, t.Signer = p.router.Access.Username, "", p.signer
	}
	return t
}

// passwordTarget — вход администратором по паролю из реестра (даже если установлен доступ по ключу).
func (p prepared) passwordTarget() routeros.Target {
	return routeros.Target{Host: p.router.Host, Port: p.router.Port, Username: p.router.Username,
		Password: p.pw.Reveal(), HostKeySHA256: p.router.HostKeyFingerprint, Legacy: p.router.LegacySSH}
}

// prepare — защиты до подключения, общие для проверки связи и сбора: роутер есть, не без пароля, не на паузе, с
// прошлой попытки (проверки или сбора) прошёл минимальный интервал, пароль расшифровывается. Время попытки
// записывается до подключения: даже оборванная попытка учитывается интервалом. Вызывающий держит замок роутера.
// Отказ — до подключения: к роутеру ничего не отправлялось.
func (s *Service) prepare(ctx context.Context, who Who, id, action string) (prepared, error) {
	return s.prepareWith(ctx, who, id, action, false)
}

// usable — у роутера есть чем входить: пароль в реестре или установленный доступ по ключу.
func usable(r domain.Router) bool {
	if r.Access != nil {
		return true
	}
	return r.State != domain.RouterNoPass && r.PasswordSet
}

// prepareWith — prepare; skipInterval отключает проверку минимального интервала (подтверждение ограничения SSH:
// срок отката идёт, а вход по ключу не рискует блокировкой адреса). Остальные защиты действуют.
func (s *Service) prepareWith(ctx context.Context, who Who, id, action string, skipInterval bool) (prepared, error) {
	r, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return prepared{}, err
	}
	switch {
	case !usable(r):
		return prepared{}, ErrNoPassword
	case r.State == domain.RouterPaused:
		return prepared{}, ErrPaused
	}
	now := s.o.Now()
	if r.LastAttemptAt != nil && !skipInterval {
		if elapsed := now.Sub(*r.LastAttemptAt); elapsed < s.o.MinInterval {
			return prepared{}, &TooSoonError{RetryAfter: s.o.MinInterval - elapsed}
		}
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, RequestID: who.RequestID, Action: action, MachineID: id}
	if who.Quiet {
		// Фоновый автоопрос не пишет запись на каждую проверку: иначе аудит забивается рутиной. Заметные события
		// (первый ключ хоста, отказ пароля) пишутся отдельными записями как обычно.
		rec.Action = ""
	}

	var (
		pw     domain.Secret
		signer ssh.Signer
	)
	if r.Access != nil {
		if s.o.Keys == nil {
			err = routerkeys.ErrNotConfigured
		} else {
			signer, err = s.o.Keys.Load(id)
		}
	} else {
		pw, err = s.o.Store.RouterPassword(ctx, id)
	}
	if err != nil {
		if errors.Is(err, store.ErrRouterNotFound) {
			return prepared{}, err
		}
		out := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrNoKey}
		if _, serr := s.save(ctx, id, out, rec); serr != nil {
			return prepared{}, serr
		}
		return prepared{}, &SecretsError{Err: err}
	}
	if err := s.o.Store.MarkRouterAttempt(ctx, id, now); err != nil {
		return prepared{}, err
	}
	return prepared{router: r, pw: pw, signer: signer, rec: rec, now: now}, nil
}

// save записывает итог и аудит; пишется независимо от отмены запроса.
func (s *Service) save(ctx context.Context, id string, o domain.RouterCheckOutcome, rec domain.AuditRecord) (domain.Router, error) {
	rec.Result, rec.Detail = domain.ResultOK, "ok"
	if !o.OK {
		rec.Result, rec.Detail = domain.ResultError, o.ErrorCode
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.o.Store.SaveRouterCheck(sctx, id, o, s.o.Now(), rec)
}

func resultLabel(o domain.RouterCheckOutcome) string {
	if o.OK {
		return "ok"
	}
	return o.ErrorCode
}

func (s *Service) acquire(ctx context.Context) error {
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) release() { <-s.sem }

// outcome переводит итог SSH-проверки в запись для базы.
func outcome(res routeros.Result, err error) domain.RouterCheckOutcome {
	o := domain.RouterCheckOutcome{Authenticated: res.Authenticated, Fingerprint: res.Fingerprint}
	if err == nil {
		o.OK = true
		o.Identity, o.BoardName, o.Model, o.ROSVersion = res.Info.Identity, res.Info.BoardName, res.Info.Model, res.Info.Version
		if res.Info.HasUptime {
			u := res.Info.Uptime
			o.UptimeSeconds = &u
		}
		return o
	}
	var re *routeros.Error
	if errors.As(err, &re) {
		o.ErrorCode, o.ErrorDetail = string(re.Code), re.Detail
		return o
	}
	o.ErrorCode = domain.RouterErrCommandFailed
	return o
}
