package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/poller"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Тесты автоопроса (шаг 10.15) на настоящих remote.Service, базе и поддельном SSH-сервере. Интервалы в миллисекунды:
// «созревание» по времени проверено в пакете poller на фальшивых часах, здесь важны паузы, переходы и один сеанс на машину.

const otherPassword = "example-other-secret-7"

func pollingConfig() *PollingConfig {
	return &PollingConfig{Enabled: true, StatusInterval: 10 * time.Minute, PortsInterval: 6 * time.Hour,
		SoftwareInterval: 24 * time.Hour, FirewallInterval: 0, Concurrency: 3, BackoffMax: time.Hour}
}

// startPoller создаёт планировщик; тики делает тест (autoTick), а не часы. Порты и ПО «созревают» через 1 мс,
// состояние — через statusEvery: тяжёлые виды опрашиваются только у машин со свежим состоянием (моложе двух
// интервалов), поэтому для проверки порт/ПО интервал состояния берут большим, для проверки повторных попыток — 1 мс.
func (f *fixture) startPoller(t *testing.T, statusEvery ...time.Duration) *poller.Scheduler {
	t.Helper()
	every := time.Millisecond
	if len(statusEvery) > 0 {
		every = statusEvery[0]
	}
	s, err := poller.New(poller.Options{
		Config: poller.Config{
			Enabled: true,
			Intervals: map[domain.PollKind]time.Duration{
				domain.PollStatus: every, domain.PollPorts: time.Millisecond, domain.PollSoftware: time.Millisecond,
			},
			Concurrency: 2, BackoffMax: time.Hour, ShutdownTimeout: 2 * time.Second,
		},
		Store: f.st, Runner: f.ssh.remote, Metrics: metrics.New(), Logger: slog.New(slog.NewJSONHandler(f.logs, nil)),
		Jitter: func(string, domain.PollKind, time.Duration) time.Duration { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Start(ctx)
	f.ssh.sched.Store(s)
	f.pollCtx = ctx
	return s
}

// autoTick делает один тик и ждёт, пока очередь опустеет.
func (f *fixture) autoTick(t *testing.T, s *poller.Scheduler) int {
	t.Helper()
	time.Sleep(3 * time.Millisecond) // интервалы в 1 мс: всё, что опрошено на прошлом тике, снова «созрело»
	n := s.Tick(f.pollCtx)
	eventually(t, "очередь автоопроса опустела", s.Idle)
	f.sync(t)
	return n
}

// systemEntries — записи аудита машины от имени сервиса: «действие/результат».
func (f *fixture) systemEntries(t *testing.T, id string) []string {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=100"})
	items, _ := r.json(t)["items"].([]any)
	var out []string
	for i := len(items) - 1; i >= 0; i-- {
		e, _ := items[i].(map[string]any)
		if e["actor"] == domain.ActorSystem {
			out = append(out, fmt.Sprintf("%v/%v", e["action"], e["result"]))
		}
	}
	return out
}

func countOf(list []string, prefix string) int {
	n := 0
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func TestAuto_AuthFailureStopsAfterOneAttemptAndNeverRetries(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{serverPasswd: otherPassword, polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t)

	for i := 0; i < 6; i++ {
		f.autoTick(t, s)
	}
	if n := f.ssh.server().Connections(); n != 1 {
		t.Fatalf("соединений с машиной после отказа во входе: %d, ожидалось ровно одно", n)
	}
	m := f.machine(t, id)
	if m["poll_paused_reason"] != "ssh_auth_failed" || m["status_attempted_at"] == nil || m["last_online_at"] != nil {
		t.Fatalf("поля машины: %v", m)
	}
	if e := f.systemEntries(t, id); countOf(e, "poll.pause/") != 1 || len(e) != 1 {
		t.Fatalf("аудит от сервиса: %v (ожидалась одна запись о паузе)", e)
	}
	info := f.do(t, call{method: "GET", path: "/v1/info"}).json(t)["polling"].(map[string]any)
	if info["paused_machines"] != float64(1) || info["last_tick_at"] == nil {
		t.Errorf("polling в /v1/info: %v", info)
	}
	logs := f.logs.String()
	for _, bad := range []string{sshPassword, otherPassword, "PC-11.100.0.10", "11.100.0.10"} {
		if strings.Contains(logs, bad) {
			t.Errorf("в журнале есть %q", bad)
		}
	}
}

func TestAuto_PausedMachineWithoutOwnPasswordIsTriedOnce(t *testing.T) {
	// Две машины: вторая отвечает. Первая (чужой пароль) не мешает второй и опрашивается ровно один раз.
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	bad := f.addMachinePw(t, "11.100.0.11", otherPassword)
	good := f.addMachine(t, "11.100.0.12")
	s := f.startPoller(t)
	for i := 0; i < 4; i++ {
		f.autoTick(t, s)
	}
	if got := f.machine(t, bad)["poll_paused_reason"]; got != "ssh_auth_failed" {
		t.Fatalf("машина с чужим паролем: %v", got)
	}
	if got := f.machine(t, good); got["poll_paused_reason"] != nil || got["online"] != true {
		t.Fatalf("исправная машина: %v", got)
	}
}

func TestAuto_ResumeByManualRefresh(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{serverPasswd: otherPassword, polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t)
	f.autoTick(t, s)
	if f.machine(t, id)["poll_paused_reason"] == nil {
		t.Fatal("машина не ушла в паузу")
	}
	// Администратор исправил вход на машине (теперь пароль подходит) и обновил состояние вручную.
	f.ssh.use(f.ssh.newServer(t, sshPassword, f.ssh.server().HostKey()))
	if r := f.refresh(t, id); r.json(t)["online"] != true {
		t.Fatalf("ручной опрос: %s", r.body)
	}
	if got := f.machine(t, id); got["poll_paused_reason"] != nil || got["online"] != true || got["last_online_at"] == nil {
		t.Fatalf("после удачного ручного опроса: %v", got)
	}
	before := f.ssh.server().Connections()
	f.autoTick(t, s)
	if f.ssh.server().Connections() <= before {
		t.Error("после снятия паузы автоопрос машину не опросил")
	}
	e := f.systemEntries(t, id)
	if countOf(e, "poll.pause/") != 1 || countOf(e, "poll.resume/") != 1 {
		t.Fatalf("аудит: %v", e)
	}
}

func TestAuto_ResumeByPasswordChange(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{serverPasswd: otherPassword, polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t)
	f.autoTick(t, s)
	if f.machine(t, id)["poll_paused_reason"] != "ssh_auth_failed" {
		t.Fatal("машина не ушла в паузу")
	}
	patch := f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, headers: write("panel:pw:poll:1"),
		body: `{"` + pwName + `":"` + otherPassword + `"}`})
	if patch.status != 200 || patch.json(t)["poll_paused_reason"] != nil {
		t.Fatalf("смена пароля: %d %s", patch.status, patch.body)
	}
	f.autoTick(t, s)
	if got := f.machine(t, id); got["online"] != true || got["poll_paused_reason"] != nil {
		t.Fatalf("после смены пароля автоопрос не заработал: %v", got)
	}
	if e := f.systemEntries(t, id); countOf(e, "poll.resume/") != 1 {
		t.Fatalf("аудит: %v", e)
	}
}

func TestAuto_HostKeyMismatchStopsThenForgetResumes(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t)
	f.autoTick(t, s)
	if f.machine(t, id)["ssh_host_key_pinned"] != true {
		t.Fatal("отпечаток не запомнен")
	}
	other := f.ssh.newServer(t, sshPassword, nil) // «переустановили»: на адресе другой ключ хоста
	f.ssh.use(other)
	for i := 0; i < 5; i++ {
		f.autoTick(t, s)
	}
	if n := other.Connections(); n != 1 {
		t.Fatalf("соединений с машиной с чужим ключом хоста: %d, ожидалось ровно одно", n)
	}
	if len(other.AuthMethods()) != 0 {
		t.Errorf("пароль ушёл на хост с чужим ключом: %v", other.AuthMethods())
	}
	if got := f.machine(t, id)["poll_paused_reason"]; got != "host_key_mismatch" {
		t.Fatalf("причина паузы: %v", got)
	}
	reset := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key", headers: write("panel:m:" + id + ":forget:poll")})
	if reset.status != 200 || reset.json(t)["poll_paused_reason"] != nil {
		t.Fatalf("forget-host-key: %d %s", reset.status, reset.body)
	}
	f.autoTick(t, s)
	if got := f.machine(t, id); got["online"] != true || got["ssh_host_key_pinned"] != true {
		t.Fatalf("после сброса отпечатка: %v", got)
	}
}

func TestAuto_QuietOnSuccessAuditOnlyOnTransitions(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t, time.Hour)
	for i := 0; i < 4; i++ {
		f.autoTick(t, s)
	}
	if e := f.systemEntries(t, id); len(e) != 0 {
		t.Fatalf("успешные опросы не должны попадать в аудит: %v", e)
	}
	m := f.machine(t, id)
	if m["online"] != true || m["last_online_at"] == nil || m["status_attempted_at"] == nil {
		t.Fatalf("поля свежести: %v", m)
	}
	for _, kind := range []string{"ports", "software"} {
		r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/" + kind})
		if r.status != 200 || r.json(t)["collected_at"] == nil {
			t.Errorf("%s: автоопрос не собрал снимок: %d", kind, r.status)
		}
	}
	// Ручное обновление тоже отдаёт время попытки (attempted_at): оно не раньше сбора снимка.
	for _, r := range []reply{f.refreshPorts(t, id), f.refreshSoftware(t, id)} {
		if b := r.json(t); r.status != 200 || b["attempted_at"] == nil || b["collected_at"] == nil {
			t.Errorf("состояние снимка: %d %s", r.status, r.body)
		}
	}

	// Машина пропала: одна запись о переходе, сколько бы раз ни опрашивали; вернулась — одна запись о возвращении.
	dead := f.ssh.newServer(t, sshPassword, f.ssh.server().HostKey())
	dead.Close()
	alive := f.ssh.server()
	f.ssh.use(dead)
	s = f.startPoller(t) // теперь состояние опрашивается на каждом тике
	for i := 0; i < 5; i++ {
		f.autoTick(t, s)
	}
	m = f.machine(t, id)
	if m["online"] != false || m["last_online_at"] == nil || m["poll_paused_reason"] != nil {
		t.Fatalf("после пропажи: %v", m)
	}
	f.ssh.use(alive)
	eventually(t, "машина снова онлайн", func() bool {
		f.autoTick(t, s)
		return f.machine(t, id)["online"] == true
	})
	e := f.systemEntries(t, id)
	if countOf(e, "poll.machine_offline/") != 1 || countOf(e, "poll.machine_online/") != 1 || len(e) != 2 {
		t.Fatalf("аудит переходов: %v", e)
	}
	for _, bad := range []string{sshPassword, "PC-11.100.0.10", "11.100.0.10", testSerial, testMAC} {
		if strings.Contains(f.logs.String(), bad) {
			t.Errorf("в журнале есть %q", bad)
		}
	}
}

