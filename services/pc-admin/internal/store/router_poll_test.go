package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func pollRec() domain.AuditRecord {
	return domain.AuditRecord{Actor: "scheduler", Caller: "pc-admin", RequestID: "req-example", Action: domain.ActionRouterPoll, Result: domain.ResultOK}
}

// pollSave записывает итог опроса планировщиком: удачный (со снимком) или неудачный (код ошибки).
func pollSave(t *testing.T, s *Store, id string, at time.Time, snap *domain.RouterSnapshot, mut func(*domain.RouterCollectSave)) {
	t.Helper()
	save := domain.RouterCollectSave{Outcome: okOutcome(), Run: runOK(at), Snapshot: snap,
		Poll: &domain.PollSave{NextDue: at.Add(15 * time.Minute)}}
	if mut != nil {
		mut(&save)
	}
	if _, _, err := s.SaveRouterCollect(context.Background(), id, save, at, pollRec()); err != nil {
		t.Fatal(err)
	}
}

func failed(code string) func(*domain.RouterCollectSave) {
	return func(c *domain.RouterCollectSave) {
		c.Outcome = domain.RouterCheckOutcome{ErrorCode: code}
		c.Run = domain.CollectRun{Result: domain.CollectFailed, ErrorCode: code, StartedAt: c.Run.StartedAt, FinishedAt: c.Run.FinishedAt}
		c.Snapshot = nil
		c.Poll.Failures = 1
	}
}

func events(t *testing.T, s *Store, f EventFilter) []domain.RouterEvent {
	t.Helper()
	f.Limit = 500
	out, err := s.ListEvents(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func kinds(evs []domain.RouterEvent) map[string]int {
	m := map[string]int{}
	for _, e := range evs {
		m[e.Kind]++
	}
	return m
}

func enablePoll(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	if _, err := s.SetRoutersPoll(context.Background(), ids, true, t0, collectRec()); err != nil {
		t.Fatal(err)
	}
}

func watched(t *testing.T) *Store {
	t.Helper()
	s := open(t)
	s.SetMonitorConfig(MonitorConfig{GoneAfter: 2 * time.Hour, ClientKeep: 72 * time.Hour, UnreachableAfter: 30 * time.Minute})
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	enablePoll(t, s, "r1")
	return s
}

// Опрос включён у роутеров по умолчанию (как у опроса шага 10.18c); выключается и включается пачкой.
func TestSetRoutersPollToggleAndSkips(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), "")
	if r, err := s.GetRouter(ctx, "r1"); err != nil || !r.PollEnabled {
		t.Fatalf("новый роутер опрашивается по умолчанию: %+v %v", r, err)
	}
	if res, err := s.SetRoutersPoll(ctx, []string{"r1", "r2", "r1"}, true, t0, collectRec()); err != nil || res.Changed != 0 || res.Unchanged != 1 || res.SkippedNoPassword != 1 {
		t.Fatalf("включение уже включённого: %+v %v", res, err)
	}
	targets, err := s.ListPollTargets(ctx)
	if err != nil || len(targets) != 2 || targets[0].RouterID != "r1" || !targets[0].HasPassword || targets[0].NextDueAt != nil {
		t.Fatalf("роутеры в опросе: %+v %v", targets, err)
	}
	if _, err := s.SetRoutersPoll(ctx, []string{"r1", "missing"}, false, t0, collectRec()); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("неизвестный id: %v", err)
	}
	if targets, _ = s.ListPollTargets(ctx); len(targets) != 2 {
		t.Fatal("при ошибке ничего не должно измениться")
	}
	res, err := s.SetRoutersPoll(ctx, []string{"r1", "r2"}, false, t0, collectRec())
	if err != nil || res.Changed != 2 {
		t.Fatalf("выключение: %+v %v", res, err)
	}
	if targets, _ = s.ListPollTargets(ctx); len(targets) != 0 {
		t.Fatal("выключенный роутер не опрашивается")
	}
	if res, err = s.SetRoutersPoll(ctx, []string{"r1", "r2"}, true, t0, collectRec()); err != nil || res.Changed != 1 || res.SkippedNoPassword != 1 {
		t.Fatalf("повторное включение: %+v %v", res, err)
	}
}

