package httpapi

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

func (f *fixture) rcollect(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/collect", headers: write(rkey("collect"))})
}

func (f *fixture) rcollectBatch(t *testing.T, ids ...string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/collect", body: jsonOf(t, map[string]any{"ids": ids}), headers: write(rkey("cbatch"))})
}

func (f *fixture) waitCollectBatch(t *testing.T) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r := f.do(t, call{method: "GET", path: "/v1/routers/collect"})
		if r.status != 200 {
			t.Fatalf("состояние пачки сбора: %d %s", r.status, r.body)
		}
		if m := r.json(t); m["running"] == false {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("пачка сбора не завершилась")
	return nil
}

func items(t *testing.T, r reply) []map[string]any {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("статус %d: %s", r.status, r.body)
	}
	var out []map[string]any
	for _, it := range r.json(t)["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestRoutersCollect_OKAndLists(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.200", rtGoodPW)
	r := f.rcollect(t, id)
	if r.status != 200 {
		t.Fatalf("сбор: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["result"] != "ok" || m["snapshot_replaced"] != true || m["state"] != "ok" || m["clients"] != float64(3) || m["active_clients"] != float64(1) ||
		m["neighbors"] != float64(1) || m["parse_skipped"] != float64(0) || m["truncated"] != false || m["error_code"] != nil ||
		m["identity"] != "router-example-1" || m["fingerprint"] != f.rt.server().HostKeyFingerprint() {
		t.Fatalf("ответ: %s", r.body)
	}
	if srcs := m["sources"].([]any); len(srcs) != 4 || srcs[0].(map[string]any)["source"] != "dhcp" ||
		srcs[0].(map[string]any)["status"] != "ok" || srcs[0].(map[string]any)["records"] != float64(3) {
		t.Fatalf("источники: %v", m["sources"])
	}
	// Ровно три команды сведений и четыре источника сбора, один сеанс, одна парольная попытка.
	want := strings.Join(append([]string{"/system identity print", "/system resource print", "/system routerboard print"}, collectCommands()...), "|")
	if got := strings.Join(f.rt.commands(), "|"); got != want {
		t.Fatalf("команды: %q", got)
	}
	if f.rt.server().Connections() != 1 {
		t.Fatalf("соединений %d", f.rt.server().Connections())
	}
	// Запись в аудите, без данных устройств.
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=20"})
	if acts := auditActions(t, audit); !strings.Contains(acts, "router_collect:ok") || !strings.Contains(acts, "router_host_key_pinned:ok") {
		t.Fatalf("аудит: %s", acts)
	}

	// Роутер в списке: размеры снимка и итог последнего сбора.
	got := f.rget(t, id)
	if got["clients_count"] != float64(3) || got["active_clients_count"] != float64(1) || got["neighbors_count"] != float64(1) ||
		got["collect_result"] != "ok" || got["last_collected_at"] == nil {
		t.Fatalf("роутер: %v", got)
	}
	// Последний прогон.
	st := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/collect-status"}).json(t)
	if st["result"] != "ok" || st["snapshot_at"] == nil || st["clients"] != float64(3) || len(st["sources"].([]any)) != 4 || st["router_id"] != id {
		t.Fatalf("статус: %v", st)
	}

	// Устройства: по возрастанию MAC, собственные интерфейсы скрыты, поля по контракту.
	list := items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients"}))
	if len(list) != 3 || list[0]["mac"] != "AA:BB:CC:00:00:01" || list[0]["active"] != true || list[0]["hostname"] != "ivanov-kv15" ||
		list[0]["arp_address"] != "192.0.2.10" || list[0]["interface"] != "ether3" || list[0]["vid"] != float64(20) ||
		list[1]["hostname"] != "phone example" || list[1]["active"] != false || list[0]["is_router_interface"] != false ||
		strings.Join(toStrings(list[0]["sources"]), ",") != "dhcp,arp,bridge" {
		t.Fatalf("устройства: %v", list)
	}
	all := items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?include_router_interfaces=true"}))
	if len(all) != 4 {
		t.Fatalf("с собственными интерфейсами: %d", len(all))
	}
	// Фильтры и поиск.
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?active=true"}))); n != 1 {
		t.Fatalf("active=true: %d", n)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?source=arp"}))); n != 1 {
		t.Fatalf("source=arp: %d", n)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?interface=ether3"}))); n != 1 {
		t.Fatalf("interface: %d", n)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?q=" + url.QueryEscape("PHONE ex")}))); n != 1 {
		t.Fatalf("поиск по имени: %d", n)
	}
	// Страницы.
	p1 := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?limit=2"}).json(t)
	if len(p1["items"].([]any)) != 2 || p1["next_cursor"] == nil {
		t.Fatalf("страница 1: %v", p1)
	}
	p2 := items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?limit=2&cursor=" + url.QueryEscape(p1["next_cursor"].(string))}))
	if len(p2) != 1 || p2[0]["mac"] != "AA:BB:CC:00:00:03" {
		t.Fatalf("страница 2: %v", p2)
	}
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?cursor=мусор"}), 400, "validation_failed")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?source=wifi"}), 400, "validation_failed")

	// Соседи.
	nb := items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/neighbors"}))
	if len(nb) != 1 || nb[0]["identity"] != "switch-example" || nb[0]["board"] != "CRS326" || nb[0]["version"] != "7.14 (stable)" {
		t.Fatalf("соседи: %v", nb)
	}

	// Сквозной поиск.
	hits := items(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=bb:cc:00:00:01"}))
	if len(hits) != 1 || hits[0]["router_id"] != id || hits[0]["router_name"] != rtName || hits[0]["mac"] != "AA:BB:CC:00:00:01" {
		t.Fatalf("поиск: %v", hits)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=192.0.2.1"}))); n != 3 {
		t.Fatalf("поиск по началу IP: %d", n)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=ivanov&active=true"}))); n != 1 {
		t.Fatalf("поиск по имени: %d", n)
	}
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=ivanov&active=false"}))); n != 0 {
		t.Fatalf("активность: %d", n)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestRoutersCollect_SearchValidation(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.201", rtGoodPW)
	for _, q := range []string{"ab", "12", "x", url.QueryEscape("a b")[:2]} {
		wantProblem(t, f.do(t, call{method: "GET", path: "/v1/router-clients?q=" + q}), 422, "validation_failed")
		wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients?q=" + q}), 422, "validation_failed")
	}
	// Значение строки поиска в тексте ошибки не повторяется.
	r := f.do(t, call{method: "GET", path: "/v1/router-clients?q=zz"})
	if strings.Contains(string(r.body), "zz") {
		t.Fatalf("значение запроса в ответе: %s", r.body)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/router-clients"}); r.status != 400 {
		t.Fatalf("без q: %d %s", r.status, r.body)
	}
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/01900000-0000-7000-8000-000000000001/clients"}), 404, "router_not_found")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/01900000-0000-7000-8000-000000000001/neighbors"}), 404, "router_not_found")
	wantProblem(t, f.do(t, call{method: "GET", path: "/v1/routers/01900000-0000-7000-8000-000000000001/collect-status"}), 404, "router_not_found")
	// Сборов не было: пустой список и пустой статус, не ошибка.
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients"}))); n != 0 {
		t.Fatalf("без снимка: %d", n)
	}
	st := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/collect-status"}).json(t)
	if st["result"] != nil || st["snapshot_at"] != nil || st["clients"] != float64(0) || len(st["sources"].([]any)) != 0 {
		t.Fatalf("статус без сборов: %v", st)
	}
}

