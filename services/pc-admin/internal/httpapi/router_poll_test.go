package httpapi

import (
	"context"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routerpoll"
)

// fakePoller — подменённый планировщик: состояние хранится в памяти.
type fakePoller struct {
	mu     sync.Mutex
	status routerpoll.Status
}

func newFakePoller(state string) *fakePoller {
	return &fakePoller{status: routerpoll.Status{State: state, EnvEnabled: true, RuntimeEnabled: state != domain.PollerOff,
		Config: config.RouterPoll{Interval: 15 * time.Minute, SectionsInterval: 6 * time.Hour, ConfigInterval: 24 * time.Hour,
			MaxBackoff: 2 * time.Hour, BreakerWindow: 10 * time.Minute, BreakerThreshold: 3}}}
}

func (p *fakePoller) Status(context.Context) (routerpoll.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, nil
}

func (p *fakePoller) Enable() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := !p.status.RuntimeEnabled
	p.status.RuntimeEnabled = true
	if p.status.State == domain.PollerOff {
		p.status.State = domain.PollerRunning
	}
	return changed
}

func (p *fakePoller) Disable() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := p.status.RuntimeEnabled
	p.status.RuntimeEnabled = false
	if p.status.State == domain.PollerRunning {
		p.status.State = domain.PollerOff
	}
	return changed
}

func (p *fakePoller) Resume(_ context.Context, _ domain.AuditRecord) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status.State != domain.PollerHalted {
		return false, nil
	}
	p.status.State, p.status.HaltedReason, p.status.HaltedAt = domain.PollerRunning, "", nil
	return true, nil
}

func (f *fixture) patchRouter(t *testing.T, id string, body map[string]any) reply {
	t.Helper()
	return f.do(t, call{method: "PATCH", path: "/v1/routers/" + id, body: jsonOf(t, body), headers: write(rkey("update"))})
}

func (f *fixture) pollBatch(t *testing.T, enable bool, body map[string]any) reply {
	t.Helper()
	path := "/v1/routers/poll/disable"
	if enable {
		path = "/v1/routers/poll/enable"
	}
	return f.do(t, call{method: "POST", path: path, body: jsonOf(t, body), headers: write(rkey("pollbatch"))})
}

var evOutcome = domain.RouterCheckOutcome{OK: true, Authenticated: true, Fingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	Identity: "router-example", ROSVersion: "7.14"}

func evClient(i int, at time.Time) domain.RouterClient {
	return domain.RouterClient{MAC: fmt.Sprintf("AA:BB:CC:00:10:%02X", i), LeaseAddress: fmt.Sprintf("192.0.2.%d", i), ARPAddress: fmt.Sprintf("192.0.2.%d", i),
		Hostname: "название-example", DHCPHostname: "=host-example", LeaseComment: "@comment-example", DHCPStatus: "bound", Interface: "ether3",
		Sources: []string{"dhcp", "arp"}, Active: true, FirstSeenAt: at, LastCollectedAt: at, Present: true}
}

func (f *fixture) savePoll(t *testing.T, id string, at time.Time, macs ...int) {
	t.Helper()
	snap := &domain.RouterSnapshot{}
	for _, i := range macs {
		snap.Clients = append(snap.Clients, evClient(i, at))
	}
	run := domain.CollectRun{Result: domain.CollectOK, StartedAt: at, FinishedAt: at}
	save := domain.RouterCollectSave{Outcome: evOutcome, Run: run, Snapshot: snap, Poll: &domain.PollSave{NextDue: at.Add(15 * time.Minute)}}
	rec := domain.AuditRecord{Actor: "scheduler", Caller: "pc-admin", RequestID: "req-example", Action: domain.ActionRouterPoll, Result: domain.ResultOK}
	if _, _, err := f.st.SaveRouterCollect(context.Background(), id, save, at, rec); err != nil {
		t.Fatal(err)
	}
}

// seedEvents включает опрос роутера и создаёт события: три «новых устройства».
func (f *fixture) seedEvents(t *testing.T, id string) {
	t.Helper()
	if r := f.patchRouter(t, id, map[string]any{"poll_enabled": true}); r.status != 200 {
		t.Fatalf("включение опроса: %d %s", r.status, r.body)
	}
	at := time.Now().UTC().Add(-time.Hour)
	f.savePoll(t, id, at, 1)
	f.savePoll(t, id, at.Add(15*time.Minute), 1, 2, 3, 4)
}

