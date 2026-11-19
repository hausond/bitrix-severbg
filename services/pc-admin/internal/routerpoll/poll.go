// Package routerpoll — планировщик опроса роутеров MikroTik по расписанию (шаги 10.18c и 10.21). Только чтение: те же
// команды, тот же SSH-сеанс и те же защиты, что у ручного сбора (routers.Service.Poll). Планировщик решает, КОГДА и КОГО
// опрашивать, а не КАК:
//   - опрашиваются роутеры с включённым опросом (routers.poll_enabled), не на паузе и с учётными данными — как у
//     опроса шага 10.18c; общий предел параллельности — PC_ADMIN_ROUTER_CONCURRENCY;
//   - у каждого роутера свой срок (next_due_at в базе); первое назначение и срок после перезапуска раздвигаются
//     детерминированным смещением по id, чтобы роутеры не опрашивались разом;
//   - профили light (проверка связи; с PC_ADMIN_ROUTER_POLL_COLLECT — клиенты и соседи), sections (разделы данных) и
//     config (снимок конфигурации) выполняются в одном сеансе, если подошло время нескольких;
//   - после неудачи следующая попытка — через PC_ADMIN_ROUTER_POLL_BACKOFF_MAX (как на эталоне, без наращивания), после
//     удачи — через обычный интервал; отказ входа ставит роутер на паузу без повторов;
//   - общий предохранитель: несколько роутеров с отказом входа за короткое окно останавливают все автоматические
//     подключения (halted), снять остановку может только человек;
//   - сетевая проблема на нашей стороне (за окно не ответила по сети половина опрошенных роутеров) не считается
//     недоступностью роутеров: backoff не растёт, события router_unreachable не создаются, создаётся одно network_issue.
//
// Ни адрес, ни название, ни логин роутера в журнал и метрики не попадают — только id и код.
package routerpoll

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/store"
)

const (
	metricRunning      = "pc_admin_router_poller_running"
	metricHalted       = "pc_admin_router_poller_halted"
	metricNetworkIssue = "pc_admin_router_poller_network_issue"
	metricInflight     = "pc_admin_router_poller_inflight"
	metricHalts        = "pc_admin_router_poller_halts_total"
	metricDeferred     = "pc_admin_router_poller_deferred_total"

	// busyRetry — через сколько повторить опрос роутера, который занят ручным действием.
	busyRetry = time.Minute
	// cleanupEvery — как часто выполняется чистка событий и пропавших устройств.
	cleanupEvery = 24 * time.Hour
)

// Store — база сервиса (реализация — store.Store).
type Store interface {
	ListPollTargets(ctx context.Context) ([]store.PollTarget, error)
	ScheduleRouterPoll(ctx context.Context, id string, at time.Time) error
	MarkPollDeferred(ctx context.Context, id string, next time.Time, code string, now time.Time) error
	PollerState(ctx context.Context) (domain.PollerState, error)
	HaltPoller(ctx context.Context, reason string, now time.Time, details map[string]string) (bool, error)
	ResumePoller(ctx context.Context, now time.Time, a domain.AuditRecord) (bool, error)
	RecordPollCycle(ctx context.Context, now time.Time, dispatched, networkIssue bool, details map[string]string) error
	CleanupRouterData(ctx context.Context, now time.Time, eventsKeep time.Duration) (events, clients int64, err error)
	ReconcileRouterEvents(ctx context.Context, now time.Time) error
	AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error
}

// Router — опрос одного роутера (реализация — routers.Service).
type Router interface {
	Poll(ctx context.Context, who routers.Who, id string, req routers.PollRequest) (routers.PollOutcome, error)
}

// Backuper — плановые бинарные бэкапы роутеров (шаг 10.22; реализация — routers.Service). Бэкап — запись на роутер
// (создаёт файл), поэтому он идёт отдельным сеансом теми же защитами записи, что и ручной, а не внутри сеанса опроса,
// который только читает.
type Backuper interface {
	BackupDue(ctx context.Context) ([]string, error)
	ScheduledBackup(ctx context.Context, id string) error
}

// Options — зависимости и настройки.
type Options struct {
	Store   Store
	Routers Router
	// Backups — плановые бэкапы; nil — выключены.
	Backups Backuper
	Config  config.RouterPoll
	Metrics *metrics.Registry
	Logger  *slog.Logger
	// Now — часы; nil — time.Now.
	Now func() time.Time
}

// result — последний итог опроса роутера (для сетевой эвристики).
type result struct {
	at      time.Time
	netFail bool
}