func TestRoutersCollect_Guards(t *testing.T) {
	f := newFixture(t)
	// Без пароля к роутеру не подключаются.
	noPw := f.rcreate(t, "198.51.100.202", "")
	wantProblem(t, f.rcollect(t, noPw), 409, "router_no_password")
	// Неверный пароль: пауза, и дальше — без подключений.
	bad := f.rcreate(t, "198.51.100.203", rtOtherPW)
	r := f.rcollect(t, bad)
	if r.status != 200 || r.json(t)["result"] != "failed" || r.json(t)["error_code"] != "auth_failed" || r.json(t)["state"] != "paused" {
		t.Fatalf("неверный пароль: %d %s", r.status, r.body)
	}
	conns := f.rt.server().Connections()
	f.rt.advance(24 * time.Hour)
	wantProblem(t, f.rcollect(t, bad), 409, "router_paused")
	wantProblem(t, f.rcheck(t, bad), 409, "router_paused")
	if f.rt.server().Connections() != conns {
		t.Fatal("после паузы подключались")
	}
	// Интервал общий с проверкой связи.
	good := f.rcreate(t, "198.51.100.204", rtGoodPW)
	if r := f.rcheck(t, good); r.status != 200 {
		t.Fatalf("проверка: %s", r.body)
	}
	too := f.rcollect(t, good)
	wantProblem(t, too, 429, "too_soon")
	if secs, err := strconv.Atoi(too.header.Get("Retry-After")); err != nil || secs < 1 || secs > 60 {
		t.Fatalf("Retry-After = %q", too.header.Get("Retry-After"))
	}
	f.rt.advance(61 * time.Second)
	if r := f.rcollect(t, good); r.status != 200 || r.json(t)["result"] != "ok" {
		t.Fatalf("после интервала: %d %s", r.status, r.body)
	}
	wantProblem(t, f.rcheck(t, good), 429, "too_soon")
	wantProblem(t, f.do(t, call{method: "POST", path: "/v1/routers/01900000-0000-7000-8000-000000000001/collect", headers: write(rkey("collect"))}), 404, "router_not_found")
}