func TestManualCollectCreatesNoEventsWithoutPolling(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	saveCollect(t, s, "r1", snapshot(t0, 1, 2), runOK(t0), t0)
	saveCollect(t, s, "r1", snapshot(t0.Add(time.Hour), 3), runOK(t0.Add(time.Hour)), t0.Add(time.Hour))
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("ручной сбор без опроса не создаёт событий: %+v", evs)
	}
	// Без опроса устройства всё равно помечаются пропавшими, а не удаляются.
	all := list(t, s, ClientFilter{RouterID: "r1", Present: PresentAny})
	if len(all) != 3 {
		t.Fatalf("все устройства: %d", len(all))
	}
	gone := list(t, s, ClientFilter{RouterID: "r1", Present: PresentNo})
	if len(gone) != 2 || gone[0].Present || gone[0].GoneAt == nil {
		t.Fatalf("пропавшие: %+v", gone)
	}
}

func TestFirstSnapshotDoesNotRaiseDeviceEvents(t *testing.T) {
	s := watched(t)
	pollSave(t, s, "r1", t0, snapshot(t0, 1, 2, 3), nil)
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("первый снимок запоминает исходное состояние, событий нет: %+v", evs)
	}
	st, err := loadPollState(context.Background(), s.db, "r1")
	if err != nil || !st.Armed || !st.DevicesArmed || st.ConsecutiveFailures != 0 || st.LastProfile != domain.ProfileLight {
		t.Fatalf("состояние опроса: %+v %v", st, err)
	}
	later := t0.Add(15 * time.Minute)
	pollSave(t, s, "r1", later, snapshot(later, 1, 2, 3, 4), nil)
	evs := events(t, s, EventFilter{})
	if len(evs) != 1 || evs[0].Kind != domain.EventDeviceAppeared || evs[0].MAC != mac(4) || !evs[0].Open {
		t.Fatalf("новое устройство: %+v", evs)
	}
	if evs[0].IP == "" || evs[0].Interface == "" || len(evs[0].Details) != 0 {
		t.Fatalf("поля события: %+v", evs[0])
	}
}

func TestDeviceGoneAndReturn(t *testing.T) {
	s := watched(t)
	pollSave(t, s, "r1", t0, snapshot(t0, 1, 2), nil)
	// Устройство 2 пропало, но ещё не на два часа: события нет, устройство «не присутствует».
	at := t0.Add(time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 1), nil)
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("рано для device_gone: %+v", evs)
	}
	// Прошло больше двух часов с последнего присутствия.
	at = t0.Add(3 * time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 1), nil)
	evs := events(t, s, EventFilter{})
	if len(evs) != 1 || evs[0].Kind != domain.EventDeviceGone || evs[0].MAC != mac(2) || !evs[0].Open {
		t.Fatalf("device_gone: %+v", evs)
	}
	// Ещё один опрос — событие не множится.
	at = t0.Add(3*time.Hour + 15*time.Minute)
	pollSave(t, s, "r1", at, snapshot(at, 1), nil)
	if evs = events(t, s, EventFilter{}); len(evs) != 1 {
		t.Fatalf("повтор не должен создавать событие: %+v", evs)
	}
	// Устройство вернулось: событие закрывается, device_appeared нет.
	at = t0.Add(4 * time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 1, 2), nil)
	evs = events(t, s, EventFilter{})
	if len(evs) != 1 || evs[0].Open || kinds(evs)[domain.EventDeviceAppeared] != 0 {
		t.Fatalf("возвращение: %+v", evs)
	}
	for _, h := range list(t, s, ClientFilter{RouterID: "r1", Present: PresentAny}) {
		if !h.Present || h.GoneAt != nil {
			t.Fatalf("устройство должно быть на месте: %+v", h)
		}
	}
}

