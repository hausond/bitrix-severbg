package poller

import (
	"context"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const (
	minute = time.Minute
	hour   = time.Hour
)

func TestTick_IntervalsAndHeavyKindsAfterStatus(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, ctx := e.scheduler(r, nil)

	// Первый тик: состояние никогда не опрашивалось — только оно; тяжёлые виды ждут снимка «онлайн».
	if n := e.tick(s, ctx); n != 1 {
		t.Fatalf("первый тик поставил %d опросов, ожидался 1 (состояние)", n)
	}
	if got := r.count(id, domain.PollStatus); got != 1 || r.count("", "") != 1 {
		t.Fatalf("после первого тика: %v", r.snapshot())
	}
	// Машина ответила: порты и ПО «созрели» (ни разу не опрашивались), брандмауэр выключен интервалом 0. Одна машина —
	// один опрос за тик: сначала порты, на следующем тике — ПО.
	if n := e.tick(s, ctx); n != 1 || r.count(id, domain.PollPorts) != 1 {
		t.Fatalf("второй тик: поставлено %d, %v", n, r.snapshot())
	}
	if n := e.tick(s, ctx); n != 1 || r.count(id, domain.PollSoftware) != 1 || r.count(id, domain.PollFirewall) != 0 {
		t.Fatalf("третий тик: поставлено %d, %v", n, r.snapshot())
	}
	if n := e.tick(s, ctx); n != 0 {
		t.Fatalf("четвёртый тик без перемены времени поставил %d опросов", n)
	}

	// Состояние — через 10 минут от последней ПОПЫТКИ, порты — через 30, ПО — через 2 часа.
	e.clock.Advance(10*minute - time.Second)
	if n := e.tick(s, ctx); n != 0 {
		t.Fatalf("за секунду до интервала поставлено %d опросов", n)
	}
	e.clock.Advance(time.Second)
	if n := e.tick(s, ctx); n != 1 || r.count(id, domain.PollStatus) != 2 {
		t.Fatalf("через 10 минут ожидалось состояние: n=%d %v", n, r.snapshot())
	}
	advance(e, s, ctx, 20*minute) // 30 минут от начала
	if r.count(id, domain.PollPorts) != 2 || r.count(id, domain.PollSoftware) != 1 {
		t.Fatalf("через 30 минут порты должны повториться, ПО — нет: %v", r.snapshot())
	}
	advance(e, s, ctx, 90*minute) // 2 часа от начала
	if r.count(id, domain.PollSoftware) != 2 {
		t.Fatalf("через 2 часа ПО должно повториться: %v", r.snapshot())
	}
}

// advance двигает время шагами по 10 минут с тиком на каждом шаге (как идут часы настоящего сервиса: тяжёлые виды
// опрашиваются только у машин со свежим состоянием, поэтому один большой скачок времени ничего не покажет).
func advance(e *env, s *Scheduler, ctx context.Context, d time.Duration) {
	e.t.Helper()
	for done := time.Duration(0); done < d; done += 10 * minute {
		e.clock.Advance(10 * minute)
		e.tick(s, ctx)
	}
}

func TestTick_FirewallOnlyWhenIntervalSet(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, ctx := e.scheduler(r, func(o *Options) { o.Intervals[domain.PollFirewall] = 4 * hour })
	for i := 0; i < 4; i++ { // состояние, затем по одному виду за тик
		e.tick(s, ctx)
	}
	if r.count(id, domain.PollFirewall) != 1 {
		t.Fatalf("брандмауэр с заданным интервалом не опрошен: %v", r.snapshot())
	}
	advance(e, s, ctx, 3*hour)
	if r.count(id, domain.PollFirewall) != 1 {
		t.Fatalf("брандмауэр опрошен раньше интервала: %v", r.snapshot())
	}
	advance(e, s, ctx, hour)
	if r.count(id, domain.PollFirewall) != 2 {
		t.Fatalf("брандмауэр не опрошен по интервалу: %v", r.snapshot())
	}
}

func TestTick_OneJobPerMachinePerTick(t *testing.T) {
	e := newEnv(t)
	a, b := e.addMachine("192.0.2.1"), e.addMachine("192.0.2.2")
	r := newStub(e)
	s, ctx := e.scheduler(r, nil)
	e.tick(s, ctx) // состояние обеих машин
	// У каждой машины «созрели» порты и ПО: за тик — по одному опросу на машину, не два на один SSH-сеанс.
	if n := e.tick(s, ctx); n != 2 || r.count(a, domain.PollPorts) != 1 || r.count(b, domain.PollPorts) != 1 ||
		r.count("", domain.PollSoftware) != 0 {
		t.Fatalf("за тик ожидалось по одному опросу на машину: n=%d %v", n, r.snapshot())
	}
	if n := e.tick(s, ctx); n != 2 || r.count("", domain.PollSoftware) != 2 {
		t.Fatalf("на следующем тике — остальные виды: n=%d %v", n, r.snapshot())
	}
}

func TestTick_NoSecondJobWhileMachineBusy(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, ctx := e.scheduler(r, nil)
	e.tick(s, ctx) // состояние
	r.block = make(chan struct{})
	s.Tick(ctx) // порты занимают машину и стоят на ней
	waitFor(t, "порты идут", func() bool { return r.count(id, domain.PollPorts) == 1 })
	if n := s.Tick(ctx); n != 0 {
		t.Fatalf("пока на машине идёт опрос, второй не ставится: %d", n)
	}
	close(r.block)
	waitIdle(t, s)
}

func TestTick_OfflineMachineSkipsHeavyKindsThenCatchesUp(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	down := true
	r.outcome = func(_ string, kind domain.PollKind) string {
		if down && kind == domain.PollStatus {
			return "ssh_unreachable"
		}
		return ""
	}
	s, ctx := e.scheduler(r, nil)
	for i := 0; i < 5; i++ {
		e.tick(s, ctx)
		e.clock.Advance(10 * minute)
	}
	if r.count(id, domain.PollPorts)+r.count(id, domain.PollSoftware) != 0 {
		t.Fatalf("офлайн-машину опрашивали тяжёлыми видами: %v", r.snapshot())
	}
	// Машина вернулась: как только ответила по состоянию, тяжёлые виды догоняются (на ближайших тиках).
	down = false
	e.clock.Advance(hour)
	for i := 0; i < 3; i++ {
		e.tick(s, ctx)
	}
	if r.count(id, domain.PollPorts) != 1 || r.count(id, domain.PollSoftware) != 1 {
		t.Fatalf("после возвращения тяжёлые виды не догнались: %v", r.snapshot())
	}
}

func TestTick_HeavyKindsNeedFreshOnlineStatus(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, ctx := e.scheduler(r, nil)
	e.tick(s, ctx) // состояние: онлайн
	// Ручной опрос всех машин занимает состояние: планировщик его пропускает, снимок стареет.
	r.setBulk(domain.PollStatus, true)
	e.clock.Advance(21 * minute) // старше двух интервалов состояния
	e.tick(s, ctx)
	if r.count(id, domain.PollPorts) != 0 || r.count(id, domain.PollSoftware) != 0 {
		t.Fatalf("тяжёлые виды у машины со снимком старше двух интервалов: %v", r.snapshot())
	}
	r.setBulk(domain.PollStatus, false)
	e.tick(s, ctx) // состояние обновилось
	e.tick(s, ctx) // тяжёлые виды догнались
	if r.count(id, domain.PollPorts) != 1 {
		t.Fatalf("после обновления состояния порты не опрошены: %v", r.snapshot())
	}
}

func TestTick_SkipsKindWhileManualBulkRuns(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, ctx := e.scheduler(r, nil)
	e.tick(s, ctx)
	r.setBulk(domain.PollPorts, true) // идёт ручной опрос портов всех машин
	e.tick(s, ctx)
	if r.count(id, domain.PollPorts) != 0 || r.count(id, domain.PollSoftware) != 1 {
		t.Fatalf("вид с идущим ручным опросом должен пропускаться, остальные — нет: %v", r.snapshot())
	}
	r.setBulk(domain.PollPorts, false)
	e.tick(s, ctx)
	if r.count(id, domain.PollPorts) != 1 {
		t.Fatalf("после окончания ручного опроса порты не опрошены: %v", r.snapshot())
	}
}

func TestBackoff_DoublesUpToCapAndResets(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	fail := true
	r.outcome = func(string, domain.PollKind) string {
		if fail {
			return "ssh_unreachable"
		}
		return ""
	}
	s, ctx := e.scheduler(r, nil)
	// Шаг в минуту, пока набегут шесть попыток; на шестой машина отвечает.
	for step := 0; step < 400 && r.count(id, domain.PollStatus) < 6; step++ {
		if r.count(id, domain.PollStatus) == 5 && e.clock.Now().Sub(t0) >= 190*minute {
			fail = false
		}
		e.tick(s, ctx)
		e.clock.Advance(minute)
	}
	got := r.times(id, domain.PollStatus)
	// 1× (10 мин), 2× (20), 4× (40), 8× = 80 → предел 60, дальше предел; на шестой попытке успех.
	want := []time.Duration{0, 10 * minute, 30 * minute, 70 * minute, 130 * minute, 190 * minute}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("моменты попыток: %v, ожидалось %v", got, want)
	}
	// После первого успеха пауза снова 1× интервала.
	for step := 0; step < 30 && r.count(id, domain.PollStatus) < 7; step++ {
		e.tick(s, ctx)
		e.clock.Advance(minute)
	}
	got = r.times(id, domain.PollStatus)
	if len(got) != 7 || got[6] != 200*minute {
		t.Fatalf("после успеха ожидалась пауза 10 минут: %v", got)
	}
}