func TestRouterPollEnableViaPatchAndAudit(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.230", rtGoodPW)
	if got := f.rget(t, id); got["poll_enabled"] != true || got["next_due_at"] != nil || got["last_polled_at"] != nil || got["poll_error_code"] != nil {
		t.Fatalf("по умолчанию опрос включён (как у опроса шага 10.18c): %v", got)
	}
	r := f.patchRouter(t, id, map[string]any{"poll_enabled": false})
	if r.status != 200 || r.json(t)["poll_enabled"] != false {
		t.Fatalf("выключение: %d %s", r.status, r.body)
	}
	if r = f.patchRouter(t, id, map[string]any{"poll_enabled": true}); r.status != 200 || r.json(t)["poll_enabled"] != true {
		t.Fatalf("включение: %d %s", r.status, r.body)
	}
	f.patchRouter(t, id, map[string]any{"poll_enabled": false})
	// Правка только переключателя — отдельные действия аудита; правка названия вместе с ним — обычное изменение.
	f.patchRouter(t, id, map[string]any{"poll_enabled": true, "name": "Другое название example"})
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=20"}))
	for _, want := range []string{"router_poll_enable:ok", "router_poll_disable:ok", "router_update:ok"} {
		if !strings.Contains(acts, want) {
			t.Fatalf("аудит %q: нет %s", acts, want)
		}
	}
	// Пустая правка по-прежнему отклоняется.
	wantProblem(t, f.patchRouter(t, id, map[string]any{}), 400, "validation_failed")
}

func TestRouterPollEnableWithoutPasswordIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.231", "")
	wantProblem(t, f.patchRouter(t, id, map[string]any{"poll_enabled": true}), 409, "router_no_password")
	// Роутер без пароля не опрашивается, пока пароля нет: планировщик его пропускает. Выключить можно в любом случае.
	if r := f.patchRouter(t, id, map[string]any{"poll_enabled": false}); r.status != 200 {
		t.Fatalf("выключение: %d %s", r.status, r.body)
	}
	wantProblem(t, f.patchRouter(t, "00000000-0000-4000-8000-000000000000", map[string]any{"poll_enabled": true}), 404, "router_not_found")
}