func TestIPAndPortChangeEventsDedupAndAck(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	moved := func(at time.Time, ip, iface string) *domain.RouterSnapshot {
		sn := snapshot(at, 1)
		sn.Clients[0].LeaseAddress, sn.Clients[0].ARPAddress, sn.Clients[0].Interface = ip, ip, iface
		return sn
	}
	at := t0.Add(15 * time.Minute)
	pollSave(t, s, "r1", at, moved(at, "192.0.2.201", "ether3"), nil)
	at = t0.Add(30 * time.Minute)
	pollSave(t, s, "r1", at, moved(at, "192.0.2.202", "ether3"), nil)
	evs := events(t, s, EventFilter{Kind: domain.EventDeviceIPChanged})
	if len(evs) != 1 || evs[0].IP != "192.0.2.202" || evs[0].Details["old_ip"] != "192.0.2.201" {
		t.Fatalf("одно открытое событие на устройство, с последним адресом: %+v", evs)
	}
	at = t0.Add(45 * time.Minute)
	pollSave(t, s, "r1", at, moved(at, "192.0.2.202", "ether7"), nil)
	if evs = events(t, s, EventFilter{Kind: domain.EventDevicePortChanged}); len(evs) != 1 || evs[0].Details["old_interface"] != "ether3" {
		t.Fatalf("смена порта: %+v", evs)
	}
	// Подтверждение закрывает разовое событие; повторное — пропускается.
	id := evs[0].ID
	e, err := s.AckEvent(ctx, id, "admin-example", at)
	if err != nil || e.Open || e.AckBy != "admin-example" || e.AckAt == nil {
		t.Fatalf("подтверждение: %+v %v", e, err)
	}
	acked, skipped, err := s.AckEvents(ctx, []int64{id, id, 99999}, "admin-example", at)
	if err != nil || acked != 0 || skipped != 2 {
		t.Fatalf("повторное подтверждение: acked=%d skipped=%d %v", acked, skipped, err)
	}
	if _, err := s.AckEvent(ctx, 99999, "admin-example", at); !errors.Is(err, ErrEventNotFound) {
		t.Fatalf("нет такого события: %v", err)
	}
	// После закрытия новое такое же событие создаётся заново.
	at = t0.Add(time.Hour)
	pollSave(t, s, "r1", at, moved(at, "192.0.2.202", "ether3"), nil)
	if evs = events(t, s, EventFilter{Kind: domain.EventDevicePortChanged}); len(evs) != 2 {
		t.Fatalf("новое событие после подтверждения: %+v", evs)
	}
}