func TestBackoff_CommandTimeoutCountsAsUnreachable(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	r.outcome = func(string, domain.PollKind) string { return "command_timeout" }
	s, ctx := e.scheduler(r, nil)
	for step := 0; step < 40 && r.count(id, domain.PollStatus) < 3; step++ {
		e.tick(s, ctx)
		e.clock.Advance(minute)
	}
	if got := r.times(id, domain.PollStatus); len(got) != 3 || got[2] != 30*minute {
		t.Fatalf("command_timeout должен растить паузу как недоступность: %v", got)
	}
}

func TestBackoff_OtherFailuresKeepNormalInterval(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	r.outcome = func(string, domain.PollKind) string { return "script_failed" }
	s, ctx := e.scheduler(r, nil)
	for step := 0; step < 40 && r.count(id, domain.PollStatus) < 3; step++ {
		e.tick(s, ctx)
		e.clock.Advance(minute)
	}
	if got := r.times(id, domain.PollStatus); len(got) != 3 || got[2] != 20*minute {
		t.Fatalf("сбой скрипта не должен растить паузу: %v", got)
	}
}

func TestBackoff_CapNotBelowInterval(t *testing.T) {
	e := newEnv(t)
	s, err := New(e.options(newStub(e), func(o *Options) { o.BackoffMax = minute }))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.wait(domain.PollStatus, 9); got != 10*minute {
		t.Fatalf("предел меньше интервала: пауза %v, ожидался интервал 10 минут", got)
	}
}

