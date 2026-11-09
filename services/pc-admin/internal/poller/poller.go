package poller

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"math/rand"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// Метрики автоопроса. Имён машин в метках нет (метки — вид и итог).
const (
	metricTicks    = "pc_admin_poll_ticks_total"
	metricRuns     = "pc_admin_poll_runs_total"
	metricDuration = "pc_admin_poll_run_duration_seconds"
	metricQueue    = "pc_admin_poll_queue_depth"
	metricPaused   = "pc_admin_poll_paused_machines"
)

const (
	// DefaultTickEvery — как часто планировщик проверяет, кого пора опрашивать.
	DefaultTickEvery = 30 * time.Second
	// DefaultShutdownTimeout — сколько при остановке ждать работников, которые заняты опросом.
	DefaultShutdownTimeout = 20 * time.Second
	// maxJitter — предел случайного сдвига старта опроса машины (не больше десятой доли интервала вида).
	maxJitter = 5 * time.Minute
	// queueSize — предел очереди: на практике очередь не длиннее числа машин × виды; предел — защита от разрастания.
	queueSize = 8192
)

// Clock — часы планировщика (в тестах подменяются фальшивыми).
type Clock interface {
	Now() time.Time
	// After возвращает канал, в который придёт время через d.
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Store — что планировщику нужно из базы (реализация — store.Store).
type Store interface {
	ListPollSchedule(ctx context.Context) ([]domain.PollSchedule, error)
	PollRuntimeEnabled(ctx context.Context) (bool, error)
	CountPausedMachines(ctx context.Context) (int, error)
}

// Runner опрашивает одну машину (реализация — remote.Service).
type Runner interface {
	AutoPoll(ctx context.Context, machineID string, kind domain.PollKind) (remote.AutoResult, error)
	// BulkRunning — для вида идёт ручной опрос всех машин: планировщик этот вид пропускает.
	BulkRunning(kind domain.PollKind) bool
}

// Config — расписание. Интервал 0 выключает вид.
type Config struct {
	// Enabled — автоопрос включён настройкой сервиса; выключен — планировщик только считает машины в паузе.
	Enabled bool
	// Intervals — как часто опрашивается вид.
	Intervals map[domain.PollKind]time.Duration
	// Concurrency — сколько работников опрашивают одновременно.
	Concurrency int
	// BackoffMax — предел паузы между опросами недоступной машины.
	BackoffMax time.Duration
	// TickEvery — период тиков; 0 — DefaultTickEvery.
	TickEvery time.Duration
	// ShutdownTimeout — сколько ждать работников при остановке; 0 — DefaultShutdownTimeout.
	ShutdownTimeout time.Duration
}

// Options — зависимости планировщика.
type Options struct {
	Config
	Store  Store
	Runner Runner
	// Clock — часы; nil — настоящие.
	Clock   Clock
	Metrics *metrics.Registry
	Logger  *slog.Logger
	// Jitter — сдвиг старта опроса машины по виду в пределах [0, max); nil — случайный, постоянный для процесса.
	Jitter func(machineID string, kind domain.PollKind, max time.Duration) time.Duration
}

// Scheduler — планировщик автоопроса. Безопасен для горутин; один экземпляр на базу (SQLite).
type Scheduler struct {
	o       Options
	started time.Time

	queue chan job
	mu    sync.Mutex
	// pending — вид машины в очереди или в работе: повторно не ставится.
	pending map[job]struct{}

	startOnce sync.Once
	wg        sync.WaitGroup
	lastTick  atomic.Int64 // UnixNano; 0 — тиков не было
}

// job — опрос вида kind на машине machineID.
type job struct {
	machineID string
	kind      domain.PollKind
}

// New создаёт планировщик; настройки проверяет.
func New(o Options) (*Scheduler, error) {
	switch {
	case o.Store == nil || o.Runner == nil || o.Metrics == nil || o.Logger == nil:
		return nil, errors.New("poller: не заданы зависимости")
	case o.Concurrency < 1:
		return nil, errors.New("poller: число работников должно быть не меньше 1")
	case o.Intervals[domain.PollStatus] <= 0:
		return nil, errors.New("poller: не задан интервал опроса состояния")
	}
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	if o.TickEvery <= 0 {
		o.TickEvery = DefaultTickEvery
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = DefaultShutdownTimeout
	}
	if o.Jitter == nil {
		o.Jitter = randomJitter(rand.Uint32())
	}
	o.Metrics.Counter(metricTicks, "Проверки расписания автоопроса.")
	o.Metrics.Counter(metricRuns, "Попытки автоопроса по видам и итогам.", "kind", "result")
	o.Metrics.Histogram(metricDuration, "Длительность автоопроса одной машины по видам.", metrics.DurationBuckets, "kind")
	o.Metrics.Gauge(metricQueue, "Сколько опросов ждёт в очереди автоопроса.")
	o.Metrics.Gauge(metricPaused, "Сколько машин автоопрос не опрашивает из-за отказа во входе.")
	return &Scheduler{o: o, queue: make(chan job, queueSize), pending: map[job]struct{}{}}, nil
}

// randomJitter — сдвиг по хешу id машины, вида и случайной соли процесса: у разных машин он разный, у одной машины
// постоянный, поэтому расписание не «скачет».
func randomJitter(salt uint32) func(string, domain.PollKind, time.Duration) time.Duration {
	return func(id string, kind domain.PollKind, max time.Duration) time.Duration {
		if max <= 0 {
			return 0
		}
		h := fnv.New64a()
		_, _ = h.Write([]byte(id + "/" + string(kind) + "/" + strconv.FormatUint(uint64(salt), 10)))
		return time.Duration(h.Sum64() % uint64(max))
	}
}

// LastTick — когда планировщик в последний раз проверял расписание; ok == false — ещё не проверял.
func (s *Scheduler) LastTick() (time.Time, bool) {
	n := s.lastTick.Load()
	if n == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, n).UTC(), true
}