func TestAckStateEventStaysOpen(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	pollSave(t, s, "r1", t0.Add(15*time.Minute), nil, failed(domain.RouterErrAuthFailed))
	evs := events(t, s, EventFilter{Kind: domain.EventRouterPaused})
	if len(evs) != 1 || !evs[0].Open || evs[0].Severity != domain.SeverityCritical || evs[0].Details["reason"] != domain.RouterErrAuthFailed {
		t.Fatalf("пауза: %+v", evs)
	}
	if _, err := s.AckEvent(ctx, evs[0].ID, "admin-example", t0.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	evs = events(t, s, EventFilter{Kind: domain.EventRouterPaused})
	if !evs[0].Open || evs[0].AckAt == nil {
		t.Fatalf("состояние остаётся открытым, но подтверждено: %+v", evs[0])
	}
	sum, err := s.Summary(ctx)
	if err != nil || sum.OpenEvents.Critical != 1 || sum.UnackedEvents.Critical != 0 {
		t.Fatalf("сводка: %+v %v", sum, err)
	}
}

func TestUnreachableThresholdRecoveryAndSuppression(t *testing.T) {
	s := watched(t)
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	// Неудача до порога (30 минут) события не создаёт.
	pollSave(t, s, "r1", t0.Add(15*time.Minute), nil, failed(domain.RouterErrTimeout))
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("до порога событий нет: %+v", evs)
	}
	// Сетевая проблема у нас: события нет и после порога.
	pollSave(t, s, "r1", t0.Add(50*time.Minute), nil, func(c *domain.RouterCollectSave) {
		failed(domain.RouterErrTimeout)(c)
		c.Poll.SuppressUnreachable = true
	})
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("при сетевой проблеме событий нет: %+v", evs)
	}
	// Обычная неудача после порога — router_unreachable (одно).
	pollSave(t, s, "r1", t0.Add(55*time.Minute), nil, failed(domain.RouterErrTimeout))
	pollSave(t, s, "r1", t0.Add(70*time.Minute), nil, failed(domain.RouterErrRefused))
	evs := events(t, s, EventFilter{})
	if len(evs) != 1 || evs[0].Kind != domain.EventRouterUnreachable || !evs[0].Open {
		t.Fatalf("недоступен: %+v", evs)
	}
	// Возвращение: недоступность закрыта, создано router_recovered.
	pollSave(t, s, "r1", t0.Add(90*time.Minute), snapshot(t0.Add(90*time.Minute), 1), nil)
	got := kinds(events(t, s, EventFilter{}))
	if got[domain.EventRouterRecovered] != 1 || got[domain.EventRouterUnreachable] != 1 {
		t.Fatalf("возвращение: %v", got)
	}
	if open := true; len(events(t, s, EventFilter{Open: &open, Kind: domain.EventRouterUnreachable})) != 0 {
		t.Fatal("недоступность должна быть закрыта")
	}
	st, _ := loadPollState(context.Background(), s.db, "r1")
	if st.ConsecutiveFailures != 0 || st.UnreachableSince != nil || st.LastErrorCode != "" {
		t.Fatalf("счётчики после возвращения: %+v", st)
	}
}

func TestRebootAndVersionEventsNeedArming(t *testing.T) {
	s := watched(t)
	up := func(sec int64) func(*domain.RouterCollectSave) {
		return func(c *domain.RouterCollectSave) { c.Outcome.UptimeSeconds = &sec }
	}
	setUp := func(at time.Time, sec int64, ver string, snap *domain.RouterSnapshot) {
		pollSave(t, s, "r1", at, snap, func(c *domain.RouterCollectSave) {
			up(sec)(c)
			c.Outcome.ROSVersion = ver
		})
	}
	// Первый удачный сеанс запоминает состояние (даже без снимка устройств событий нет).
	setUp(t0, 5000, "7.14", snapshot(t0, 1))
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("исходное состояние: %+v", evs)
	}
	at := t0.Add(15 * time.Minute)
	setUp(at, 100, "7.15", snapshot(at, 1))
	got := kinds(events(t, s, EventFilter{}))
	if got[domain.EventRouterRebooted] != 1 || got[domain.EventRouterVersion] != 1 || len(got) != 2 {
		t.Fatalf("перезагрузка и смена версии: %v", got)
	}
	ev := events(t, s, EventFilter{Kind: domain.EventRouterVersion})[0]
	if ev.Details["old"] != "7.14" || ev.Details["new"] != "7.15" {
		t.Fatalf("детали версии: %v", ev.Details)
	}
}