// Scheduler — планировщик. Безопасен для горутин.
type Scheduler struct {
	o      Options
	policy domain.PollPolicy

	mu sync.Mutex
	// enabled — рантайм-переключатель; стартовое значение — Config.Enabled, не переживает перезапуск.
	enabled bool
	// halted — зеркало остановки предохранителем (источник истины — база).
	halted   bool
	started  bool
	inflight map[string]bool
	results  map[string]result
	// authFails — роутеры с отказом входа в окне предохранителя.
	authFails   map[string]time.Time
	lastCleanup time.Time
	lastIssue   bool

	wg sync.WaitGroup
}

// New создаёт планировщик (не запускает).
func New(o Options) (*Scheduler, error) {
	if o.Store == nil || o.Routers == nil || o.Metrics == nil || o.Logger == nil {
		return nil, errors.New("routerpoll: не заданы зависимости")
	}
	if o.Config.Concurrency < 1 {
		return nil, errors.New("routerpoll: предел параллельности должен быть не меньше 1")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Metrics.Gauge(metricRunning, "Планировщик опроса роутеров работает (1) или выключен (0).")
	o.Metrics.Gauge(metricHalted, "Планировщик остановлен предохранителем (1).")
	o.Metrics.Gauge(metricNetworkIssue, "Сетевая проблема на нашей стороне (1).")
	o.Metrics.Gauge(metricInflight, "Опросов роутеров идёт сейчас.")
	o.Metrics.Counter(metricHalts, "Остановки планировщика предохранителем.")
	o.Metrics.Counter(metricDeferred, "Опросы, не начатые из-за защиты (причина — метка).", "reason")
	s := &Scheduler{
		o: o,
		policy: domain.PollPolicy{Collect: o.Config.Collect, LightInterval: o.Config.Interval, SectionsInterval: o.Config.SectionsInterval,
			ConfigInterval: o.Config.ConfigInterval, MaxBackoff: o.Config.MaxBackoff},
		enabled:   o.Config.Enabled,
		inflight:  map[string]bool{},
		results:   map[string]result{},
		authFails: map[string]time.Time{},
	}
	s.setGauge(metricRunning, s.enabled)
	return s, nil
}

func (s *Scheduler) now() time.Time { return s.o.Now() }

func (s *Scheduler) setGauge(name string, on bool) {
	v := 0.0
	if on {
		v = 1
	}
	s.o.Metrics.Set(name, v)
}

// Run работает, пока не отменён ctx: просматривает расписание каждые Config.Tick. Перед возвратом дожидается
// начатых опросов (они отменяются тем же ctx).
func (s *Scheduler) Run(ctx context.Context) {
	defer s.wg.Wait()
	s.Tick(ctx)
	t := time.NewTicker(s.o.Config.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}

// Wait дожидается начатых опросов (для тестов и остановки).
func (s *Scheduler) Wait() { s.wg.Wait() }

type candidate struct {
	t    store.PollTarget
	prof domain.PollProfiles
}

// Tick — один проход по расписанию: чистка, назначение сроков, запуск опросов, которым пора (не больше свободных
// мест). Возвращает число запущенных опросов; сами опросы идут в фоне (Wait дожидается).
func (s *Scheduler) Tick(ctx context.Context) int {
	now := s.now()
	if err := s.o.Store.ReconcileRouterEvents(ctx, now); err != nil {
		s.o.Logger.WarnContext(ctx, "события паузы роутеров не сверены", "error", err)
	}
	s.maybeCleanup(ctx, now)
	st, err := s.o.Store.PollerState(ctx)
	if err != nil {
		s.o.Logger.WarnContext(ctx, "состояние планировщика не прочитано", "error", err)
		return 0
	}
	s.mu.Lock()
	s.halted = st.Halted
	enabled := s.enabled
	first := !s.started
	s.started = true
	issue := s.networkIssueLocked(now)
	s.mu.Unlock()
	s.setGauge(metricHalted, st.Halted)
	s.setGauge(metricRunning, enabled && !st.Halted)
	s.setGauge(metricNetworkIssue, issue)
	if !enabled || st.Halted {
		s.recordCycle(ctx, now, false, issue)
		return 0
	}
	targets, err := s.o.Store.ListPollTargets(ctx)
	if err != nil {
		s.o.Logger.WarnContext(ctx, "роутеры в опросе не прочитаны", "error", err)
		return 0
	}
	var due []candidate
	for _, t := range targets {
		if t.State == domain.RouterPaused || t.State == domain.RouterNoPass || !t.HasPassword || s.isInflight(t.RouterID) {
			continue
		}
		switch {
		case t.NextDueAt == nil:
			s.schedule(ctx, t.RouterID, now.Add(domain.Jitter(t.RouterID, s.policy.LightInterval)))
			continue
		case first && !t.NextDueAt.After(now):
			// После перезапуска просроченные роутеры раздвигаются, а не опрашиваются разом.
			s.schedule(ctx, t.RouterID, now.Add(domain.Jitter(t.RouterID, s.policy.LightInterval)))
			continue
		}
		if prof, ok := s.policy.DueProfiles(now, t.PollState); ok {
			due = append(due, candidate{t, prof})
		}
	}
	sort.Slice(due, func(i, j int) bool {
		a, b := due[i].t, due[j].t
		if !a.NextDueAt.Equal(*b.NextDueAt) {
			return a.NextDueAt.Before(*b.NextDueAt)
		}
		return a.RouterID < b.RouterID
	})
	dispatched := 0
	for _, c := range due {
		if !s.reserve(c.t.RouterID) {
			break
		}
		dispatched++
		s.wg.Add(1)
		go func(c candidate) {
			defer s.wg.Done()
			defer s.release(c.t.RouterID)
			s.poll(ctx, c.t, c.prof)
		}(c)
	}
	dispatched += s.dispatchBackups(ctx)
	s.recordCycle(ctx, now, dispatched > 0, issue)
	return dispatched
}

// dispatchBackups запускает плановые бэкапы, которым пора (интервал PC_ADMIN_ROUTER_BACKUP_INTERVAL; 0 — выключены),
// на свободные места. Роутер, который сейчас опрашивается, пропускается до следующего прохода.
func (s *Scheduler) dispatchBackups(ctx context.Context) int {
	if s.o.Backups == nil {
		return 0
	}
	ids, err := s.o.Backups.BackupDue(ctx)
	if err != nil {
		s.o.Logger.WarnContext(ctx, "роутеры для планового бэкапа не прочитаны", "error", err)
		return 0
	}
	n := 0
	for _, id := range ids {
		if s.isInflight(id) {
			continue
		}
		if !s.reserve(id) {
			break
		}
		n++
		s.wg.Add(1)
		go func(id string) {
			defer s.wg.Done()
			defer s.release(id)
			if err := s.o.Backups.ScheduledBackup(ctx, id); err != nil && ctx.Err() == nil {
				s.o.Logger.InfoContext(ctx, "плановый бэкап роутера не выполнен", "router_id", id)
			}
		}(id)
	}
	return n
}

func (s *Scheduler) isInflight(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight[id]
}

// reserve занимает место под опрос роутера; false — свободных мест нет.
func (s *Scheduler) reserve(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.inflight) >= s.o.Config.Concurrency {
		return false
	}
	s.inflight[id] = true
	s.o.Metrics.Set(metricInflight, float64(len(s.inflight)))
	return true
}

func (s *Scheduler) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, id)
	s.o.Metrics.Set(metricInflight, float64(len(s.inflight)))
}