func TestAuto_OneSessionPerMachineAndBusySkipped(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	f.startPoller(t)
	gate := make(chan struct{})
	f.ssh.setGate(gate)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); f.refresh(t, id) }() // ручной опрос держит машину на скрипте
	eventually(t, "ручной опрос занял машину", func() bool { return f.ssh.server().Connections() == 1 })
	time.Sleep(50 * time.Millisecond)

	res, err := f.ssh.remote.AutoPoll(f.pollCtx, id, domain.PollStatus)
	if err != nil || res.Status != "skipped_busy" {
		t.Fatalf("автоопрос занятой машины: %+v %v", res, err)
	}
	if n := f.ssh.server().Connections(); n != 1 {
		t.Fatalf("автоопрос открыл второй сеанс на занятую машину: %d соединений", n)
	}
	close(gate)
	wg.Wait()
	if res, err = f.ssh.remote.AutoPoll(f.pollCtx, id, domain.PollStatus); err != nil || res.Status != "done" || res.Code != "" {
		t.Fatalf("автоопрос свободной машины: %+v %v", res, err)
	}
}

func TestAuto_ManualWaitsForRunningAutoPollOnSameMachine(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	f.startPoller(t)
	gate := make(chan struct{})
	f.ssh.setGate(gate)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = f.ssh.remote.AutoPoll(f.pollCtx, id, domain.PollStatus) }()
	eventually(t, "автоопрос занял машину", func() bool { return f.ssh.server().Connections() == 1 })
	time.Sleep(50 * time.Millisecond)
	go func() { defer wg.Done(); f.refresh(t, id) }() // ручной опрос ждёт, а не открывает второй сеанс
	time.Sleep(100 * time.Millisecond)
	if n := f.ssh.server().Connections(); n != 1 {
		t.Fatalf("ручной опрос не дождался автоопроса: %d соединений", n)
	}
	close(gate)
	wg.Wait()
	if n := f.ssh.server().MaxConcurrent(); n != 1 {
		t.Fatalf("команд на машине одновременно: %d", n)
	}
}