func TestPause_AuthFailureAndHostKeyMismatchGetExactlyOneAttempt(t *testing.T) {
	for _, code := range []string{"ssh_auth_failed", "host_key_mismatch"} {
		t.Run(code, func(t *testing.T) {
			e := newEnv(t)
			id := e.addMachine("192.0.2.1")
			r := newStub(e)
			r.outcome = func(string, domain.PollKind) string { return code }
			s, ctx := e.scheduler(r, nil)
			for i := 0; i < 20; i++ {
				e.tick(s, ctx)
				e.clock.Advance(30 * minute)
			}
			if n := r.count(id, ""); n != 1 {
				t.Fatalf("попыток после отказа во входе: %d, ожидалась ровно одна: %v", n, r.snapshot())
			}
			m, err := e.st.GetMachine(context.Background(), id)
			if err != nil || m.PollPausedReason == nil || *m.PollPausedReason != code {
				t.Fatalf("причина паузы: %v %v", m.PollPausedReason, err)
			}
			if n, _ := e.st.CountPausedMachines(context.Background()); n != 1 {
				t.Fatalf("машин в паузе: %d", n)
			}
		})
	}
}

func TestPause_ResumeByPasswordHostKeyKeyInstallOrManualRefresh(t *testing.T) {
	ctx := context.Background()
	type resume struct {
		name string
		do   func(e *env, id string)
	}
	audit := domain.AuditRecord{Actor: "admin", Caller: "panel", Result: domain.ResultOK, RequestID: "00000000-0000-7000-8000-000000000001"}
	for _, rs := range []resume{
		{"смена пароля", func(e *env, id string) {
			pw := domain.Secret("example-new-password")
			a := audit
			a.Action = domain.ActionMachineUpdate
			if _, err := e.st.UpdateMachine(ctx, id, domain.MachinePatch{Password: &pw}, e.clock.Now(), a); err != nil {
				e.t.Fatal(err)
			}
		}},
		{"сброс отпечатка хоста", func(e *env, id string) {
			a := audit
			a.Action = domain.ActionForgetHostKey
			if err := e.st.ClearHostKey(ctx, id, e.clock.Now(), a); err != nil {
				e.t.Fatal(err)
			}
		}},
		{"установка ключа", func(e *env, id string) {
			a := audit
			a.Action = domain.ActionInstallKey
			if err := e.st.MarkKeyInstalled(ctx, id, e.clock.Now(), a); err != nil {
				e.t.Fatal(err)
			}
		}},
		{"ручной опрос с успехом", func(e *env, id string) {
			if _, err := e.st.RecordPoll(ctx, id, domain.PollStatus, e.clock.Now(), ""); err != nil {
				e.t.Fatal(err)
			}
		}},
	} {
		t.Run(rs.name, func(t *testing.T) {
			e := newEnvKey(t) // пароль машины хранится только шифрованным
			id := e.addMachine("192.0.2.1")
			r := newStub(e)
			failing := true
			r.outcome = func(string, domain.PollKind) string {
				if failing {
					return "ssh_auth_failed"
				}
				return ""
			}
			s, sctx := e.scheduler(r, func(o *Options) { o.Store = e.st })
			e.tick(s, sctx)
			if m, _ := e.st.GetMachine(ctx, id); m.PollPausedReason == nil {
				t.Fatal("машина не ушла в паузу")
			}
			failing = false
			rs.do(e, id)
			m, _ := e.st.GetMachine(ctx, id)
			if m.PollPausedReason != nil {
				t.Fatalf("пауза не снята: %q", *m.PollPausedReason)
			}
			e.clock.Advance(10 * minute)
			e.tick(s, sctx)
			if r.count(id, domain.PollStatus) < 2 {
				t.Fatalf("после снятия паузы машину не опросили: %v", r.snapshot())
			}
			// Выход из паузы — ровно одна запись аудита от имени сервиса, с кодом прежней причины.
			var resumed int
			entries, err := e.st.ListAudit(ctx, auditFilterFor(id))
			if err != nil {
				t.Fatal(err)
			}
			for _, en := range entries {
				if en.Action == domain.ActionPollResume {
					resumed++
					if en.Actor != domain.ActorSystem || !strings.Contains(en.Detail, "ssh_auth_failed") {
						t.Errorf("запись о выходе из паузы: %+v", en)
					}
				}
			}
			if rs.name == "ручной опрос с успехом" {
				return // эту запись пишет remote (RecordPoll только ведёт состояние)
			}
			if resumed != 1 {
				t.Errorf("записей о выходе из паузы: %d, ожидалась одна", resumed)
			}
		})
	}
}