func TestRoutersPollBatchToggle(t *testing.T) {
	f := newFixture(t)
	a := f.rcreate(t, "198.51.100.232", rtGoodPW)
	b := f.rcreate(t, "198.51.100.233", rtGoodPW)
	noPw := f.rcreate(t, "198.51.100.234", "")
	wantProblem(t, f.pollBatch(t, true, map[string]any{"ids": []string{a}}), 400, "validation_failed")
	wantProblem(t, f.pollBatch(t, true, map[string]any{"ids": []string{a}, "confirm": false}), 400, "validation_failed")
	wantProblem(t, f.pollBatch(t, true, map[string]any{"ids": []string{}, "confirm": true}), 400, "validation_failed")
	wantProblem(t, f.pollBatch(t, true, map[string]any{"ids": []string{a, a}, "confirm": true}), 400, "validation_failed")
	// По умолчанию опрос включён: сначала выключаем.
	if r := f.pollBatch(t, false, map[string]any{"ids": []string{a, b}}); r.status != 200 {
		t.Fatalf("выключение пачкой: %d %s", r.status, r.body)
	}
	r := f.pollBatch(t, true, map[string]any{"ids": []string{a, b, noPw}, "confirm": true})
	if m := r.json(t); r.status != 200 || m["changed"] != float64(2) || m["skipped_no_password"] != float64(1) || m["unchanged"] != float64(0) {
		t.Fatalf("включение пачкой: %d %s", r.status, r.body)
	}
	if f.rget(t, a)["poll_enabled"] != true || f.rget(t, noPw)["poll_enabled"] != true {
		t.Fatal("состояние опроса после пачки")
	}
	// Выключение подтверждения не требует.
	r = f.pollBatch(t, false, map[string]any{"ids": []string{a, b}})
	if m := r.json(t); r.status != 200 || m["changed"] != float64(2) {
		t.Fatalf("выключение пачкой: %d %s", r.status, r.body)
	}
	wantProblem(t, f.pollBatch(t, false, map[string]any{"ids": []string{"00000000-0000-4000-8000-000000000000"}}), 404, "router_not_found")
	// Больше предела пачки.
	ids := make([]string, 0, domain.MaxRouterBatch+1)
	for i := 0; i <= domain.MaxRouterBatch; i++ {
		ids = append(ids, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	wantProblem(t, f.pollBatch(t, true, map[string]any{"ids": ids, "confirm": true}), 400, "validation_failed")
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}))
	if !strings.Contains(acts, "router_poll_enable:ok") || !strings.Contains(acts, "router_poll_disable:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestRoutersPollerEndpoints(t *testing.T) {
	// Планировщик не подключён: состояние off, команды не падают, resume отвечает 501.
	f := newFixture(t)
	r := f.do(t, call{method: "GET", path: "/v1/routers/poller"})
	if m := r.json(t); r.status != 200 || m["status"] != "off" {
		t.Fatalf("без планировщика: %d %s", r.status, r.body)
	}
	if r = f.do(t, call{method: "POST", path: "/v1/routers/poller/resume", headers: write(rkey("resume"))}); r.status != 501 {
		t.Fatalf("resume без планировщика: %d %s", r.status, r.body)
	}

	p := newFakePoller(domain.PollerRunning)
	f = newFixtureOpts(t, fixtureOpts{routerPoller: p})
	r = f.do(t, call{method: "GET", path: "/v1/routers/poller"})
	m := r.json(t)
	if r.status != 200 || m["status"] != "running" || m["env_enabled"] != true || m["light_interval_seconds"] != float64(900) ||
		m["sections_interval_seconds"] != float64(21600) || m["config_interval_seconds"] != float64(86400) ||
		m["max_backoff_seconds"] != float64(7200) || m["breaker_threshold"] != float64(3) || m["breaker_window_seconds"] != float64(600) ||
		m["halted_reason"] != nil || m["halted_at"] != nil {
		t.Fatalf("состояние: %d %s", r.status, r.body)
	}
	post := func(action string) reply {
		return f.do(t, call{method: "POST", path: "/v1/routers/poller/" + action, headers: write(rkey("poller-" + action))})
	}
	if r = post("disable"); r.json(t)["status"] != "off" || r.json(t)["runtime_enabled"] != false {
		t.Fatalf("disable: %d %s", r.status, r.body)
	}
	if r = post("enable"); r.json(t)["status"] != "running" {
		t.Fatalf("enable: %d %s", r.status, r.body)
	}
	wantProblem(t, post("resume"), 409, "poller_not_halted")

	// Остановка предохранителем: enable не снимает, resume снимает.
	p.mu.Lock()
	now := time.Now().UTC()
	p.status.State, p.status.HaltedReason, p.status.HaltedAt = domain.PollerHalted, domain.HaltAuthBreaker, &now
	p.mu.Unlock()
	r = f.do(t, call{method: "GET", path: "/v1/routers/poller"})
	if m = r.json(t); m["status"] != "halted" || m["halted_reason"] != domain.HaltAuthBreaker || m["halted_at"] == nil {
		t.Fatalf("остановлен: %s", r.body)
	}
	wantProblem(t, post("enable"), 409, "poller_halted")
	if r = post("resume"); r.status != 200 || r.json(t)["status"] != "running" {
		t.Fatalf("resume: %d %s", r.status, r.body)
	}
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}))
	for _, want := range []string{"router_poller_enable:ok", "router_poller_disable:ok"} {
		if !strings.Contains(acts, want) {
			t.Fatalf("аудит %q: нет %s", acts, want)
		}
	}
	// Без Idempotency-Key и X-Actor команды отклоняются.
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers/poller/disable"}), 400, "validation_failed")
	// Повтор с тем же ключом — тот же ответ, команда не выполняется второй раз.
	key := rkey("poller-replay")
	h := write(key)
	first := f.do(t, call{method: "POST", path: "/v1/routers/poller/disable", headers: h})
	p.Enable()
	second := f.do(t, call{method: "POST", path: "/v1/routers/poller/disable", headers: h})
	if first.status != 200 || second.status != 200 || string(first.body) != string(second.body) {
		t.Fatalf("повтор: %d %s / %d %s", first.status, first.body, second.status, second.body)
	}
	if st, _ := p.Status(context.Background()); !st.RuntimeEnabled {
		t.Fatal("повтор не должен выполнять команду заново")
	}
}