func TestServiceExposedEvent(t *testing.T) {
	s := watched(t)
	secs := func(json string) func(*domain.RouterCollectSave) {
		return func(c *domain.RouterCollectSave) {
			c.Sections = []domain.RouterSectionSave{{Section: domain.SectionServices, OK: true, Data: domain.SectionData(json)}}
		}
	}
	// Это состояние роутера, а не изменение: событие создаётся и при первом опросе.
	pollSave(t, s, "r1", t0, snapshot(t0, 1), secs(`{"services":[{"name":"telnet","disabled":false},{"name":"ssh","disabled":false}]}`))
	evs := events(t, s, EventFilter{})
	if len(evs) != 1 || evs[0].Kind != domain.EventRouterServiceOpen || evs[0].Details["service"] != "telnet" || !evs[0].Open {
		t.Fatalf("служба включена: %+v", evs)
	}
	at := t0.Add(6 * time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 1), secs(`{"services":[{"name":"telnet","disabled":true}]}`))
	if evs = events(t, s, EventFilter{}); len(evs) != 1 || evs[0].Open {
		t.Fatalf("служба выключена: событие закрыто: %+v", evs)
	}
}

func TestConfigChangedEventOnlyForExternalChanges(t *testing.T) {
	s := watched(t)
	cfg := func(reason, text string) func(*domain.RouterCollectSave) {
		return func(c *domain.RouterCollectSave) {
			c.Poll.Config = &domain.ConfigSave{Reason: reason, Content: text, ROSVersion: "7.14", Keep: 10}
		}
	}
	pollSave(t, s, "r1", t0, snapshot(t0, 1), cfg(domain.ConfigReasonScheduled, "/ip address\nadd address=192.0.2.1/24"))
	step := func(h int, reason, text string) {
		at := t0.Add(time.Duration(h) * time.Hour)
		pollSave(t, s, "r1", at, snapshot(at, 1), cfg(reason, text))
	}
	step(1, domain.ConfigReasonScheduled, "/ip address\nadd address=192.0.2.1/24") // то же самое
	if evs := events(t, s, EventFilter{Kind: domain.EventRouterConfig}); len(evs) != 0 {
		t.Fatalf("конфигурация не менялась: %+v", evs)
	}
	step(2, domain.ConfigReasonPostChange, "/ip address\nadd address=192.0.2.9/24") // запись из панели
	if evs := events(t, s, EventFilter{Kind: domain.EventRouterConfig}); len(evs) != 0 {
		t.Fatalf("снимок после записи из панели изменением не считается: %+v", evs)
	}
	step(3, domain.ConfigReasonScheduled, "/ip address\nadd address=192.0.2.10/24") // кто-то поправил на роутере
	if evs := events(t, s, EventFilter{Kind: domain.EventRouterConfig}); len(evs) != 1 || evs[0].Severity != domain.SeverityWarn {
		t.Fatalf("внешнее изменение: %+v", evs)
	}
}

func TestHaltAndResumePoller(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	changed, err := s.HaltPoller(ctx, domain.HaltAuthBreaker, t0, domain.Details("routers", "3"))
	if err != nil || !changed {
		t.Fatalf("остановка: %v %v", changed, err)
	}
	if changed, _ = s.HaltPoller(ctx, domain.HaltAuthBreaker, t0, nil); changed {
		t.Fatal("повторная остановка ничего не меняет")
	}
	st, err := s.PollerState(ctx)
	if err != nil || !st.Halted || st.HaltedReason != domain.HaltAuthBreaker || st.HaltedAt == nil {
		t.Fatalf("состояние: %+v %v", st, err)
	}
	if evs := events(t, s, EventFilter{}); len(evs) != 1 || evs[0].Kind != domain.EventSchedulerHalted || evs[0].RouterID != "" {
		t.Fatalf("scheduler_halted: %+v", evs)
	}
	rec := domain.AuditRecord{Actor: "admin-example", Caller: "panel", RequestID: "req-example", Action: domain.ActionRouterPollerResume, Result: domain.ResultOK}
	if changed, err = s.ResumePoller(ctx, t0.Add(time.Hour), rec); err != nil || !changed {
		t.Fatalf("возобновление: %v %v", changed, err)
	}
	if changed, _ = s.ResumePoller(ctx, t0.Add(time.Hour), rec); changed {
		t.Fatal("возобновлять нечего")
	}
	got := kinds(events(t, s, EventFilter{}))
	if got[domain.EventSchedulerHalted] != 1 || got[domain.EventSchedulerResumed] != 1 {
		t.Fatalf("события: %v", got)
	}
	open := true
	if evs := events(t, s, EventFilter{Open: &open, Kind: domain.EventSchedulerHalted}); len(evs) != 0 {
		t.Fatal("остановка закрыта")
	}
	if st, _ = s.PollerState(ctx); st.Halted {
		t.Fatalf("после возобновления: %+v", st)
	}
}