func TestOrder_OldestFirstAndNeverPolledBeforeAll(t *testing.T) {
	e := newEnv(t)
	x, y, z := e.addMachine("192.0.2.1"), e.addMachine("192.0.2.2"), e.addMachine("192.0.2.3")
	ctx := context.Background()
	e.clock.Advance(2 * hour)
	// x опрашивали 30 минут назад, y — 50 минут назад, z — никогда.
	for id, ago := range map[string]time.Duration{x: 30 * minute, y: 50 * minute} {
		if _, err := e.st.RecordPoll(ctx, id, domain.PollStatus, e.clock.Now().Add(-ago), ""); err != nil {
			t.Fatal(err)
		}
	}
	r := newStub(e)
	s, sctx := e.scheduler(r, func(o *Options) { o.Concurrency = 1 })
	e.tick(s, sctx)
	var order []string
	for _, c := range r.snapshot() {
		if c.kind == domain.PollStatus {
			order = append(order, c.id)
		}
	}
	if !reflect.DeepEqual(order, []string{z, y, x}) {
		t.Fatalf("порядок: %v, ожидался [никогда, давнее, недавнее] = %v", order, []string{z, y, x})
	}
}

func TestSpread_FirstPollsAreStaggered(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 40; i++ {
		e.addMachine("192.0.2." + itoa(i+1))
	}
	r := newStub(e)
	s, sctx := e.scheduler(r, func(o *Options) { o.Jitter = randomJitter(7) })
	// Сдвиг — не больше десятой доли интервала состояния (минута): за первую минуту опросятся все, но не в один тик.
	firstSeen := map[time.Duration]int{}
	seen := map[string]bool{}
	for step := 0; step < 7; step++ {
		e.tick(s, sctx)
		for _, c := range r.snapshot() {
			if c.kind == domain.PollStatus && !seen[c.id] {
				seen[c.id] = true
				firstSeen[c.at.Sub(t0)]++
			}
		}
		e.clock.Advance(10 * time.Second)
	}
	if len(seen) != 40 {
		t.Fatalf("за минуту опрошено %d из 40", len(seen))
	}
	if len(firstSeen) < 3 {
		t.Fatalf("первые опросы не разнесены по времени: %v", firstSeen)
	}
	if firstSeen[0] == 40 {
		t.Fatal("все машины опрошены в первый же тик")
	}
}