func TestRoutersSummary(t *testing.T) {
	p := newFakePoller(domain.PollerRunning)
	f := newFixtureOpts(t, fixtureOpts{routerPoller: p})
	a := f.rcreate(t, "198.51.100.240", rtGoodPW)
	f.rcreate(t, "198.51.100.241", rtGoodPW)
	f.rcreate(t, "198.51.100.242", "")
	f.seedEvents(t, a)
	if r := f.pollBatch(t, false, map[string]any{"ids": []string{a}}); r.status != 200 {
		t.Fatalf("выключение опроса: %d %s", r.status, r.body)
	}
	r := f.do(t, call{method: "GET", path: "/v1/routers/summary"})
	m := r.json(t)
	routers, _ := m["routers"].(map[string]any)
	open, _ := m["open_events"].(map[string]any)
	unacked, _ := m["unacked_events"].(map[string]any)
	if r.status != 200 || routers["total"] != float64(3) || routers["no_password"] != float64(1) || routers["not_polled"] != float64(1) ||
		open["info"] != float64(3) || unacked["info"] != float64(3) || open["critical"] != float64(0) {
		t.Fatalf("сводка: %d %s", r.status, r.body)
	}
	if poller, _ := m["poller"].(map[string]any); poller["status"] != "running" {
		t.Fatalf("планировщик в сводке: %v", m["poller"])
	}
}

