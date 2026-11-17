package routerpoll

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/store"
)

var t0 = time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)

// clock — подменяемые часы.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// call — один вызов опроса.
type call struct {
	id        string
	checkOnly bool
	profiles  domain.PollProfiles
	decision  routers.PollDecision
}

// fakeRouters — подмена routers.Service: результат берётся из сценария, решение планировщика и запись итога — как у настоящего.
type fakeRouters struct {
	st    *store.Store
	clk   *clock
	mu    sync.Mutex
	plan  map[string]func() (domain.RouterCheckOutcome, error)
	calls []call
}

func (f *fakeRouters) Poll(ctx context.Context, _ routers.Who, id string, req routers.PollRequest) (routers.PollOutcome, error) {
	f.mu.Lock()
	step := f.plan[id]
	f.mu.Unlock()
	o := domain.RouterCheckOutcome{OK: true, Authenticated: true, Identity: "router-example", ROSVersion: "7.14"}
	if step != nil {
		var err error
		if o, err = step(); err != nil {
			return routers.PollOutcome{}, err
		}
	}
	d := req.Decide(o)
	f.mu.Lock()
	f.calls = append(f.calls, call{id: id, checkOnly: req.CheckOnly, profiles: req.Profiles, decision: d})
	f.mu.Unlock()
	now := f.clk.Now()
	rec := domain.AuditRecord{Actor: "system", Caller: "pc-admin", RequestID: "req-example", Result: domain.ResultOK}
	if req.CheckOnly {
		poll := domain.PollSave{NextDue: d.NextDue, Failures: d.Failures, SuppressUnreachable: d.SuppressUnreachable}
		r, err := f.st.SaveRouterPollCheck(ctx, id, o, poll, now, rec)
		if err != nil {
			return routers.PollOutcome{}, err
		}
		return routers.PollOutcome{Router: r, Outcome: o}, nil
	}
	save := domain.RouterCollectSave{Outcome: o, Run: domain.CollectRun{Result: domain.CollectOK, StartedAt: now, FinishedAt: now},
		Poll: &domain.PollSave{Profiles: req.Profiles, NextDue: d.NextDue, Failures: d.Failures, SuppressUnreachable: d.SuppressUnreachable}}
	if !o.OK {
		save.Run = domain.CollectRun{Result: domain.CollectFailed, ErrorCode: o.ErrorCode, StartedAt: now, FinishedAt: now}
	} else {
		save.Snapshot = &domain.RouterSnapshot{}
		if req.Profiles.Sections {
			save.Sections = []domain.RouterSectionSave{{Section: domain.SectionServices, OK: true, Data: domain.SectionData(`{"services":[]}`)}}
		}
		if req.Profiles.Config {
			save.Poll.Config = &domain.ConfigSave{Reason: domain.ConfigReasonScheduled, Content: "/ip address\nadd address=192.0.2.1/24",
				ROSVersion: "7.14", Keep: 10}
		}
	}
	if _, _, err := f.st.SaveRouterCollect(ctx, id, save, now, rec); err != nil {
		return routers.PollOutcome{}, err
	}
	return routers.PollOutcome{Outcome: o, Profiles: req.Profiles}, nil
}