// Start запускает работников (один раз). Они живут, пока не отменён ctx.
func (s *Scheduler) Start(ctx context.Context) {
	s.startOnce.Do(func() {
		s.started = s.o.Clock.Now()
		for i := 0; i < s.o.Concurrency; i++ {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.work(ctx)
			}()
		}
	})
}

// Run запускает работников и тики, пока не отменён ctx; затем ждёт работников не дольше ShutdownTimeout.
func (s *Scheduler) Run(ctx context.Context) {
	s.Start(ctx)
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			s.shutdown()
			return
		case <-s.o.Clock.After(s.o.TickEvery):
			s.Tick(ctx)
		}
	}
}

// shutdown ждёт работников: их SSH-сеансы уже отменены тем же ctx, опрос не оставляет полузаписанных снимков
// (снимок заменяется одной транзакцией только после ответа машины).
func (s *Scheduler) shutdown() {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	t := time.NewTimer(s.o.ShutdownTimeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		s.o.Logger.Warn("автоопрос: работники не остановились в срок", "timeout", s.o.ShutdownTimeout.String())
	}
}

// Idle — очередь пуста и никто не опрашивает (для тестов).
func (s *Scheduler) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending) == 0
}

type candidate struct {
	job
	last time.Time
}

// Tick проверяет расписание и ставит «созревшие» опросы в очередь; возвращает, сколько поставлено.
func (s *Scheduler) Tick(ctx context.Context) int {
	now := s.o.Clock.Now()
	s.lastTick.Store(now.UnixNano())
	s.o.Metrics.Inc(metricTicks)

	schedule, err := s.o.Store.ListPollSchedule(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.o.Logger.Error("автоопрос: расписание не прочитано", "err", err.Error())
		}
		return 0
	}
	paused := 0
	for _, sc := range schedule {
		if sc.PausedReason != "" {
			paused++
		}
	}
	s.o.Metrics.Set(metricPaused, float64(paused))
	s.setQueueGauge()
	if !s.o.Enabled {
		return 0
	}
	runtime, err := s.o.Store.PollRuntimeEnabled(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.o.Logger.Error("автоопрос: выключатель не прочитан", "err", err.Error())
		}
		return 0
	}
	if !runtime {
		return 0
	}

	var due []candidate
	for _, kind := range domain.PollKinds {
		if s.o.Intervals[kind] <= 0 || s.o.Runner.BulkRunning(kind) {
			continue
		}
		for _, sc := range schedule {
			if s.isDue(now, sc, kind) {
				due = append(due, candidate{job: job{machineID: sc.MachineID, kind: kind}, last: sc.Kinds[kind].LastAttempt})
			}
		}
	}
	// Самые давно не опрошенные — первыми (не опрошенные ни разу — раньше всех); при равенстве — по виду и id.
	sort.SliceStable(due, func(i, j int) bool {
		if !due[i].last.Equal(due[j].last) {
			return due[i].last.Before(due[j].last)
		}
		if due[i].kind != due[j].kind {
			return kindOrder(due[i].kind) < kindOrder(due[j].kind)
		}
		return due[i].machineID < due[j].machineID
	})
	// Одна машина — один опрос за раз: остальные виды «созревшей» машины ждут следующего тика, а не конкурируют за её
	// сеанс (SSH-сеанс на машину один, занятую машину опрос пропускает).
	busy := s.pendingMachines()
	queued := 0
	for _, c := range due {
		if busy[c.machineID] {
			continue
		}
		if s.enqueue(c.job) {
			busy[c.machineID] = true
			queued++
		}
	}
	s.setQueueGauge()
	s.o.Logger.Debug("автоопрос: тик", "machines", len(schedule), "due", len(due), "queued", queued, "paused", paused)
	return queued
}