func TestNetworkIssueSingleEvent(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i, issue := range []bool{true, true, true, false} {
		if err := s.RecordPollCycle(ctx, t0.Add(time.Duration(i)*time.Minute), true, issue, domain.Details("window_seconds", "600")); err != nil {
			t.Fatal(err)
		}
	}
	evs := events(t, s, EventFilter{Kind: domain.EventNetworkIssue})
	if len(evs) != 1 || evs[0].Open {
		t.Fatalf("одно событие на всю проблему, закрытое после её конца: %+v", evs)
	}
	st, _ := s.PollerState(ctx)
	if st.NetworkIssue || st.LastCycleAt == nil {
		t.Fatalf("состояние: %+v", st)
	}
}

func TestDisablePollClosesUnreachableAndReenableRearms(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	pollSave(t, s, "r1", t0.Add(40*time.Minute), nil, failed(domain.RouterErrTimeout))
	pollSave(t, s, "r1", t0.Add(75*time.Minute), nil, failed(domain.RouterErrTimeout))
	open := true
	if evs := events(t, s, EventFilter{Open: &open}); len(evs) != 1 {
		t.Fatalf("недоступность открыта: %+v", evs)
	}
	if _, err := s.SetRoutersPoll(ctx, []string{"r1"}, false, t0.Add(2*time.Hour), collectRec()); err != nil {
		t.Fatal(err)
	}
	if evs := events(t, s, EventFilter{Open: &open}); len(evs) != 0 {
		t.Fatalf("при выключении опроса недоступность закрывается: %+v", evs)
	}
	enablePoll(t, s, "r1")
	st, _ := loadPollState(ctx, s.db, "r1")
	if !st.Enabled || st.Armed || st.NextDueAt != nil || st.ConsecutiveFailures != 0 {
		t.Fatalf("после повторного включения расписание и «взведённость» сбрасываются: %+v", st)
	}
	// Первый снимок после включения снова ничего не сравнивает.
	at := t0.Add(3 * time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 5, 6), nil)
	if evs := events(t, s, EventFilter{Kind: domain.EventDeviceAppeared}); len(evs) != 0 {
		t.Fatalf("первый снимок после включения: %+v", evs)
	}
}