func (f *fakeRouters) callsFor(id string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.id == id {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeRouters) total() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func fail(code string) func() (domain.RouterCheckOutcome, error) {
	return func() (domain.RouterCheckOutcome, error) { return domain.RouterCheckOutcome{ErrorCode: code}, nil }
}

func testConfig() config.RouterPoll {
	return config.RouterPoll{Enabled: true, Collect: true, Interval: 15 * time.Minute, SectionsInterval: 6 * time.Hour, ConfigInterval: 24 * time.Hour,
		MaxBackoff: 2 * time.Hour, Concurrency: 2, Tick: time.Second, BreakerWindow: 10 * time.Minute, BreakerThreshold: 3,
		NetworkMinSample: 3, ClientKeep: 72 * time.Hour, GoneAfter: 2 * time.Hour, AlertUnreachableAfter: 30 * time.Minute,
		EventsRetention: 90 * 24 * time.Hour, ExportMaxRows: 1000}
}

type fixture struct {
	t   *testing.T
	st  *store.Store
	clk *clock
	rt  *fakeRouters
	sch *Scheduler
	cfg config.RouterPoll
}

func newFixture(t *testing.T, n int, mut func(*config.RouterPoll)) *fixture {
	t.Helper()
	box, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{now: t0}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "pc-admin.db"), clk.Now, store.WithSecretBox(box))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := testConfig()
	if mut != nil {
		mut(&cfg)
	}
	st.SetMonitorConfig(store.MonitorConfig{GoneAfter: cfg.GoneAfter, ClientKeep: cfg.ClientKeep, UnreachableAfter: cfg.AlertUnreachableAfter})
	ids := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("r%d", i)
		ids = append(ids, id)
		r := domain.Router{ID: id, Name: "Объект example " + id, Host: fmt.Sprintf("203.0.113.%d", i), Port: 22, Username: "admin-example", CreatedAt: t0, UpdatedAt: t0}
		rec := domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example", Action: domain.ActionRouterCreate, Result: domain.ResultOK}
		if err := st.CreateRouter(context.Background(), r, domain.Secret("pw-example"), rec); err != nil {
			t.Fatal(err)
		}
	}
	rt := &fakeRouters{st: st, clk: clk, plan: map[string]func() (domain.RouterCheckOutcome, error){}}
	sch, err := New(Options{Store: st, Routers: rt, Config: cfg, Metrics: metrics.New(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, clk: clk, rt: rt, sch: sch, cfg: cfg}
	if n > 0 {
		if _, err := st.SetRoutersPoll(context.Background(), ids, true, t0, domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example",
			Action: domain.ActionRouterPollEnable, Result: domain.ResultOK}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// tick выполняет проход и дожидается начатых опросов.
func (f *fixture) tick() int {
	f.t.Helper()
	n := f.sch.Tick(context.Background())
	f.sch.Wait()
	return n
}

func (f *fixture) target(id string) store.PollTarget {
	f.t.Helper()
	ts, err := f.st.ListPollTargets(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, x := range ts {
		if x.RouterID == id {
			return x
		}
	}
	f.t.Fatalf("роутер %s не в опросе", id)
	return store.PollTarget{}
}

func (f *fixture) events(kind string) []domain.RouterEvent {
	f.t.Helper()
	evs, err := f.st.ListEvents(context.Background(), store.EventFilter{Kind: kind, Limit: 100})
	if err != nil {
		f.t.Fatal(err)
	}
	return evs
}

func TestNewRequiresDependencies(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("без зависимостей планировщик не создаётся")
	}
	f := newFixture(t, 0, nil)
	cfg := f.cfg
	cfg.Concurrency = 0
	if _, err := New(Options{Store: f.st, Routers: f.rt, Config: cfg, Metrics: metrics.New(), Logger: slog.Default()}); err == nil {
		t.Fatal("параллельность меньше 1 недопустима")
	}
}

func TestDisabledSchedulerDoesNothing(t *testing.T) {
	f := newFixture(t, 2, func(c *config.RouterPoll) { c.Enabled = false })
	for i := 0; i < 3; i++ {
		f.clk.Add(time.Hour)
		if n := f.tick(); n != 0 {
			t.Fatalf("выключенный планировщик запустил опросов: %d", n)
		}
	}
	if f.rt.total() != 0 {
		t.Fatal("к роутерам никто не подключался")
	}
	st, err := f.sch.Status(context.Background())
	if err != nil || st.State != domain.PollerOff || st.EnvEnabled || st.PollingRouters != 2 {
		t.Fatalf("состояние: %+v %v", st, err)
	}
	// Рантайм-включение работает без перезапуска.
	if !f.sch.Enable() || f.sch.Enable() {
		t.Fatal("Enable: первый вызов меняет состояние, второй — нет")
	}
	f.tick() // назначает сроки
	f.clk.Add(time.Hour)
	if n := f.tick(); n != 2 {
		t.Fatalf("после включения опрошено: %d", n)
	}
	if !f.sch.Disable() {
		t.Fatal("Disable должен менять состояние")
	}
	f.clk.Add(time.Hour)
	before := f.rt.total()
	if f.tick() != 0 || f.rt.total() != before {
		t.Fatal("выключенный планировщик не опрашивает")
	}
}

func TestFirstTickSchedulesWithJitterThenPollsAllProfiles(t *testing.T) {
	f := newFixture(t, 2, nil)
	if n := f.tick(); n != 0 || f.rt.total() != 0 {
		t.Fatalf("первый проход только назначает сроки: опрошено %d", n)
	}
	for _, id := range []string{"r1", "r2"} {
		x := f.target(id)
		if x.NextDueAt == nil {
			t.Fatalf("%s: срок не назначен", id)
		}
		want := t0.Add(domain.Jitter(id, f.cfg.Interval))
		if !x.NextDueAt.Equal(want) {
			t.Fatalf("%s: срок %s, ожидался %s (детерминированный джиттер)", id, x.NextDueAt, want)
		}
	}
	// Пока срок не наступил — ничего.
	if n := f.tick(); n != 0 {
		t.Fatalf("рано: %d", n)
	}
	f.clk.Add(f.cfg.Interval + time.Second)
	if n := f.tick(); n != 2 {
		t.Fatalf("пора: %d", n)
	}
	for _, id := range []string{"r1", "r2"} {
		cs := f.rt.callsFor(id)
		if len(cs) != 1 || !cs[0].profiles.Sections || !cs[0].profiles.Config {
			t.Fatalf("%s: первый опрос выполняет все профили в одном сеансе: %+v", id, cs)
		}
		x := f.target(id)
		if x.NextDueAt == nil || !x.NextDueAt.Equal(f.clk.Now().Add(f.cfg.Interval)) || x.ConsecutiveFailures != 0 || !x.Armed {
			t.Fatalf("%s: после удачи: %+v", id, x)
		}
	}
	// Следующий опрос — только лёгкий профиль.
	f.clk.Add(f.cfg.Interval + time.Second)
	f.tick()
	for _, id := range []string{"r1", "r2"} {
		cs := f.rt.callsFor(id)
		if len(cs) != 2 || cs[1].profiles.Sections || cs[1].profiles.Config {
			t.Fatalf("%s: второй опрос — лёгкий профиль: %+v", id, cs)
		}
	}
	// Через интервал тяжёлого профиля добавляются разделы, а через интервал конфигурации — и она.
	f.clk.Add(f.cfg.SectionsInterval)
	f.tick()
	if cs := f.rt.callsFor("r1"); !cs[len(cs)-1].profiles.Sections || cs[len(cs)-1].profiles.Config {
		t.Fatalf("тяжёлый профиль: %+v", cs[len(cs)-1])
	}
}

func TestConcurrencyLimitAndOrder(t *testing.T) {
	f := newFixture(t, 5, nil)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	if n := f.tick(); n != 2 {
		t.Fatalf("не больше Concurrency=2 за проход: %d", n)
	}
	// Остальные подхватываются следующими проходами (после завершения первых опросов места свободны).
	if n := f.tick(); n != 2 {
		t.Fatalf("следующий проход: %d", n)
	}
	if n := f.tick(); n != 1 {
		t.Fatalf("последний: %d", n)
	}
	if f.rt.total() != 5 {
		t.Fatalf("всего опросов: %d", f.rt.total())
	}
}

func TestRestartSpreadsOverdueRouters(t *testing.T) {
	f := newFixture(t, 3, nil)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.tick()
	base := f.rt.total()
	// «Перезапуск»: новый планировщик над той же базой; сроки давно прошли.
	f.clk.Add(5 * time.Hour)
	sch, err := New(Options{Store: f.st, Routers: f.rt, Config: f.cfg, Metrics: metrics.New(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Now: f.clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if n := sch.Tick(context.Background()); n != 0 {
		t.Fatalf("после перезапуска просроченные раздвигаются, а не опрашиваются разом: %d", n)
	}
	sch.Wait()
	if f.rt.total() != base {
		t.Fatal("подключений быть не должно")
	}
	for _, id := range []string{"r1", "r2", "r3"} {
		x := f.target(id)
		if x.NextDueAt == nil || !x.NextDueAt.After(f.clk.Now()) {
			t.Fatalf("%s: срок должен быть в будущем: %v", id, x.NextDueAt)
		}
	}
}

// После неудачи следующая попытка — сразу через потолок (как на эталоне), без наращивания; первая же удача сбрасывает.
func TestBackoffIsFlatAndResetsOnSuccess(t *testing.T) {
	f := newFixture(t, 1, nil)
	f.rt.plan["r1"] = fail(domain.RouterErrTimeout)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	for i := 1; i <= 3; i++ {
		f.tick()
		x := f.target("r1")
		if x.ConsecutiveFailures != i || !x.NextDueAt.Equal(f.clk.Now().Add(f.cfg.MaxBackoff)) {
			t.Fatalf("неудача %d: failures=%d next=%s (ожидалось +%s)", i, x.ConsecutiveFailures, x.NextDueAt.Sub(f.clk.Now()), f.cfg.MaxBackoff)
		}
		f.clk.Add(f.cfg.MaxBackoff + time.Second)
	}
	f.rt.plan["r1"] = nil
	f.tick()
	x := f.target("r1")
	if x.ConsecutiveFailures != 0 || !x.NextDueAt.Equal(f.clk.Now().Add(f.cfg.Interval)) {
		t.Fatalf("после удачи: %+v", x)
	}
}

func TestBusyRouterIsRetriedLater(t *testing.T) {
	f := newFixture(t, 1, nil)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.rt.plan["r1"] = func() (domain.RouterCheckOutcome, error) {
		return domain.RouterCheckOutcome{}, routers.ErrCollectInProgress
	}
	f.tick()
	x := f.target("r1")
	if !x.NextDueAt.Equal(f.clk.Now().Add(busyRetry)) || x.ConsecutiveFailures != 0 {
		t.Fatalf("занятый роутер откладывается на минуту: %+v", x)
	}
	f.rt.plan["r1"] = func() (domain.RouterCheckOutcome, error) {
		return domain.RouterCheckOutcome{}, &routers.TooSoonError{RetryAfter: 90 * time.Second}
	}
	f.clk.Add(busyRetry + time.Second)
	f.tick()
	if x = f.target("r1"); !x.NextDueAt.Equal(f.clk.Now().Add(91 * time.Second)) {
		t.Fatalf("слишком рано: срок после RetryAfter: %s", x.NextDueAt.Sub(f.clk.Now()))
	}
	f.rt.plan["r1"] = func() (domain.RouterCheckOutcome, error) { return domain.RouterCheckOutcome{}, routers.ErrPaused }
	f.clk.Add(2 * time.Minute)
	f.tick()
	x = f.target("r1")
	if x.LastErrorCode != "paused" || x.ConsecutiveFailures != 0 {
		t.Fatalf("отказ защиты: %+v", x)
	}
}

func TestAuthBreakerHaltsAndResumeIsHuman(t *testing.T) {
	f := newFixture(t, 4, nil)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	for _, id := range []string{"r1", "r2", "r3"} {
		f.rt.plan[id] = fail(domain.RouterErrAuthFailed)
	}
	// Concurrency=2: за проход опрашиваются два роутера, третий — следующим; предохранитель срабатывает на третьем отказе входа.
	f.tick()
	if st, _ := f.sch.Status(context.Background()); st.State == domain.PollerHalted {
		t.Fatal("после двух отказов входа предохранитель ещё не должен сработать")
	}
	f.tick()
	st, err := f.sch.Status(context.Background())
	if err != nil || st.State != domain.PollerHalted || st.HaltedReason != domain.HaltAuthBreaker || st.HaltedAt == nil {
		t.Fatalf("остановка: %+v %v", st, err)
	}
	if evs := f.events(domain.EventSchedulerHalted); len(evs) != 1 || !evs[0].Open {
		t.Fatalf("scheduler_halted: %+v", evs)
	}
	// Остановлен: ничего не запускается, даже когда срок наступил.
	before := f.rt.total()
	f.clk.Add(10 * time.Hour)
	if f.tick() != 0 || f.rt.total() != before {
		t.Fatal("остановленный планировщик не опрашивает")
	}
	// Остановка переживает перезапуск (состояние в базе).
	sch2, _ := New(Options{Store: f.st, Routers: f.rt, Config: f.cfg, Metrics: metrics.New(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Now: f.clk.Now})
	if sch2.Tick(context.Background()) != 0 {
		t.Fatal("после перезапуска остановка сохраняется")
	}
	if s2, _ := sch2.Status(context.Background()); s2.State != domain.PollerHalted {
		t.Fatalf("после перезапуска: %+v", s2)
	}
	// Enable остановку не снимает; снимает только Resume.
	f.sch.Enable()
	if f.tick() != 0 {
		t.Fatal("Enable не снимает остановку")
	}
	rec := domain.AuditRecord{Actor: "admin-example", Caller: "panel", RequestID: "req-example", Action: domain.ActionRouterPollerResume, Result: domain.ResultOK}
	changed, err := f.sch.Resume(context.Background(), rec)
	if err != nil || !changed {
		t.Fatalf("Resume: %v %v", changed, err)
	}
	if changed, _ = f.sch.Resume(context.Background(), rec); changed {
		t.Fatal("повторный Resume ничего не меняет")
	}
	// r4 исправен и снова опрашивается; r1–r3 на паузе (отказ входа) и не опрашиваются.
	f.rt.plan["r4"] = nil
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	if n := f.tick(); n != 1 {
		t.Fatalf("после Resume опрашивается только непаузный роутер: %d", n)
	}
	for _, id := range []string{"r1", "r2", "r3"} {
		if r, _ := f.st.GetRouter(context.Background(), id); r.State != domain.RouterPaused {
			t.Fatalf("%s: после отказа входа роутер на паузе: %s", id, r.State)
		}
	}
}

func TestTwoAuthFailuresDoNotHalt(t *testing.T) {
	f := newFixture(t, 3, nil)
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.rt.plan["r1"] = fail(domain.RouterErrAuthFailed)
	f.rt.plan["r2"] = fail(domain.RouterErrAuthFailed)
	f.tick()
	f.tick()
	if st, _ := f.sch.Status(context.Background()); st.State == domain.PollerHalted {
		t.Fatal("два роутера с отказом входа — это не авария планировщика")
	}
	// Отказ входа не растит счётчик неудач (роутер встаёт на паузу, повторов нет).
	if x := f.target("r1"); x.ConsecutiveFailures != 0 {
		t.Fatalf("счётчик: %d", x.ConsecutiveFailures)
	}
}

func TestNetworkIssueSuppressesBackoffAndUnreachable(t *testing.T) {
	f := newFixture(t, 4, func(c *config.RouterPoll) { c.Concurrency = 4 })
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		f.rt.plan[id] = fail(domain.RouterErrTimeout)
	}
	f.tick()
	f.clk.Add(time.Second)
	f.tick() // следующий проход оценивает итоги и записывает признак сетевой проблемы
	// Не ответили все: это сеть на нашей стороне. Первые решения принимались при выборке < 3, поэтому часть счётчиков
	// могла вырасти; главное — после порога событий недоступности нет, а одно network_issue есть.
	if evs := f.events(domain.EventNetworkIssue); len(evs) != 1 || !evs[0].Open {
		t.Fatalf("network_issue: %+v", evs)
	}
	if evs := f.events(domain.EventRouterUnreachable); len(evs) != 0 {
		t.Fatalf("router_unreachable при сетевой проблеме не создаётся: %+v", evs)
	}
	st, _ := f.sch.Status(context.Background())
	if !st.NetworkIssue {
		t.Fatalf("состояние: %+v", st)
	}
	// Больше половины роутеров вернулись — проблема снята, событие закрыто.
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		f.rt.plan[id] = nil
	}
	f.clk.Add(3 * time.Hour)
	f.tick()
	f.clk.Add(f.cfg.BreakerWindow + time.Minute)
	f.tick()
	if st, _ = f.sch.Status(context.Background()); st.NetworkIssue {
		t.Fatalf("сетевая проблема снята: %+v", st)
	}
	if evs := f.events(domain.EventNetworkIssue); len(evs) != 1 || evs[0].Open {
		t.Fatalf("network_issue закрыто: %+v", evs)
	}
}

func TestSingleRouterTimeoutIsNotNetworkIssue(t *testing.T) {
	f := newFixture(t, 3, func(c *config.RouterPoll) { c.Concurrency = 3 })
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.rt.plan["r1"] = fail(domain.RouterErrTimeout)
	f.tick()
	if evs := f.events(domain.EventNetworkIssue); len(evs) != 0 {
		t.Fatalf("один роутер из трёх — не сеть: %+v", evs)
	}
	if x := f.target("r1"); x.ConsecutiveFailures != 1 {
		t.Fatalf("неудача считается: %+v", x)
	}
}

func TestUnreachableEventAfterThreshold(t *testing.T) {
	f := newFixture(t, 3, func(c *config.RouterPoll) { c.Concurrency = 3 })
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.tick() // удачный опрос: исходное состояние запомнено
	f.rt.plan["r1"] = fail(domain.RouterErrTimeout)
	for i := 0; i < 4; i++ {
		f.clk.Add(f.cfg.MaxBackoff + time.Minute)
		f.tick()
	}
	evs := f.events(domain.EventRouterUnreachable)
	if len(evs) != 1 || evs[0].RouterID != "r1" || !evs[0].Open {
		t.Fatalf("router_unreachable: %+v", evs)
	}
	f.rt.plan["r1"] = nil
	f.clk.Add(f.cfg.MaxBackoff + time.Minute)
	f.tick()
	if len(f.events(domain.EventRouterRecovered)) != 1 {
		t.Fatal("возвращение роутера записывается один раз")
	}
}

func TestRunStopsOnCancelAndWaits(t *testing.T) {
	f := newFixture(t, 1, func(c *config.RouterPoll) { c.Tick = 100 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.sch.Run(ctx) }()
	time.Sleep(250 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run не завершился после отмены")
	}
}

// Режим по умолчанию (Collect=false): сеанс — только проверка связи, как у опроса шага 10.18c; ни устройств, ни разделов,
// ни конфигурации; события роутера (перезагрузка, версия) всё равно создаются со второго успешного сеанса.
func TestCheckOnlyModeDoesNotCollect(t *testing.T) {
	f := newFixture(t, 1, func(c *config.RouterPoll) { c.Collect = false })
	f.tick() // назначение срока
	f.clk.Add(f.cfg.Interval + time.Second)
	up := int64(5000)
	f.rt.plan["r1"] = func() (domain.RouterCheckOutcome, error) {
		return domain.RouterCheckOutcome{OK: true, Authenticated: true, Identity: "router-example", ROSVersion: "7.14", UptimeSeconds: &up}, nil
	}
	f.tick()
	cs := f.rt.callsFor("r1")
	if len(cs) != 1 || !cs[0].checkOnly || cs[0].profiles.Sections || cs[0].profiles.Config {
		t.Fatalf("сеанс: %+v", cs)
	}
	if n, _ := f.st.CountRouterClients(context.Background(), store.ClientFilter{Present: store.PresentAny}); n != 0 {
		t.Fatalf("устройства без Collect не собираются: %d", n)
	}
	if got := f.events(domain.EventRouterRebooted); len(got) != 0 {
		t.Fatalf("первый сеанс запоминает исходное состояние: %+v", got)
	}
	f.clk.Add(f.cfg.Interval + time.Second)
	down := int64(60)
	f.rt.plan["r1"] = func() (domain.RouterCheckOutcome, error) {
		return domain.RouterCheckOutcome{OK: true, Authenticated: true, Identity: "router-example", ROSVersion: "7.15", UptimeSeconds: &down}, nil
	}
	f.tick()
	if got := f.events(domain.EventRouterRebooted); len(got) != 1 {
		t.Fatalf("перезагрузка: %+v", got)
	}
	if got := f.events(domain.EventRouterVersion); len(got) != 1 {
		t.Fatalf("смена версии: %+v", got)
	}
}

// Защиты опроса шага 10.18c: роутеры на паузе, без пароля и с выключенным опросом планировщик не берёт; успех
// возвращает интервал, неудача — потолок.
func TestSkipsPausedNoPasswordAndDisabled(t *testing.T) {
	f := newFixture(t, 4, nil)
	ctx := context.Background()
	if _, err := f.st.SaveRouterCheck(ctx, "r1", domain.RouterCheckOutcome{ErrorCode: domain.RouterErrAuthFailed}, t0,
		domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example", Action: domain.ActionRouterCheck, Result: domain.ResultError}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.SetRoutersPoll(ctx, []string{"r2"}, false, t0, domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example",
		Action: domain.ActionRouterPollDisable, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	r := domain.Router{ID: "nopass", Name: "Объект example 5", Host: "203.0.113.50", Port: 22, Username: "admin-example", CreatedAt: t0, UpdatedAt: t0}
	if err := f.st.CreateRouter(ctx, r, "", domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example",
		Action: domain.ActionRouterCreate, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	f.clk.Add(f.cfg.Interval + time.Second)
	f.tick()
	if got := len(f.rt.callsFor("r1")) + len(f.rt.callsFor("r2")) + len(f.rt.callsFor("nopass")); got != 0 {
		t.Fatalf("пауза, выключенный опрос и «нет пароля» не опрашиваются: %d подключений", got)
	}
	if len(f.rt.callsFor("r3")) == 0 || len(f.rt.callsFor("r4")) == 0 {
		t.Fatal("обычные роутеры опрашиваются")
	}
}