func kindOrder(k domain.PollKind) int {
	for i, x := range domain.PollKinds {
		if x == k {
			return i
		}
	}
	return len(domain.PollKinds)
}

// isDue — пора ли опрашивать машину по виду kind.
func (s *Scheduler) isDue(now time.Time, sc domain.PollSchedule, kind domain.PollKind) bool {
	if sc.PausedReason != "" {
		return false
	}
	interval := s.o.Intervals[kind]
	if kind.Heavy() {
		// Офлайн-машины не долбим впустую: тяжёлые виды — только если по свежему снимку состояния машина онлайн.
		// Как только она ответила, устаревшие снимки догоняются в обычном порядке (сначала самые старые).
		if sc.Online == nil || !*sc.Online || now.Sub(sc.StatusCollectedAt) > 2*s.o.Intervals[domain.PollStatus] {
			return false
		}
	}
	st := sc.Kinds[kind]
	jitter := s.o.Jitter(sc.MachineID, kind, min(interval/10, maxJitter))
	if st.LastAttempt.IsZero() {
		// Ни разу не опрашивали: старт разнесён по времени, чтобы не было залпа в одну минуту.
		return !now.Before(s.started.Add(jitter))
	}
	return !now.Before(st.LastAttempt.Add(s.wait(kind, st.Failures)).Add(jitter))
}

// wait — пауза после последней попытки: интервал вида, а у недоступной машины — 1×, 2×, 4×… интервала до предела
// (PC_ADMIN_POLL_BACKOFF_MAX; но не меньше самого интервала). failures — сколько попыток подряд не достучались.
func (s *Scheduler) wait(kind domain.PollKind, failures int) time.Duration {
	interval := s.o.Intervals[kind]
	limit := max(s.o.BackoffMax, interval)
	w := interval
	for i := 1; i < failures && w < limit; i++ {
		w *= 2
	}
	return min(w, limit)
}

// pendingMachines — машины, у которых опрос стоит в очереди или идёт.
func (s *Scheduler) pendingMachines() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]bool, len(s.pending))
	for j := range s.pending {
		out[j.machineID] = true
	}
	return out
}

func (s *Scheduler) enqueue(j job) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pending[j]; ok {
		return false
	}
	select {
	case s.queue <- j:
		s.pending[j] = struct{}{}
		return true
	default:
		s.o.Logger.Warn("автоопрос: очередь переполнена, опрос отложен до следующего тика", "kind", string(j.kind))
		return false
	}
}

func (s *Scheduler) done(j job) {
	s.mu.Lock()
	delete(s.pending, j)
	s.mu.Unlock()
	s.setQueueGauge()
}

func (s *Scheduler) setQueueGauge() { s.o.Metrics.Set(metricQueue, float64(len(s.queue))) }

// work — работник: берёт опросы из очереди, пока не отменён ctx.
func (s *Scheduler) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-s.queue:
			s.run(ctx, j)
			s.done(j)
		}
	}
}

// run выполняет один опрос. Рабочий выключатель, ручной опрос всех машин и пауза машины проверяются заново: пока опрос
// ждал в очереди, они могли измениться.
func (s *Scheduler) run(ctx context.Context, j job) {
	if ctx.Err() != nil {
		return
	}
	if on, err := s.o.Store.PollRuntimeEnabled(ctx); err != nil || !on || s.o.Runner.BulkRunning(j.kind) {
		s.o.Metrics.Inc(metricRuns, string(j.kind), "skipped")
		return
	}
	start := s.o.Clock.Now()
	res, err := s.o.Runner.AutoPoll(ctx, j.machineID, j.kind)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			s.o.Metrics.Inc(metricRuns, string(j.kind), "error")
			s.o.Logger.Warn("автоопрос не выполнен", "machine_id", j.machineID, "kind", string(j.kind), "err", err.Error())
		}
	case res.Status == remote.AutoDone:
		result := "ok"
		if res.Code != "" {
			result = res.Code
		}
		s.o.Metrics.Inc(metricRuns, string(j.kind), result)
		s.o.Metrics.Observe(metricDuration, s.o.Clock.Now().Sub(start), string(j.kind))
	case res.Status == remote.AutoCanceled:
	default:
		s.o.Metrics.Inc(metricRuns, string(j.kind), string(res.Status))
	}
}