func TestPollAPI_DisabledByServiceSettings(t *testing.T) {
	f := newFixture(t) // автоопрос выключен настройкой
	g := f.do(t, call{method: "GET", path: "/v1/poll"})
	body := g.json(t)
	if g.status != 200 || body["enabled"] != false || body["last_tick_at"] != nil {
		t.Fatalf("GET /v1/poll: %d %s", g.status, g.body)
	}
	r := f.do(t, call{method: "PUT", path: "/v1/poll", headers: write("panel:poll:1"), body: `{"enabled":true}`})
	if r.status != 409 {
		t.Fatalf("PUT при выключенном автоопросе: %d %s", r.status, r.body)
	}
	// Отказ записан в аудит как неудачная попытка, рабочий выключатель не изменился.
	if acts := f.do(t, call{method: "GET", path: "/v1/audit?limit=20"}).json(t)["items"].([]any); len(acts) != 1 ||
		acts[0].(map[string]any)["result"] != "error" || acts[0].(map[string]any)["actor"] != "admin.test" {
		t.Errorf("аудит отказа: %v", acts)
	}
	if on, err := f.st.PollRuntimeEnabled(context.Background()); err != nil || !on {
		t.Errorf("выключатель изменился: %v %v", on, err)
	}
}

func TestPollAPI_ToggleIdempotentAuditedAndPersistent(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig(), writeMode: domain.WriteOff}) // режим записи не мешает
	g := f.do(t, call{method: "GET", path: "/v1/poll"}).json(t)
	if g["enabled"] != true || g["runtime_enabled"] != true || g["status_interval_seconds"] != float64(600) ||
		g["ports_interval_seconds"] != float64(21600) || g["software_interval_seconds"] != float64(86400) ||
		g["firewall_interval_seconds"] != float64(0) || g["concurrency"] != float64(3) || g["backoff_max_seconds"] != float64(3600) {
		t.Fatalf("GET /v1/poll: %v", g)
	}

	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: map[string]string{"X-Actor": "admin.test"}}); r.status != 400 {
		t.Errorf("без Idempotency-Key: %d", r.status)
	}
	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: map[string]string{"Idempotency-Key": "panel:poll:nox"}}); r.status != 400 {
		t.Errorf("без X-Actor: %d", r.status)
	}
	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{}`, headers: write("panel:poll:empty")}); r.status != 400 {
		t.Errorf("без поля enabled: %d", r.status)
	}
	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, auth: "none", headers: write("panel:poll:noauth")}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}

	off := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: write("panel:poll:off")})
	if off.status != 200 || off.json(t)["runtime_enabled"] != false || off.json(t)["enabled"] != true {
		t.Fatalf("пауза: %d %s", off.status, off.body)
	}
	if again := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: write("panel:poll:off")}); again.status != 200 {
		t.Errorf("повтор с тем же ключом: %d", again.status)
	}
	// Тот же результат под новым ключом: состояние не изменилось — в аудит не пишется.
	if same := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: write("panel:poll:off2")}); same.status != 200 {
		t.Errorf("повторная пауза: %d", same.status)
	}
	toggles := func() int {
		r := f.do(t, call{method: "GET", path: "/v1/audit?limit=100"})
		items, _ := r.json(t)["items"].([]any)
		n := 0
		for _, it := range items {
			if e, _ := it.(map[string]any); e["action"] == "poll.toggle" {
				n++
				if e["actor"] != "admin.test" || e["result"] != "ok" {
					t.Errorf("запись аудита: %v", e)
				}
			}
		}
		return n
	}
	if n := toggles(); n != 1 {
		t.Fatalf("записей poll.toggle после паузы: %d, ожидалась одна", n)
	}

	// После «перезапуска» (новое открытие базы) пауза сохраняется.
	st2, err := store.Open(context.Background(), f.dbPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	on, err := st2.PollRuntimeEnabled(context.Background())
	_ = st2.Close()
	if err != nil || on {
		t.Fatalf("после переоткрытия базы: runtime=%v err=%v", on, err)
	}

	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":true}`, headers: write("panel:poll:on")}); r.status != 200 || r.json(t)["runtime_enabled"] != true {
		t.Fatalf("возобновление: %d %s", r.status, r.body)
	}
	if n := toggles(); n != 2 {
		t.Fatalf("записей poll.toggle: %d, ожидалось 2", n)
	}
}