func TestRouterEventsListFiltersCursorAndAck(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.250", rtGoodPW)
	f.seedEvents(t, id)
	r := f.do(t, call{method: "GET", path: "/v1/router-events?limit=2"})
	page := items(t, r)
	cursor, _ := r.json(t)["next_cursor"].(string)
	if len(page) != 2 || cursor == "" {
		t.Fatalf("первая страница: %s", r.body)
	}
	ev := page[0]
	if ev["kind"] != "device_appeared" || ev["severity"] != "info" || ev["router_id"] != id || ev["router_name"] != rtName ||
		ev["open"] != true || ev["ack_at"] != nil || ev["ack_by"] != nil || ev["mac"] == nil || ev["ip"] == nil || ev["interface"] != "ether3" {
		t.Fatalf("событие: %v", ev)
	}
	// Имени хоста, комментария и подобных полей в событии нет.
	for _, k := range []string{"hostname", "comment", "dhcp_hostname", "lease_comment"} {
		if _, ok := ev[k]; ok {
			t.Fatalf("в событии не должно быть поля %s", k)
		}
	}
	rest := items(t, f.do(t, call{method: "GET", path: "/v1/router-events?limit=2&cursor=" + cursor}))
	if len(rest) != 1 || rest[0]["id"] == page[0]["id"] || rest[0]["id"] == page[1]["id"] {
		t.Fatalf("вторая страница: %v", rest)
	}
	// Фильтры.
	for q, want := range map[string]int{
		"kind=device_appeared": 3, "kind=router_config_changed": 0, "severity=critical": 0, "open=true": 3, "open=false": 0,
		"acked=false": 3, "acked=true": 0, "router_id=" + id: 3, "router_id=00000000-0000-4000-8000-000000000000": 0,
		"from=" + time.Now().UTC().Add(time.Hour).Format(time.RFC3339): 0,
	} {
		if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/router-events?" + q}))); n != want {
			t.Errorf("%s: %d, ожидалось %d", q, n, want)
		}
	}
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-events?kind=nope"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-events?severity=fatal"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-events?cursor=zzz"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-events?limit=0"}), 400, "validation_failed")

	// Подтверждение одного.
	evID := strconv.FormatFloat(page[0]["id"].(float64), 'f', 0, 64)
	ack := f.do(t, call{method: "POST", path: "/v1/router-events/" + evID + "/ack", headers: write(rkey("ack"))})
	if m := ack.json(t); ack.status != 200 || m["open"] != false || m["ack_by"] != "admin.test" || m["ack_at"] == nil {
		t.Fatalf("подтверждение: %d %s", ack.status, ack.body)
	}
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/router-events/999999/ack", headers: write(rkey("ack"))}), 404, "router_event_not_found")
	// Пачка: одно уже подтверждено, одно неизвестное — пропускаются.
	ids := []any{page[0]["id"], page[1]["id"], rest[0]["id"], 999999}
	r = f.do(t, call{method: "POST", path: "/v1/router-events/ack", body: jsonOf(t, map[string]any{"ids": ids}), headers: write(rkey("ackb"))})
	if m := r.json(t); r.status != 200 || m["acked"] != float64(2) || m["skipped"] != float64(2) {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/router-events?open=true"}))); n != 0 {
		t.Fatalf("после подтверждения открытых нет: %d", n)
	}
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/router-events/ack", body: jsonOf(t, map[string]any{"ids": []int{}}), headers: write(rkey("ackb"))}), 400, "validation_failed")
	tooMany := make([]int, domain.MaxEventAckBatch+1)
	for i := range tooMany {
		tooMany[i] = i + 1
	}
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/router-events/ack", body: jsonOf(t, map[string]any{"ids": tooMany}), headers: write(rkey("ackb"))}), 400, "validation_failed")
	acts := auditActions(t, f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}))
	if !strings.Contains(acts, "router_event_ack:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestRouterClientsPresentFilter(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.251", rtGoodPW)
	at := time.Now().UTC().Add(-2 * time.Hour)
	f.savePoll(t, id, at, 1, 2)
	f.savePoll(t, id, at.Add(30*time.Minute), 1) // 2 пропало
	count := func(path string) int { return len(items(t, f.do(t, call{method: "GET", path: path}))) }
	base := "/v1/routers/" + id + "/clients"
	if n := count(base); n != 1 {
		t.Fatalf("по умолчанию только присутствующие: %d", n)
	}
	if n := count(base + "?present=false"); n != 1 {
		t.Fatalf("present=false: %d", n)
	}
	if n := count(base + "?present=any"); n != 2 {
		t.Fatalf("present=any: %d", n)
	}
	gone := items(t, f.do(t, call{method: "GET", path: base + "?present=false"}))[0]
	if gone["present"] != false || gone["gone_at"] == nil {
		t.Fatalf("пропавшее устройство: %v", gone)
	}
	here := items(t, f.do(t, call{method: "GET", path: base}))[0]
	if here["present"] != true || here["gone_at"] != nil {
		t.Fatalf("присутствующее устройство: %v", here)
	}
	if n := count("/v1/router-clients?q=" + "AA:BB:CC:00:10&present=any"); n != 2 {
		t.Fatalf("сквозной поиск present=any: %d", n)
	}
	if n := count("/v1/router-clients?q=" + "AA:BB:CC:00:10"); n != 1 {
		t.Fatalf("сквозной поиск по умолчанию: %d", n)
	}
	wantProblem(t, f.do(t, call{method: "GET", path: base + "?present=maybe"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=AA:BB:CC:00&present=maybe"}), 400, "validation_failed")
}

// ---- Выгрузки CSV ----

// ex — запрос выгрузки: выгрузки пишутся в аудит от имени администратора, поэтому X-Actor обязателен.
func ex(path string) call {
	return call{method: "GET", path: path, headers: map[string]string{"X-Actor": "admin.test"}}
}

func csvRows(t *testing.T, r reply) [][]string {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("статус %d: %s", r.status, r.body)
	}
	if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("Content-Type: %q", ct)
	}
	if cd := r.header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment; filename=\"") || !strings.HasSuffix(cd, ".csv\"") {
		t.Fatalf("Content-Disposition: %q", cd)
	}
	body := string(r.body)
	if !strings.HasPrefix(body, "\xEF\xBB\xBF") {
		t.Fatal("нет BOM")
	}
	if !strings.Contains(body, "\r\n") {
		t.Fatal("строки должны заканчиваться CRLF")
	}
	cr := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\xEF\xBB\xBF")))
	cr.Comma = ';'
	rows, err := cr.ReadAll()
	if err != nil {
		t.Fatalf("разбор CSV: %v\n%s", err, body)
	}
	return rows
}

