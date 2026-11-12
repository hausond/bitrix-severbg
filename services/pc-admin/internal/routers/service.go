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

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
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
	// ErrBatchRunning — пачка проверок уже идёт.
	ErrBatchRunning = errors.New("пачка проверок уже идёт")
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
}

// Who — кто запросил проверку (для аудита).
type Who struct{ Actor, Caller, RequestID string }

// Options — зависимости и настройки сервиса.
type Options struct {
	Store   Store
	Checker routeros.Checker
	// MinInterval — минимальный интервал между попытками на один роутер.
	MinInterval time.Duration
	// Concurrency — сколько проверок идёт одновременно (на все роутеры вместе).
	Concurrency int
	Metrics     *metrics.Registry
	Logger      *slog.Logger
	// Now — часы; nil — time.Now.
	Now func() time.Time
}

const metricChecks = "pc_admin_router_checks_total"

// Service — проверка связи с роутерами. Безопасен для горутин.
type Service struct {
	o      Options
	sem    chan struct{}
	locks  sync.Map // id роутера → *sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu    sync.Mutex
	batch BatchStatus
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

	r, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return Result{}, err
	}
	switch {
	case r.State == domain.RouterNoPass || !r.PasswordSet:
		return Result{}, ErrNoPassword
	case r.State == domain.RouterPaused:
		return Result{}, ErrPaused
	}
	now := s.o.Now()
	if r.LastAttemptAt != nil {
		if elapsed := now.Sub(*r.LastAttemptAt); elapsed < s.o.MinInterval {
			return Result{}, &TooSoonError{RetryAfter: s.o.MinInterval - elapsed}
		}
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, RequestID: who.RequestID,
		Action: domain.ActionRouterCheck, MachineID: id}

	pw, err := s.o.Store.RouterPassword(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrRouterNotFound) {
			return Result{}, err
		}
		out := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrNoKey}
		saved, serr := s.save(ctx, id, out, rec)
		if serr != nil {
			return Result{}, serr
		}
		_ = saved
		return Result{}, &SecretsError{Err: err}
	}
	// Время попытки записывается до подключения: даже оборванная попытка учитывается интервалом.
	if err := s.o.Store.MarkRouterAttempt(ctx, id, now); err != nil {
		return Result{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return Result{}, err
	}
	res, cerr := s.o.Checker.Check(ctx, routeros.Target{Host: r.Host, Port: r.Port, Username: r.Username,
		Password: pw.Reveal(), HostKeySHA256: r.HostKeyFingerprint, Legacy: r.LegacySSH})
	s.release()

	out := outcome(res, cerr)
	saved, err := s.save(ctx, id, out, rec)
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