func TestRoutersCollect_IdempotentReplay(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.205", rtGoodPW)
	key := rkey("collect")
	first := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/collect", headers: write(key)})
	second := f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/collect", headers: write(key)})
	if first.status != 200 || second.status != 200 || string(first.body) != string(second.body) {
		t.Fatalf("повтор: %d/%d", first.status, second.status)
	}
	if f.rt.server().Connections() != 1 {
		t.Fatalf("повтор с тем же ключом снова подключался: %d", f.rt.server().Connections())
	}
}

// Источник упал по таймауту: итог partial, прежний снимок цел.
func TestRoutersCollect_PartialKeepsSnapshot(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.206", rtGoodPW)
	if r := f.rcollect(t, id); r.status != 200 || r.json(t)["result"] != "ok" {
		t.Fatalf("первый сбор: %s", r.body)
	}
	f.rt.advance(2 * time.Minute)
	f.rt.setOutput(collectCommands()[3], sshxtest.Reply{Hang: true})
	f.rt.setOutput(collectCommands()[0], sshxtest.Reply{Stdout: []byte("0 address=192.0.2.77 mac-address=AA:BB:CC:00:00:77 status=bound\n")})
	r := f.rcollect(t, id)
	if r.status != 200 {
		t.Fatalf("сбор: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["result"] != "partial" || m["snapshot_replaced"] != false || m["clients"] != float64(3) {
		t.Fatalf("итог: %s", r.body)
	}
	var neighbor map[string]any
	for _, s := range m["sources"].([]any) {
		if s.(map[string]any)["source"] == "neighbor" {
			neighbor = s.(map[string]any)
		}
	}
	if neighbor["status"] != "failed" || neighbor["error_code"] != "timeout" {
		t.Fatalf("источник neighbor: %v", neighbor)
	}
	for _, c := range items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients"})) {
		if c["mac"] == "AA:BB:CC:00:00:77" {
			t.Fatal("в базу попал неполный снимок")
		}
	}
	if got := f.rget(t, id); got["collect_result"] != "partial" || got["clients_count"] != float64(3) {
		t.Fatalf("роутер: %v", got)
	}
}

func TestRoutersCollect_CommandNotSupportedIsUnavailable(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.207", rtGoodPW)
	for _, c := range routeros.SourceCommands[3].Cmds {
		f.rt.setOutput(c, sshxtest.Reply{Stderr: []byte("bad command name neighbor"), Exit: 1})
	}
	r := f.rcollect(t, id)
	m := r.json(t)
	if r.status != 200 || m["result"] != "ok" || m["snapshot_replaced"] != true {
		t.Fatalf("итог: %d %s", r.status, r.body)
	}
	last := m["sources"].([]any)[3].(map[string]any)
	if last["source"] != "neighbor" || last["status"] != "unavailable" || last["error_code"] != nil {
		t.Fatalf("источник neighbor: %v", last)
	}
}