func TestExportClientsCSV(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.252", rtGoodPW)
	f.seedEvents(t, id)
	rows := csvRows(t, f.do(t, ex("/v1/router-clients/export.csv")))
	if len(rows) != 5 { // заголовок + 4 устройства
		t.Fatalf("строк: %d", len(rows))
	}
	head := strings.Join(rows[0], "|")
	if strings.Contains(head, "Имя хоста") || strings.Contains(head, "Комментарий") || !strings.HasPrefix(head, "Объект|MAC|IP") {
		t.Fatalf("по умолчанию без имён: %s", head)
	}
	raw := f.do(t, ex("/v1/router-clients/export.csv"))
	for _, secret := range []string{"host-example", "comment-example", "название-example"} {
		if strings.Contains(string(raw.body), secret) {
			t.Fatalf("имя хоста или комментарий попали в выгрузку без запроса: %s", secret)
		}
	}
	// С необязательными колонками; значения, похожие на формулы, получают префикс.
	rows = csvRows(t, f.do(t, ex("/v1/router-clients/export.csv?include_hostname=true&include_comment=true")))
	head = strings.Join(rows[0], "|")
	if !strings.HasSuffix(head, "Имя хоста|Комментарий") {
		t.Fatalf("заголовок: %s", head)
	}
	last := rows[1]
	if last[len(last)-2] != "'=host-example" || last[len(last)-1] != "'@comment-example" {
		t.Fatalf("защита от формул: %q", last)
	}
	// Один роутер: без колонки объекта.
	rows = csvRows(t, f.do(t, ex("/v1/routers/"+id+"/clients/export.csv?present=any")))
	if rows[0][0] != "MAC" || len(rows) != 5 {
		t.Fatalf("выгрузка одного роутера: %v", rows[0])
	}
	wantProblem(t, f.do(t, ex("/v1/router-clients/export.csv?present=maybe")), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-clients/export.csv", auth: "none"}), 401, "unauthorized")
	// Аудит: вид, число строк, признаки колонок — без значений.
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=50"})
	if !strings.Contains(string(audit.body), "router_export") || !strings.Contains(string(audit.body), "kind=clients; rows=4; hostname=true; comment=true") {
		t.Fatalf("аудит выгрузки: %s", audit.body)
	}
	for _, secret := range []string{"host-example", "comment-example", "AA:BB:CC"} {
		if strings.Contains(string(audit.body), secret) {
			t.Fatalf("в аудите выгрузки значения: %s", secret)
		}
	}
}

func TestExportEventsAndRoutersCSV(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.253", rtGoodPW)
	f.seedEvents(t, id)
	rows := csvRows(t, f.do(t, ex("/v1/router-events/export.csv?kind=device_appeared")))
	if len(rows) != 4 || rows[0][0] != "Время" || rows[1][2] != "device_appeared" || rows[1][3] != "info" {
		t.Fatalf("выгрузка событий: %v", rows)
	}
	if got := len(csvRows(t, f.do(t, ex("/v1/router-events/export.csv?severity=critical")))); got != 1 {
		t.Fatalf("фильтр совпадает со списком: %d", got)
	}
	wantProblem(t, f.do(t, ex("/v1/router-events/export.csv?kind=nope")), 400, "validation_failed")

	rows = csvRows(t, f.do(t, ex("/v1/routers/export.csv")))
	if len(rows) != 2 || rows[0][0] != "Объект" || rows[1][0] != rtName || rows[1][4] != "да" {
		t.Fatalf("выгрузка роутеров: %v", rows)
	}
	for _, c := range rows[1] {
		if strings.Contains(c, "198.51.100.253") || strings.Contains(c, rtUser) || strings.Contains(c, rtGoodPW) {
			t.Fatalf("в выгрузке роутеров адрес, логин или пароль: %q", c)
		}
	}
	if got := len(csvRows(t, f.do(t, ex("/v1/routers/export.csv?state=ok")))); got != 2 {
		t.Fatalf("фильтр по состоянию ok: %d", got)
	}
	if got := len(csvRows(t, f.do(t, ex("/v1/routers/export.csv?state=paused")))); got != 1 {
		t.Fatalf("фильтр по состоянию paused: %d", got)
	}
	wantProblem(t, f.do(t, ex("/v1/routers/export.csv?state=weird")), 400, "validation_failed")
}

func TestExportCSVNeutralizesFormulasInNames(t *testing.T) {
	f := newFixture(t)
	if r := f.do(t, call{method: "POST", path: "/v1/routers", headers: write(rkey("create")),
		body: jsonOf(t, map[string]any{"name": "=SUM(1;1) объект", "host": "198.51.100.254", "username": rtUser, "password": rtGoodPW})}); r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	rows := csvRows(t, f.do(t, ex("/v1/routers/export.csv")))
	if rows[1][0] != "'=SUM(1;1) объект" {
		t.Fatalf("название объекта: %q", rows[1][0])
	}
}

func TestExportTooLargeIsRefusedBeforeStreaming(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{exportMaxRows: 2})
	id := f.rcreate(t, "198.51.100.249", rtGoodPW)
	f.seedEvents(t, id) // 4 устройства, 3 события
	for _, path := range []string{"/v1/router-clients/export.csv", "/v1/routers/" + id + "/clients/export.csv", "/v1/router-events/export.csv"} {
		r := f.do(t, ex(path))
		wantProblem(t, r, 422, "export_too_large")
		if strings.HasPrefix(r.header.Get("Content-Type"), "text/csv") || strings.Contains(string(r.body), "\xEF\xBB\xBF") {
			t.Fatalf("%s: файл не должен отдаваться", path)
		}
	}
	// Отказ — не выгрузка: в аудите записи router_export нет.
	if audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=50"}); strings.Contains(string(audit.body), "router_export") {
		t.Fatalf("в аудите выгрузка, которой не было: %s", audit.body)
	}
	// Сузив выборку, выгрузку получить можно.
	if got := len(csvRows(t, f.do(t, ex("/v1/router-clients/export.csv?q=AA:BB:CC:00:10:01")))); got != 2 {
		t.Fatalf("суженная выборка: %d", got)
	}
}