func (s *Scheduler) schedule(ctx context.Context, id string, at time.Time) {
	if err := s.o.Store.ScheduleRouterPoll(ctx, id, at); err != nil && ctx.Err() == nil {
		s.o.Logger.WarnContext(ctx, "срок опроса не записан", "router_id", id, "error", err)
	}
}

func (s *Scheduler) recordCycle(ctx context.Context, now time.Time, dispatched, issue bool) {
	s.mu.Lock()
	changed := issue != s.lastIssue
	s.lastIssue = issue
	s.mu.Unlock()
	if !dispatched && !changed {
		return
	}
	var details map[string]string
	if issue {
		details = domain.Details("window_seconds", itoa(int(s.o.Config.BreakerWindow.Seconds())))
	}
	if err := s.o.Store.RecordPollCycle(ctx, now, dispatched, issue, details); err != nil && ctx.Err() == nil {
		s.o.Logger.WarnContext(ctx, "цикл опроса не записан", "error", err)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func (s *Scheduler) maybeCleanup(ctx context.Context, now time.Time) {
	s.mu.Lock()
	due := s.lastCleanup.IsZero() || now.Sub(s.lastCleanup) >= cleanupEvery
	if due {
		s.lastCleanup = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	ev, cl, err := s.o.Store.CleanupRouterData(ctx, now, s.o.Config.EventsRetention)
	if err != nil {
		if ctx.Err() == nil {
			s.o.Logger.WarnContext(ctx, "чистка данных роутеров не выполнена", "error", err)
		}
		return
	}
	s.o.Logger.InfoContext(ctx, "чистка данных роутеров", "events_deleted", ev, "clients_deleted", cl)
}

// scheduler — от чьего имени идёт опрос. Quiet: в аудит каждый опрос не пишется (только остановка предохранителем,
// возобновление и ручные действия).
var scheduler = routers.Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, RequestID: "scheduler", Quiet: true}

// poll опрашивает один роутер и разбирает отказы до подключения.
func (s *Scheduler) poll(ctx context.Context, t store.PollTarget, prof domain.PollProfiles) {
	out, err := s.o.Routers.Poll(ctx, scheduler, t.RouterID, routers.PollRequest{CheckOnly: !s.policy.Collect, Profiles: prof,
		Decide: func(o domain.RouterCheckOutcome) routers.PollDecision { return s.decide(t, o) }})
	now := s.now()
	var tooSoon *routers.TooSoonError
	var secrets *routers.SecretsError
	switch {
	case err == nil:
		s.afterPoll(ctx, t.RouterID, out)
	case errors.Is(err, store.ErrRouterNotFound) || ctx.Err() != nil:
	case errors.Is(err, routers.ErrCheckInProgress), errors.Is(err, routers.ErrCollectInProgress),
		errors.Is(err, routers.ErrRefreshInProgress):
		s.o.Metrics.Inc(metricDeferred, "busy")
		s.schedule(ctx, t.RouterID, now.Add(busyRetry))
	case errors.As(err, &tooSoon):
		s.o.Metrics.Inc(metricDeferred, "too_soon")
		s.schedule(ctx, t.RouterID, now.Add(tooSoon.RetryAfter+time.Second))
	case errors.Is(err, routers.ErrPaused):
		s.deferWith(ctx, t.RouterID, now, "paused")
	case errors.Is(err, routers.ErrNoPassword):
		s.deferWith(ctx, t.RouterID, now, "no_password")
	case errors.As(err, &secrets):
		s.deferWith(ctx, t.RouterID, now, domain.RouterErrNoKey)
	default:
		s.o.Logger.WarnContext(ctx, "опрос роутера не выполнен", "router_id", t.RouterID, "error", err)
		s.schedule(ctx, t.RouterID, now.Add(s.policy.LightInterval))
	}
}

func (s *Scheduler) deferWith(ctx context.Context, id string, now time.Time, code string) {
	s.o.Metrics.Inc(metricDeferred, code)
	if err := s.o.Store.MarkPollDeferred(ctx, id, now.Add(s.policy.LightInterval), code, now); err != nil && ctx.Err() == nil {
		s.o.Logger.WarnContext(ctx, "отказ опроса не записан", "router_id", id, "error", err)
	}
}

// decide принимает решение по итогу сеанса до его записи: сетевая эвристика должна учесть этот итог раньше, чем
// он попадёт в базу. Удача сбрасывает счётчик неудач; отказ входа (роутер встаёт на паузу) счётчик не растит;
// сетевая неудача при сетевой проблеме на нашей стороне тоже не растит счётчик и не создаёт событие недоступности.
func (s *Scheduler) decide(t store.PollTarget, o domain.RouterCheckOutcome) routers.PollDecision {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[t.RouterID] = result{at: now, netFail: !o.OK && domain.IsNetworkFailure(o.ErrorCode)}
	issue := s.networkIssueLocked(now)
	failures := t.ConsecutiveFailures
	d := routers.PollDecision{}
	switch {
	case o.OK:
		failures = 0
	case domain.IsPausingFailure(o.ErrorCode):
	case issue && domain.IsNetworkFailure(o.ErrorCode):
		d.SuppressUnreachable = true
	default:
		failures++
	}
	d.Failures = failures
	if o.OK {
		d.NextDue = s.policy.NextAfterSuccess(now)
	} else {
		d.NextDue = s.policy.NextAfterFailure(now)
	}
	return d
}

// networkIssueLocked — за окно предохранителя не ответила по сети не меньше половины опрошенных роутеров (и их не
// меньше NetworkMinSample). Устаревшие итоги отбрасываются. Вызывающий держит s.mu.
func (s *Scheduler) networkIssueLocked(now time.Time) bool {
	cutoff := now.Add(-s.o.Config.BreakerWindow)
	sample, fails := 0, 0
	for id, r := range s.results {
		if r.at.Before(cutoff) {
			delete(s.results, id)
			continue
		}
		sample++
		if r.netFail {
			fails++
		}
	}
	return sample >= s.o.Config.NetworkMinSample && fails*2 >= sample
}

// afterPoll — общий предохранитель: отказы входа у BreakerThreshold роутеров за BreakerWindow останавливают все
// автоматические подключения. Остановка пишется в базу (переживает перезапуск) и в аудит.
func (s *Scheduler) afterPoll(ctx context.Context, id string, out routers.PollOutcome) {
	if out.Outcome.OK || out.Outcome.ErrorCode != domain.RouterErrAuthFailed {
		return
	}
	now := s.now()
	s.mu.Lock()
	cutoff := now.Add(-s.o.Config.BreakerWindow)
	for k, at := range s.authFails {
		if at.Before(cutoff) {
			delete(s.authFails, k)
		}
	}
	s.authFails[id] = now
	n := len(s.authFails)
	trip := n >= s.o.Config.BreakerThreshold && !s.halted
	if trip {
		s.halted = true
	}
	s.mu.Unlock()
	if !trip {
		return
	}
	hctx := context.WithoutCancel(ctx)
	changed, err := s.o.Store.HaltPoller(hctx, domain.HaltAuthBreaker, now,
		domain.Details("routers", itoa(n), "window_seconds", itoa(int(s.o.Config.BreakerWindow.Seconds()))))
	if err != nil {
		s.o.Logger.ErrorContext(ctx, "остановка планировщика не записана", "error", err)
		return
	}
	if !changed {
		return
	}
	s.o.Metrics.Inc(metricHalts)
	s.setGauge(metricHalted, true)
	s.setGauge(metricRunning, false)
	s.o.Logger.ErrorContext(ctx, "планировщик остановлен предохранителем: отказы входа у нескольких роутеров",
		"routers", n, "window", s.o.Config.BreakerWindow.String())
	rec := domain.AuditRecord{Actor: scheduler.Actor, Caller: scheduler.Caller, RequestID: scheduler.RequestID,
		Action: domain.ActionRouterHaltedByBreaker, Result: domain.ResultError, Detail: "routers=" + itoa(n)}
	if err := s.o.Store.AppendAudit(hctx, rec, now); err != nil {
		s.o.Logger.WarnContext(ctx, "аудит остановки не записан", "error", err)
	}
}

// Status — состояние планировщика для API.
type Status struct {
	// State — domain.PollerOff, PollerRunning или PollerHalted.
	State          string
	EnvEnabled     bool
	RuntimeEnabled bool
	HaltedReason   string
	HaltedAt       *time.Time
	LastCycleAt    *time.Time
	NetworkIssue   bool
	PollingRouters int
	Config         config.RouterPoll
}

// Status возвращает состояние планировщика.
func (s *Scheduler) Status(ctx context.Context) (Status, error) {
	st, err := s.o.Store.PollerState(ctx)
	if err != nil {
		return Status{}, err
	}
	targets, err := s.o.Store.ListPollTargets(ctx)
	if err != nil {
		return Status{}, err
	}
	s.mu.Lock()
	enabled := s.enabled
	s.mu.Unlock()
	out := Status{State: domain.PollerRunning, EnvEnabled: s.o.Config.Enabled, RuntimeEnabled: enabled,
		HaltedReason: st.HaltedReason, HaltedAt: st.HaltedAt, LastCycleAt: st.LastCycleAt, NetworkIssue: st.NetworkIssue,
		PollingRouters: len(targets), Config: s.o.Config}
	switch {
	case st.Halted:
		out.State = domain.PollerHalted
	case !enabled:
		out.State = domain.PollerOff
	}
	return out, nil
}

// Enable включает планировщик (рантайм-переключатель; остановку предохранителем не снимает). Возвращает true, если
// состояние изменилось.
func (s *Scheduler) Enable() bool { return s.setEnabled(true) }

// Disable выключает планировщик: новые опросы не начинаются, идущие доводятся до конца.
func (s *Scheduler) Disable() bool { return s.setEnabled(false) }

func (s *Scheduler) setEnabled(on bool) bool {
	s.mu.Lock()
	changed := s.enabled != on
	s.enabled = on
	s.mu.Unlock()
	s.setGauge(metricRunning, on && !s.isHalted())
	return changed
}

func (s *Scheduler) isHalted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halted
}

// Resume снимает остановку предохранителем (только по команде человека; rec — запись аудита с его именем). Окно
// отказов входа очищается: счёт начинается заново. Возвращает false, если планировщик не был остановлен.
func (s *Scheduler) Resume(ctx context.Context, rec domain.AuditRecord) (bool, error) {
	changed, err := s.o.Store.ResumePoller(ctx, s.now(), rec)
	if err != nil {
		return false, err
	}
	if changed {
		s.mu.Lock()
		s.halted = false
		s.authFails = map[string]time.Time{}
		s.mu.Unlock()
		s.setGauge(metricHalted, false)
		s.setGauge(metricRunning, s.enabledNow())
	}
	return changed, nil
}

func (s *Scheduler) enabledNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}