func TestJitter_StablePerMachineAndBounded(t *testing.T) {
	j := randomJitter(42)
	max := time.Minute
	seen := map[time.Duration]bool{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		d := j(id, domain.PollStatus, max)
		if d < 0 || d >= max {
			t.Fatalf("сдвиг %v вне [0, %v)", d, max)
		}
		if d != j(id, domain.PollStatus, max) {
			t.Fatal("сдвиг у машины должен быть постоянным")
		}
		seen[d] = true
	}
	if len(seen) < 3 {
		t.Fatalf("сдвиги почти одинаковые: %v", seen)
	}
	if j("a", domain.PollStatus, 0) != 0 {
		t.Fatal("нулевой предел — нулевой сдвиг")
	}
}

func TestRuntimeToggleAndMasterSwitch(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	s, sctx := e.scheduler(r, nil)

	a := domain.AuditRecord{Actor: "admin", Caller: "panel", Action: domain.ActionPollToggle, Result: domain.ResultOK, RequestID: "00000000-0000-7000-8000-000000000002"}
	if _, err := e.st.SetPollRuntime(ctx, false, e.clock.Now(), a); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(hour)
	if n := e.tick(s, sctx); n != 0 || r.count(id, "") != 0 {
		t.Fatalf("автоопрос на паузе, а опросов поставлено %d", n)
	}
	if _, err := e.st.SetPollRuntime(ctx, true, e.clock.Now(), a); err != nil {
		t.Fatal(err)
	}
	if n := e.tick(s, sctx); n == 0 {
		t.Fatal("после возобновления опросы не поставлены")
	}

	// Мастер-флаг выключен: ничего не опрашивается, но машины в паузе считаются.
	e2 := newEnv(t)
	e2.addMachine("192.0.2.1")
	r2 := newStub(e2)
	s2, sctx2 := e2.scheduler(r2, func(o *Options) { o.Enabled = false })
	if n := e2.tick(s2, sctx2); n != 0 || r2.count("", "") != 0 {
		t.Fatalf("автоопрос выключен настройкой, а опросов %d", r2.count("", ""))
	}
}

func TestQueuedJobsSkippedWhenToggledOff(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	for i := 0; i < 4; i++ {
		e.addMachine("192.0.2." + itoa(i+1))
	}
	r := newStub(e)
	r.block = make(chan struct{})
	s, sctx := e.scheduler(r, func(o *Options) { o.Concurrency = 1 })
	if n := s.Tick(sctx); n != 4 {
		t.Fatalf("поставлено %d", n)
	}
	// Работник занял первую машину, остальные ждут в очереди; выключатель срабатывает сразу, без ожидания тика.
	waitFor(t, "работник занял первую машину", func() bool { return r.count("", "") == 1 })
	a := domain.AuditRecord{Actor: "admin", Caller: "panel", Action: domain.ActionPollToggle, Result: domain.ResultOK, RequestID: "00000000-0000-7000-8000-000000000003"}
	if _, err := e.st.SetPollRuntime(ctx, false, e.clock.Now(), a); err != nil {
		t.Fatal(err)
	}
	close(r.block)
	waitIdle(t, s)
	if n := r.count("", ""); n != 1 {
		t.Fatalf("после паузы работник взял из очереди ещё %d опросов", n-1)
	}
}

func TestPending_NoDuplicatesWhileJobRunsOrQueued(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	r := newStub(e)
	r.block = make(chan struct{})
	s, sctx := e.scheduler(r, nil)
	for i := 0; i < 5; i++ {
		s.Tick(sctx)
	}
	close(r.block)
	waitIdle(t, s)
	if n := r.count(id, domain.PollStatus); n != 1 {
		t.Fatalf("один вид одной машины поставлен %d раз", n)
	}
}

