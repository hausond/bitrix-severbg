package poller

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/store"
)

// t0 — начало фальшивого времени тестов.
var t0 = time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)

// fakeClock — фальшивые часы: время идёт только от Advance.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []fakeWaiter
}

type fakeWaiter struct {
	at time.Time
	ch chan time.Time
}

func newClock() *fakeClock { return &fakeClock{now: t0} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, fakeWaiter{at: c.now.Add(d), ch: ch})
	return ch
}

// Advance двигает время и будит ожидающих.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if !w.at.After(c.now) {
			w.ch <- c.now
		} else {
			kept = append(kept, w)
		}
	}
	c.waiters = kept
}

// waiting — сколько ожидающих After.
func (c *fakeClock) waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

// syncBuffer — буфер журнала для чтения из теста.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// env — база, часы, метрики и журнал теста.
type env struct {
	t     *testing.T
	st    *store.Store
	clock *fakeClock
	reg   *metrics.Registry
	logs  *syncBuffer
	log   *slog.Logger
	path  string
}

func newEnv(t *testing.T) *env { return newEnvWith(t) }

// newEnvKey — окружение с ключом шифрования (нужен для паролей машин).
func newEnvKey(t *testing.T) *env {
	t.Helper()
	box, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return newEnvWith(t, store.WithSecretBox(box))
}

func newEnvWith(t *testing.T, opts ...store.Option) *env {
	t.Helper()
	e := &env{t: t, clock: newClock(), reg: metrics.New(), logs: &syncBuffer{}, path: filepath.Join(tempDir(t), "pc-admin.db")}
	e.log = slog.New(slog.NewJSONHandler(io.MultiWriter(e.logs), &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.st = e.open(opts...)
	return e
}

func (e *env) open(opts ...store.Option) *store.Store {
	st, err := store.Open(context.Background(), e.path, e.clock.Now, opts...)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = st.Close() })
	return st
}

// addMachine добавляет машину в реестр и возвращает её id.
func (e *env) addMachine(ip string) string {
	e.t.Helper()
	m := domain.Machine{ID: reqid.New(), Name: "Тестовая машина " + ip, IP: ip, CreatedAt: e.clock.Now(), UpdatedAt: e.clock.Now()}
	rec := domain.AuditRecord{Actor: "test", Caller: "test", Action: domain.ActionMachineCreate, Result: domain.ResultOK, RequestID: reqid.New()}
	if err := e.st.CreateMachine(context.Background(), m, rec); err != nil {
		e.t.Fatal(err)
	}
	return m.ID
}

// zeroJitter — без случайного сдвига (время опроса определяют только интервалы).
func zeroJitter(string, domain.PollKind, time.Duration) time.Duration { return 0 }

// options — настройки планировщика для тестов: состояние раз в 10 минут, порты — в 30, ПО — в 2 часа, брандмауэр выключен.
func (e *env) options(r Runner, mod func(*Options)) Options {
	o := Options{
		Config: Config{
			Enabled: true,
			Intervals: map[domain.PollKind]time.Duration{
				domain.PollStatus: 10 * time.Minute, domain.PollPorts: 30 * time.Minute, domain.PollSoftware: 2 * time.Hour,
			},
			Concurrency: 2, BackoffMax: time.Hour, ShutdownTimeout: 2 * time.Second,
		},
		Store: e.st, Runner: r, Clock: e.clock, Metrics: e.reg, Logger: e.log, Jitter: zeroJitter,
	}
	if mod != nil {
		mod(&o)
	}
	return o
}

// scheduler создаёт и запускает работников.
func (e *env) scheduler(r Runner, mod func(*Options)) (*Scheduler, context.Context) {
	e.t.Helper()
	s, err := New(e.options(r, mod))
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	s.Start(ctx)
	return s, ctx
}

// tick делает один тик и ждёт, пока очередь опустеет.
func (e *env) tick(s *Scheduler, ctx context.Context) int {
	e.t.Helper()
	n := s.Tick(ctx)
	waitIdle(e.t, s)
	return n
}