func TestPollAPI_LastTickAndSchedulerHonorsPause(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{polling: pollingConfig()})
	id := f.addMachine(t, "11.100.0.10")
	s := f.startPoller(t)
	if got := f.do(t, call{method: "GET", path: "/v1/poll"}).json(t)["last_tick_at"]; got != nil {
		t.Fatalf("до первого тика last_tick_at = %v", got)
	}
	if r := f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":false}`, headers: write("panel:poll:p")}); r.status != 200 {
		t.Fatal(r.status)
	}
	if n := f.autoTick(t, s); n != 0 {
		t.Fatalf("автоопрос на паузе поставил %d опросов", n)
	}
	if f.ssh.server().Connections() != 0 || f.machine(t, id)["online"] != nil {
		t.Fatal("на паузе машину не должны были опрашивать")
	}
	if got := f.do(t, call{method: "GET", path: "/v1/poll"}).json(t)["last_tick_at"]; got == nil {
		t.Error("last_tick_at не обновился после тика на паузе")
	}
	f.do(t, call{method: "PUT", path: "/v1/poll", body: `{"enabled":true}`, headers: write("panel:poll:r")})
	if n := f.autoTick(t, s); n == 0 || f.machine(t, id)["online"] != true {
		t.Fatalf("после возобновления опрос не пошёл: %d", n)
	}
}