func TestExportStreamsManyPages(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.248", rtGoodPW)
	at := time.Now().UTC().Add(-time.Hour)
	macs := make([]int, 0, 1300)
	for i := 1; i <= 1300; i++ {
		macs = append(macs, i%250+1)
	}
	snap := &domain.RouterSnapshot{}
	seen := map[string]bool{}
	for i := 1; i <= 1300; i++ {
		c := evClient(i%200, at)
		c.MAC = fmt.Sprintf("AA:BB:CC:%02X:%02X:%02X", i>>16&0xff, i>>8&0xff, i&0xff)
		if seen[c.MAC] {
			continue
		}
		seen[c.MAC] = true
		snap.Clients = append(snap.Clients, c)
	}
	save := domain.RouterCollectSave{Outcome: evOutcome, Run: domain.CollectRun{Result: domain.CollectOK, StartedAt: at, FinishedAt: at}, Snapshot: snap}
	rec := domain.AuditRecord{Actor: "tester", Caller: "test", RequestID: "req-example", Action: domain.ActionRouterCollect, Result: domain.ResultOK}
	if _, _, err := f.st.SaveRouterCollect(context.Background(), id, save, at, rec); err != nil {
		t.Fatal(err)
	}
	rows := csvRows(t, f.do(t, ex("/v1/router-clients/export.csv")))
	if len(rows) != 1301 {
		t.Fatalf("строк: %d (несколько страниц по %d)", len(rows), csvPageSize)
	}
	dup := map[string]bool{}
	for _, r := range rows[1:] {
		if dup[r[1]] {
			t.Fatalf("устройство выгружено дважды: %s", r[1])
		}
		dup[r[1]] = true
	}
}

func TestCSVCellNeutralization(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "обычное": "обычное", "=1+1": "'=1+1", "+7": "'+7", "-1": "'-1", "@a": "'@a", "\tx": "'\tx", "\rx": "'\rx",
		"a=b": "a=b", "12": "12",
	} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, ожидалось %q", in, got, want)
		}
	}
}