func waitIdle(t *testing.T, s *Scheduler) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !s.Idle() {
		if time.Now().After(deadline) {
			t.Fatal("очередь автоопроса не опустела за 10 с")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// call — одно обращение планировщика к опросу.
type call struct {
	at   time.Time
	id   string
	kind domain.PollKind
}

// stubRunner — опрос без SSH: итог задаёт outcome, результат пишется в настоящую базу тем же путём, что у remote
// (RecordPoll, SaveStatus), так что расписание, паузы и переходы проверяются на настоящих запросах.
type stubRunner struct {
	e *env
	// outcome — код причины неудачи опроса (пусто — удался).
	outcome func(id string, kind domain.PollKind) string
	// block — не nil: опрос ждёт закрытия канала или отмены ctx.
	block chan struct{}
	// deaf — опрос не слушает ctx (зависший работник).
	deaf bool

	mu          sync.Mutex
	calls       []call
	bulk        map[domain.PollKind]bool
	inflight    int
	maxInflight int
}

func newStub(e *env) *stubRunner {
	return &stubRunner{e: e, outcome: func(string, domain.PollKind) string { return "" }, bulk: map[domain.PollKind]bool{}}
}

func (r *stubRunner) setBulk(kind domain.PollKind, on bool) {
	r.mu.Lock()
	r.bulk[kind] = on
	r.mu.Unlock()
}

func (r *stubRunner) BulkRunning(kind domain.PollKind) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bulk[kind]
}

func (r *stubRunner) AutoPoll(ctx context.Context, id string, kind domain.PollKind) (remote.AutoResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, call{at: r.e.clock.Now(), id: id, kind: kind})
	r.inflight++
	r.maxInflight = max(r.maxInflight, r.inflight)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inflight--
		r.mu.Unlock()
	}()

	if r.block != nil {
		if r.deaf {
			<-r.block
		} else {
			select {
			case <-r.block:
			case <-ctx.Done():
				return remote.AutoResult{Status: remote.AutoCanceled}, nil
			}
		}
	}
	m, err := r.e.st.GetMachine(ctx, id)
	if err != nil {
		return remote.AutoResult{}, err
	}
	if m.PollPausedReason != nil {
		return remote.AutoResult{Status: remote.AutoSkippedPaused}, nil
	}
	code := r.outcome(id, kind)
	now := r.e.clock.Now()
	if _, err := r.e.st.RecordPoll(ctx, id, kind, now, code); err != nil {
		return remote.AutoResult{}, err
	}
	if kind == domain.PollStatus {
		st := domain.MachineStatus{MachineID: id, CollectedAt: now, Online: code == "", ErrorCode: code}
		if err := r.e.st.SaveStatus(ctx, st); err != nil {
			return remote.AutoResult{}, err
		}
	}
	return remote.AutoResult{Status: remote.AutoDone, Code: code}, nil
}

// snapshot — копия журнала обращений.
func (r *stubRunner) snapshot() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]call(nil), r.calls...)
}

// count — сколько обращений было по машине и виду (пустой id или вид — любые).
func (r *stubRunner) count(id string, kind domain.PollKind) int {
	n := 0
	for _, c := range r.snapshot() {
		if (id == "" || c.id == id) && (kind == "" || c.kind == kind) {
			n++
		}
	}
	return n
}

// times — моменты обращений по машине и виду.
func (r *stubRunner) times(id string, kind domain.PollKind) []time.Duration {
	var out []time.Duration
	for _, c := range r.snapshot() {
		if c.id == id && c.kind == kind {
			out = append(out, c.at.Sub(t0))
		}
	}
	return out
}

// auditFilterFor — записи аудита по одной машине.
func auditFilterFor(id string) store.AuditFilter { return store.AuditFilter{MachineID: id, Limit: 200} }

// tempDir — каталог теста; на Windows файл базы может освобождаться с задержкой, поэтому удаление повторяется
// (t.TempDir на этом ломает тест ложной ошибкой очистки).
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "poller-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 40; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}