func TestPausedEventReconcile(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	pollSave(t, s, "r1", t0.Add(15*time.Minute), nil, failed(domain.RouterErrAuthFailed))
	open := true
	if evs := events(t, s, EventFilter{Open: &open, Kind: domain.EventRouterPaused}); len(evs) != 1 {
		t.Fatalf("пауза: %+v", evs)
	}
	// Роутер на паузе — событие остаётся.
	if err := s.ReconcileRouterEvents(ctx, t0.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	r, _ := s.GetRouter(ctx, "r1")
	if r.State != domain.RouterPaused {
		t.Fatalf("после отказа входа роутер на паузе: %s", r.State)
	}
	if evs := events(t, s, EventFilter{Open: &open, Kind: domain.EventRouterPaused}); len(evs) != 1 {
		t.Fatalf("пауза ещё действует: %+v", evs)
	}
	// Пароль сменили — роутер снова не на паузе; событие закрывается при сверке.
	if _, err := s.SetRouterCredentials(ctx, "r1", nil, secretPtr(rtPwTwo), t0.Add(30*time.Minute), routerRec(domain.ActionRouterCredentials)); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterEvents(ctx, t0.Add(31*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if evs := events(t, s, EventFilter{Open: &open, Kind: domain.EventRouterPaused}); len(evs) != 0 {
		t.Fatalf("пауза снята: %+v", evs)
	}
}

func TestCleanupRouterData(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1, 2), nil)
	at := t0.Add(time.Hour)
	pollSave(t, s, "r1", at, snapshot(at, 1, 3), nil) // 3 — новое устройство, 2 — пропало
	if _, _, err := s.AckEvents(ctx, []int64{events(t, s, EventFilter{})[0].ID}, "admin-example", at); err != nil {
		t.Fatal(err)
	}
	// Через 100 часов: пропавшее устройство хранится 72 часа — удаляется; закрытые события старше 24 часов — тоже.
	now := t0.Add(100 * time.Hour)
	ev, cl, err := s.CleanupRouterData(ctx, now, 24*time.Hour)
	if err != nil || cl != 1 || ev != 1 {
		t.Fatalf("чистка: события %d, устройства %d, %v", ev, cl, err)
	}
	if n := len(list(t, s, ClientFilter{RouterID: "r1", Present: PresentAny})); n != 2 {
		t.Fatalf("осталось устройств: %d", n)
	}
}

func TestListEventsFiltersCursorAndSummary(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	pollSave(t, s, "r1", t0, snapshot(t0, 1), nil)
	for i := 2; i <= 6; i++ {
		at := t0.Add(time.Duration(i) * time.Minute)
		pollSave(t, s, "r1", at, snapshot(at, 1, i), nil)
	}
	all := events(t, s, EventFilter{})
	if len(all) != 5 || all[0].ID < all[len(all)-1].ID {
		t.Fatalf("от новых к старым: %d", len(all))
	}
	page, err := s.ListEvents(ctx, EventFilter{Limit: 2, BeforeID: all[1].ID})
	if err != nil || len(page) != 2 || page[0].ID != all[2].ID {
		t.Fatalf("курсор: %+v %v", page, err)
	}
	if n, err := s.CountEvents(ctx, EventFilter{BeforeID: all[1].ID, Severity: domain.SeverityInfo}); err != nil || n != 5 {
		t.Fatalf("число не зависит от курсора: %d %v", n, err)
	}
	from, to := t0.Add(3*time.Minute), t0.Add(4*time.Minute)
	if got := events(t, s, EventFilter{From: &from, To: &to}); len(got) != 2 {
		t.Fatalf("период: %d", len(got))
	}
	if got := events(t, s, EventFilter{RouterID: "r1", Kind: domain.EventRouterConfig}); len(got) != 0 {
		t.Fatalf("вид: %+v", got)
	}
	if got := events(t, s, EventFilter{RouterID: "other"}); len(got) != 0 {
		t.Fatalf("другой роутер: %+v", got)
	}
	yes := true
	if _, _, err := s.AckEvents(ctx, []int64{all[0].ID, all[1].ID}, "admin-example", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := events(t, s, EventFilter{Acked: &yes}); len(got) != 2 {
		t.Fatalf("подтверждённые: %d", len(got))
	}
	no := false
	if got := events(t, s, EventFilter{Acked: &no}); len(got) != 3 {
		t.Fatalf("неподтверждённые: %d", len(got))
	}
	sum, err := s.Summary(ctx)
	if err != nil || sum.Total != 1 || sum.PollingRouter != 1 || sum.NotPolled != 0 || sum.OpenEvents.Info != 3 || sum.UnackedEvents.Info != 3 {
		t.Fatalf("сводка: %+v %v", sum, err)
	}
}

func TestPollDeferredKeepsFailureCount(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	if err := s.ScheduleRouterPoll(ctx, "r1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPollDeferred(ctx, "r1", t0.Add(15*time.Minute), "paused", t0); err != nil {
		t.Fatal(err)
	}
	st, _ := loadPollState(ctx, s.db, "r1")
	if st.NextDueAt == nil || !st.NextDueAt.Equal(t0.Add(15*time.Minute)) || st.LastErrorCode != "paused" || st.ConsecutiveFailures != 0 {
		t.Fatalf("отказ защиты: %+v", st)
	}
	r, _ := s.GetRouter(ctx, "r1")
	if !r.PollEnabled || r.NextDueAt == nil || r.PollErrorCode != "paused" || r.LastPolledAt == nil {
		t.Fatalf("поля опроса у роутера: %+v", r)
	}
}

// События пишутся в той же транзакции, что снимок: сбой записи события — ни нового снимка, ни события.
func TestSnapshotAndEventsAreOneTransaction(t *testing.T) {
	s := watched(t)
	pollSave(t, s, "r1", t0, snapshot(t0, 1, 2), nil)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_event BEFORE INSERT ON router_events BEGIN SELECT RAISE(ABORT, 'сбой'); END`); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(15 * time.Minute)
	save := domain.RouterCollectSave{Outcome: okOutcome(), Run: runOK(later), Snapshot: snapshot(later, 1, 2, 3),
		Poll: &domain.PollSave{NextDue: later.Add(15 * time.Minute)}}
	if _, _, err := s.SaveRouterCollect(context.Background(), "r1", save, later, pollRec()); err == nil {
		t.Fatal("сбой записи события должен вернуть ошибку")
	}
	if n := len(list(t, s, ClientFilter{RouterID: "r1", Present: PresentAny})); n != 2 {
		t.Fatalf("снимок не должен измениться: %d устройств", n)
	}
	if st, _ := loadPollState(context.Background(), s.db, "r1"); st.LastPolledAt == nil || !st.LastPolledAt.Equal(t0) {
		t.Fatalf("расписание не должно измениться: %+v", st)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_event"); err != nil {
		t.Fatal(err)
	}
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("событий быть не должно: %+v", evs)
	}
}

// Опрос «только проверка»: события роутера создаются в одной транзакции с итогом; события устройств не создаются.
func TestSaveRouterPollCheckEvents(t *testing.T) {
	s := watched(t)
	ctx := context.Background()
	up := int64(7200)
	save := func(at time.Time, o domain.RouterCheckOutcome) {
		t.Helper()
		poll := domain.PollSave{NextDue: at.Add(30 * time.Minute)}
		if !o.OK {
			poll.Failures = 1
		}
		if _, err := s.SaveRouterPollCheck(ctx, "r1", o, poll, at, domain.AuditRecord{}); err != nil {
			t.Fatal(err)
		}
	}
	ok := okOutcome()
	ok.UptimeSeconds, ok.ROSVersion = &up, "7.14"
	save(t0, ok)
	st, _ := loadPollState(ctx, s.db, "r1")
	if !st.Armed || st.DevicesArmed {
		t.Fatalf("первая проверка запоминает исходное состояние роутера, но не устройств: %+v", st)
	}
	if evs := events(t, s, EventFilter{}); len(evs) != 0 {
		t.Fatalf("первый сеанс событий не создаёт: %+v", evs)
	}
	down := int64(60)
	again := okOutcome()
	again.UptimeSeconds, again.ROSVersion = &down, "7.15"
	save(t0.Add(30*time.Minute), again)
	if k := kinds(events(t, s, EventFilter{})); k[domain.EventRouterRebooted] != 1 || k[domain.EventRouterVersion] != 1 {
		t.Fatalf("перезагрузка и смена версии: %v", k)
	}
	save(t0.Add(time.Hour), domain.RouterCheckOutcome{ErrorCode: domain.RouterErrTimeout})
	save(t0.Add(time.Hour+31*time.Minute), domain.RouterCheckOutcome{ErrorCode: domain.RouterErrTimeout})
	if k := kinds(events(t, s, EventFilter{Open: boolPtr(true)})); k[domain.EventRouterUnreachable] != 1 {
		t.Fatalf("недоступность по порогу: %v", k)
	}
}

func boolPtr(b bool) *bool { return &b }