func TestConcurrency_NoMoreWorkersThanConfigured(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 8; i++ {
		e.addMachine("192.0.2." + itoa(i+1))
	}
	r := newStub(e)
	r.block = make(chan struct{})
	s, sctx := e.scheduler(r, func(o *Options) { o.Concurrency = 3 })
	s.Tick(sctx)
	deadline := time.Now().Add(5 * time.Second)
	for r.count("", "") < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // лишние работники, если бы они были, успели бы взять работу
	close(r.block)
	waitIdle(t, s)
	if r.maxInflight != 3 {
		t.Fatalf("одновременно опрашивалось до %d машин, ожидалось ровно 3", r.maxInflight)
	}
	if r.count("", "") != 8 {
		t.Fatalf("опрошено %d из 8", r.count("", ""))
	}
}

func TestRun_TicksOnClockAndStopsWithoutLeaks(t *testing.T) {
	e := newEnv(t)
	e.addMachine("192.0.2.1")
	r := newStub(e)
	before := runtime.NumGoroutine()

	s, err := New(e.options(r, nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()

	waitFor(t, "первый тик", func() bool { _, ok := s.LastTick(); return ok })
	waitFor(t, "ожидание следующего тика", func() bool { return e.clock.waiting() == 1 })
	first, _ := s.LastTick()
	e.clock.Advance(DefaultTickEvery)
	waitFor(t, "второй тик", func() bool { t2, _ := s.LastTick(); return t2.After(first) })

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run не остановился после отмены контекста")
	}
	waitFor(t, "завершение горутин планировщика", func() bool { return runtime.NumGoroutine() <= before })
}

func TestRun_StuckWorkerDoesNotHangShutdown(t *testing.T) {
	e := newEnv(t)
	e.addMachine("192.0.2.1")
	r := newStub(e)
	r.block = make(chan struct{})
	r.deaf = true // опрос не слышит отмену
	s, err := New(e.options(r, func(o *Options) { o.ShutdownTimeout = 100 * time.Millisecond }))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	waitFor(t, "опрос начался", func() bool { return r.count("", "") == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("остановка зависла на опросе, который не слышит отмену")
	}
	if !strings.Contains(e.logs.String(), "работники не остановились в срок") {
		t.Error("в журнале нет предупреждения о том, что работник не остановился")
	}
	close(r.block)
	waitFor(t, "работник завершился", func() bool { return s.Idle() })
}

func TestMetrics_NoMachineNamesInLabels(t *testing.T) {
	e := newEnv(t)
	id := e.addMachine("192.0.2.1")
	bad := e.addMachine("192.0.2.2")
	r := newStub(e)
	r.outcome = func(id string, _ domain.PollKind) string {
		if id == bad {
			return "ssh_auth_failed"
		}
		return ""
	}
	s, sctx := e.scheduler(r, nil)
	e.tick(s, sctx)
	e.tick(s, sctx)
	var b strings.Builder
	if err := e.reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	text := b.String()
	for _, want := range []string{"pc_admin_poll_ticks_total 2", `pc_admin_poll_runs_total{kind="status",result="ok"}`,
		`pc_admin_poll_runs_total{kind="status",result="ssh_auth_failed"}`, "pc_admin_poll_paused_machines 1", "pc_admin_poll_queue_depth 0",
		"pc_admin_poll_run_duration_seconds_count"} {
		if !strings.Contains(text, want) {
			t.Errorf("в метриках нет %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{id, bad, "192.0.2.", "Тестовая машина"} {
		if strings.Contains(text, secret) {
			t.Errorf("в метриках есть %q", secret)
		}
	}
}

func TestLogs_NoMachineNamesAddressesOrLists(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.addMachine("192.0.2." + itoa(i+1))
	}
	r := newStub(e)
	s, sctx := e.scheduler(r, nil)
	e.tick(s, sctx)
	e.tick(s, sctx)
	logs := e.logs.String()
	if logs == "" {
		t.Fatal("журнал пуст: ожидалась хотя бы запись тика")
	}
	for _, bad := range []string{"Тестовая машина", "192.0.2.", "items"} {
		if strings.Contains(logs, bad) {
			t.Errorf("в журнале автоопроса есть %q:\n%s", bad, logs)
		}
	}
}

func TestNew_Validation(t *testing.T) {
	e := newEnv(t)
	r := newStub(e)
	if _, err := New(e.options(r, func(o *Options) { o.Concurrency = 0 })); err == nil {
		t.Error("число работников 0 принято")
	}
	if _, err := New(e.options(r, func(o *Options) { delete(o.Intervals, domain.PollStatus) })); err == nil {
		t.Error("нет интервала состояния — ожидалась ошибка")
	}
	if _, err := New(e.options(nil, nil)); err == nil {
		t.Error("нет опроса — ожидалась ошибка")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("не дождались: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