func TestRoutersCollect_Batch(t *testing.T) {
	f := newFixture(t)
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = f.rcreate(t, "198.51.100."+strconv.Itoa(210+i), rtOtherPW)
	}
	r := f.rcollectBatch(t, ids...)
	if r.status != 202 || r.json(t)["accepted"] != float64(4) {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	st := f.waitCollectBatch(t)
	if st["kind"] != "collect" || st["stopped_reason"] != "auth_failed_twice" || st["checked"] != float64(2) || st["failed"] != float64(2) || st["skipped"] != float64(2) {
		t.Fatalf("итог: %v", st)
	}
	if am := f.rt.server().AuthMethods(); len(am) != 2 {
		t.Fatalf("парольных попыток %d, ожидалось 2", len(am))
	}
	// Состояние пачки проверок не затронуто сбором.
	if chk := f.do(t, call{method: "GET", path: "/v1/routers/check"}).json(t); chk["total"] != float64(0) || chk["kind"] != "check" {
		t.Fatalf("пачка проверок: %v", chk)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=100"})
	if acts := auditActions(t, audit); !strings.Contains(acts, "router_collect_bulk:ok") {
		t.Fatalf("аудит: %s", acts)
	}
}

func TestRoutersCollect_BatchValidationAndConflict(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.220", rtGoodPW)
	wantProblem(t, f.rcollectBatch(t), 400, "validation_failed")
	wantProblem(t, f.rcollectBatch(t, id, id), 400, "validation_failed")
	wantProblem(t, f.rcollectBatch(t, id, "01900000-0000-7000-8000-000000000001"), 404, "router_not_found")
	if f.rt.server().Connections() != 0 {
		t.Fatal("пачка с неизвестным id подключалась")
	}
	// Идёт пачка сбора — любая вторая пачка отклоняется.
	f.rt.setOutput("/system resource print", sshxtest.Reply{Hang: true})
	if r := f.rcollectBatch(t, id); r.status != 202 {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	wantProblem(t, f.rcollectBatch(t, id), 409, "batch_in_progress")
	wantProblem(t, f.rbatch(t, id), 409, "batch_in_progress")
	if st := f.do(t, call{method: "GET", path: "/v1/routers/collect"}).json(t); st["running"] != true || st["kind"] != "collect" {
		t.Fatalf("состояние: %v", st)
	}
	f.waitCollectBatch(t)
}

func TestRoutersCollect_Disabled(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noRouters: true})
	id := f.rcreate(t, "198.51.100.230", rtGoodPW)
	wantProblem(t, f.rcollect(t, id), 501, "not_implemented")
	wantProblem(t, f.rcollectBatch(t, id), 501, "not_implemented")
	// Чтение снимков работает всегда (данных просто нет).
	if n := len(items(t, f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/clients"}))); n != 0 {
		t.Fatalf("устройств %d", n)
	}
}

// Данные устройств — только в ответах со списками устройств: в аудите, журнале, метриках, ответах о сборе, статусе и
// списке роутеров ни MAC, ни адресов, ни имён хостов нет.
func TestRoutersCollect_NoDeviceDataLeaks(t *testing.T) {
	f := newFixture(t)
	good := f.rcreate(t, "198.51.100.240", rtGoodPW)
	var bodies []string
	keep := func(r reply) reply { bodies = append(bodies, string(r.body)); return r }
	keep(f.rcollect(t, good))
	keep(f.do(t, call{method: "GET", path: "/v1/routers/" + good + "/collect-status"}))
	keep(f.do(t, call{method: "GET", path: "/v1/routers?limit=100"}))
	keep(f.do(t, call{method: "GET", path: "/v1/routers/" + good}))
	keep(f.rcollectBatch(t, good))
	f.waitCollectBatch(t)
	keep(f.do(t, call{method: "GET", path: "/v1/routers/collect"}))
	keep(f.do(t, call{method: "GET", path: "/v1/audit?limit=500"}))
	keep(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}))
	text := f.logs.String() + strings.Join(bodies, "|")
	for _, leak := range []string{"AA:BB:CC", "192.0.2.", "ivanov-kv15", "phone example", "switch-example", rtGoodPW, "198.51.100.240", rtName, rtUser} {
		// Название объекта и адрес роутера допустимы только в ответах реестра роутеров (список и карточка).
		if leak == rtName || leak == "198.51.100.240" || leak == rtUser {
			continue
		}
		if strings.Contains(text, leak) {
			i := strings.Index(text, leak)
			lo, hi := max(0, i-80), min(len(text), i+80)
			t.Errorf("в ответах, журнале, метриках или аудите есть %q: …%s…", leak, text[lo:hi])
		}
	}
	// Метрика сбора есть, и в ней только итоги и коды.
	metricsText := string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body)
	if !strings.Contains(metricsText, `pc_admin_router_collects_total{result="ok"}`) {
		t.Errorf("нет метрики сбора с роутеров")
	}
	// Журнал и аудит без названия, адреса и логина роутера.
	var quiet strings.Builder
	quiet.WriteString(f.logs.String())
	quiet.WriteString(string(f.do(t, call{method: "GET", path: "/v1/audit?limit=500"}).body))
	quiet.WriteString(metricsText)
	for _, secret := range []string{rtName, "198.51.100.240", rtUser} {
		if strings.Contains(quiet.String(), secret) {
			t.Errorf("в журнале, аудите или метриках есть %q", secret)
		}
	}
}
