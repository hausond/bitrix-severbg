package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const portActor = "admin.test"

func portHeaders() map[string]string { return map[string]string{"X-Actor": portActor} }

func (f *fixture) refreshPorts(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ports/refresh", headers: portHeaders()})
}

func (f *fixture) ports(t *testing.T, id, query string) map[string]any {
	t.Helper()
	path := "/v1/machines/" + id + "/ports"
	if query != "" {
		path += "?" + query
	}
	r := f.do(t, call{method: "GET", path: path})
	if r.status != 200 {
		t.Fatalf("ports: %d %s", r.status, r.body)
	}
	return r.json(t)
}

// portKeys — «proto/port» записей списка в порядке ответа.
func portKeys(m map[string]any) []string {
	var out []string
	items, _ := m["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		out = append(out, fmt.Sprintf("%v/%v", e["protocol"], e["port"]))
	}
	return out
}

func portRow(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	items, _ := m["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		if fmt.Sprintf("%v/%v", e["protocol"], e["port"]) == key {
			return e
		}
	}
	t.Fatalf("в списке нет %s: %v", key, portKeys(m))
	return nil
}

func TestPorts_NotPolledYet(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	got := f.ports(t, id, "")
	if got["collected_at"] != nil || got["count"] != float64(0) || got["truncated"] != false || got["error_code"] != nil {
		t.Errorf("до опроса: %v", got)
	}
	if items, ok := got["items"].([]any); !ok || len(items) != 0 {
		t.Errorf("items должен быть пустым списком: %v", got["items"])
	}
	if f.ssh.portsRuns.Load() != 0 {
		t.Error("чтение списка не должно ходить по SSH")
	}
}

func TestPorts_RefreshListFilterPaging(t *testing.T) {
	f := newFixture(t) // режим записи off: опрос — чтение, ему не мешает
	id := f.addMachine(t, "11.100.0.10")
	r := f.refreshPorts(t, id)
	if st := r.json(t); r.status != 200 || st["count"] != float64(7) || st["collected_at"] == nil || st["error_code"] != nil {
		t.Fatalf("опрос: %d %s", r.status, r.body)
	}
	all := f.ports(t, id, "")
	if got := strings.Join(portKeys(all), " "); got != "tcp/22 udp/123 tcp/135 tcp/445 tcp/3389 tcp/8080 tcp/9100" {
		t.Errorf("порядок: %q", got)
	}

	// Варианты закрытия считает сервис по защитному списку.
	rdp := portRow(t, all, "tcp/3389")
	if rdp["scope"] != "all" || rdp["process"] != "svchost" || rdp["close_blocked"] != nil {
		t.Errorf("RDP: %v", rdp)
	}
	opts, _ := rdp["close_options"].([]any)
	if len(opts) != 1 || opts[0].(map[string]any)["action"] != "stop_service" || opts[0].(map[string]any)["service_name"] != "TermService" {
		t.Errorf("варианты закрытия RDP: %v", rdp["close_options"])
	}
	smb := portRow(t, all, "tcp/445")
	if opts, _ := smb["close_options"].([]any); len(opts) != 1 || opts[0].(map[string]any)["service_name"] != "LanmanServer" {
		t.Errorf("SMB закрывается службой LanmanServer: %v", smb)
	}
	for _, key := range []string{"tcp/22", "tcp/135"} {
		row := portRow(t, all, key)
		if opts, _ := row["close_options"].([]any); len(opts) != 0 || row["close_blocked"] == nil || row["close_blocked"] == "" {
			t.Errorf("%s защищён: %v", key, row)
		}
	}
	if row := portRow(t, all, "tcp/8080"); row["scope"] != "loopback" {
		t.Errorf("8080: %v", row)
	} else if opts, _ := row["close_options"].([]any); len(opts) != 1 || opts[0].(map[string]any)["action"] != "stop_process" {
		t.Errorf("пользовательский процесс закрывается остановкой процесса: %v", row)
	}
	// В ответе нет PID, путей и ответственного.
	for _, banned := range []string{`"pid"`, "someone", "Выдуманов"} {
		if strings.Contains(fmt.Sprint(all), banned) {
			t.Errorf("в ответе лишнее %q", banned)
		}
	}

	for query, want := range map[string]string{
		"proto=udp":                    "udp/123",
		"proto=tcp&scope=loopback":     "tcp/8080",
		"scope=specific":               "",
		"q=" + url.QueryEscape("TERM"): "tcp/3389",
		"q=spool":                      "tcp/9100",
		"q=3389":                       "tcp/3389",
		"q=nothing-like-this":          "",
	} {
		if got := strings.Join(portKeys(f.ports(t, id, query)), " "); got != want {
			t.Errorf("%s: %q, ожидалось %q", query, got, want)
		}
	}

	var seen []string
	cursor := ""
	for range 10 {
		q := "limit=3"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		page := f.ports(t, id, q)
		seen = append(seen, portKeys(page)...)
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if strings.Join(seen, " ") != "tcp/22 udp/123 tcp/135 tcp/445 tcp/3389 tcp/8080 tcp/9100" {
		t.Errorf("обход страницами: %q", seen)
	}
}

func TestPorts_FailureKeepsOldList(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if r := f.refreshPorts(t, id); r.status != 200 {
		t.Fatalf("первый опрос: %d %s", r.status, r.body)
	}
	before := f.ports(t, id, "")

	f.ssh.setPortsOut(`{"items":[{"proto":"tcp"`)
	r := f.refreshPorts(t, id)
	if r.status != 200 || r.json(t)["error_code"] != domain.StatusErrBadOutput {
		t.Fatalf("битый вывод: %d %s", r.status, r.body)
	}
	after := f.ports(t, id, "")
	if strings.Join(portKeys(after), " ") != strings.Join(portKeys(before), " ") || after["collected_at"] != before["collected_at"] ||
		after["error_code"] != domain.StatusErrBadOutput {
		t.Errorf("старый снимок должен сохраниться:\nдо    %v\nпосле %v", before, after)
	}

	f.ssh.setPortsOut("")
	f.ssh.use(f.ssh.newServer(t, "example-other-password", nil))
	if r := f.refreshPorts(t, id); r.status != 200 || r.json(t)["error_code"] == nil {
		t.Fatalf("недоступная машина: %d %s", r.status, r.body)
	}
	if got := f.ports(t, id, ""); strings.Join(portKeys(got), " ") != strings.Join(portKeys(before), " ") {
		t.Errorf("список после отказа входа: %v", portKeys(got))
	}

	f.ssh.use(f.ssh.newServer(t, sshPassword, nil))
	f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key", headers: write("panel:m:" + id + ":forget:p1")})
	f.ssh.setPorts([]fxPort{{"tcp", "0.0.0.0", 8081, 1, "only", nil}})
	r = f.refreshPorts(t, id)
	if r.status != 200 || r.json(t)["error_code"] != nil || r.json(t)["count"] != float64(1) {
		t.Fatalf("удачный опрос: %d %s", r.status, r.body)
	}
	if got := f.ports(t, id, ""); strings.Join(portKeys(got), " ") != "tcp/8081" || got["error_code"] != nil {
		t.Errorf("список заменяется целиком: %v", got)
	}
}

func TestPorts_SearchAcrossMachines(t *testing.T) {
	f := newFixture(t)
	r := f.create(t, "panel:m:pa", `{"name":"PC-A","ip":"11.100.0.10","group":"Бухгалтерия","assignee":"Выдуманов Выдуман Выдуманович"}`)
	a, _ := r.json(t)["id"].(string)
	b := f.addMachine(t, "11.100.0.11")
	c := f.addMachine(t, "11.100.0.12") // не опрашивалась
	f.refreshPorts(t, a)
	f.ssh.setPorts([]fxPort{{"tcp", "127.0.0.1", 3389, 1, "tunnel", nil}, {"tcp", "0.0.0.0", 80, 2, "web", nil}})
	f.refreshPorts(t, b)

	res := f.do(t, call{method: "GET", path: "/v1/ports/search?port=3389"})
	if res.status != 200 {
		t.Fatalf("поиск: %d %s", res.status, res.body)
	}
	items := res.json(t)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("машин с портом: %d %s", len(items), res.body)
	}
	// Порядок — по имени машины: «PC-11.100.0.11» раньше «PC-A».
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["id"] != b || first["scope"] != "loopback" || second["id"] != a || second["group"] != "Бухгалтерия" || second["scope"] != "all" {
		t.Errorf("строки: %v", items)
	}
	if strings.Contains(string(res.body), "Выдуманов") || strings.Contains(string(res.body), c) {
		t.Error("ответственный и неопрошенные машины не должны попадать в ответ")
	}
	if udp := f.do(t, call{method: "GET", path: "/v1/ports/search?port=3389&proto=udp"}); len(udp.json(t)["items"].([]any)) != 0 {
		t.Errorf("udp/3389 не слушается: %s", udp.body)
	}
	if page := f.do(t, call{method: "GET", path: "/v1/ports/search?port=3389&limit=1"}).json(t); page["next_cursor"] == nil || len(page["items"].([]any)) != 1 {
		t.Errorf("страница: %v", page)
	}
	if none := f.do(t, call{method: "GET", path: "/v1/ports/search?port=9999"}); none.status != 200 || len(none.json(t)["items"].([]any)) != 0 {
		t.Errorf("пусто: %d %s", none.status, none.body)
	}
	if d := f.do(t, call{method: "DELETE", path: "/v1/machines/" + b, headers: write("panel:m:pa-del")}); d.status != 204 {
		t.Fatalf("удаление: %d %s", d.status, d.body)
	}
	if left := f.do(t, call{method: "GET", path: "/v1/ports/search?port=3389"}).json(t)["items"].([]any); len(left) != 1 {
		t.Errorf("после удаления машины: %v", left)
	}
}

func TestPorts_Validation(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	const unknown = "0192c3a4-5b6c-7d8e-9f00-112233445566"
	closeBody := `{"protocol":"tcp","port":3389,"expected_process":"svchost","action":"stop_service","service_name":"TermService"}`
	tests := []struct {
		name string
		c    call
		want int
	}{
		{"список: не UUID", call{method: "GET", path: "/v1/machines/zzz/ports"}, 400},
		{"список: нет машины", call{method: "GET", path: "/v1/machines/" + unknown + "/ports"}, 404},
		{"список: proto", call{method: "GET", path: "/v1/machines/" + id + "/ports?proto=icmp"}, 400},
		{"список: scope", call{method: "GET", path: "/v1/machines/" + id + "/ports?scope=world"}, 400},
		{"список: пустой q", call{method: "GET", path: "/v1/machines/" + id + "/ports?q="}, 400},
		{"список: плохой курсор", call{method: "GET", path: "/v1/machines/" + id + "/ports?cursor=abc"}, 400},
		{"список: limit 0", call{method: "GET", path: "/v1/machines/" + id + "/ports?limit=0"}, 400},
		{"опрос: нет машины", call{method: "POST", path: "/v1/machines/" + unknown + "/ports/refresh", headers: portHeaders()}, 404},
		{"опрос: без X-Actor", call{method: "POST", path: "/v1/machines/" + id + "/ports/refresh"}, 400},
		{"опрос всех: без X-Actor", call{method: "POST", path: "/v1/ports/refresh"}, 400},
		{"поиск: без port", call{method: "GET", path: "/v1/ports/search"}, 400},
		{"поиск: port 0", call{method: "GET", path: "/v1/ports/search?port=0"}, 400},
		{"поиск: port 70000", call{method: "GET", path: "/v1/ports/search?port=70000"}, 400},
		{"поиск: proto", call{method: "GET", path: "/v1/ports/search?port=80&proto=sctp"}, 400},
		{"брандмауэр: direction", call{method: "GET", path: "/v1/machines/" + id + "/firewall?direction=both"}, 400},
		{"брандмауэр: action", call{method: "GET", path: "/v1/machines/" + id + "/firewall?action=drop"}, 400},
		{"брандмауэр: нет машины", call{method: "GET", path: "/v1/machines/" + unknown + "/firewall"}, 404},
		{"брандмауэр: опрос без X-Actor", call{method: "POST", path: "/v1/machines/" + id + "/firewall/refresh"}, 400},
		{"закрытие: без ключа", call{method: "POST", path: "/v1/machines/" + id + "/ports/close", body: closeBody, headers: portHeaders()}, 400},
		{"закрытие: без тела", call{method: "POST", path: "/v1/machines/" + id + "/ports/close", headers: write("panel:pc:v1")}, 400},
		{"закрытие: порт 0", call{method: "POST", path: "/v1/machines/" + id + "/ports/close",
			body: `{"protocol":"tcp","port":0,"expected_process":"x","action":"stop_process"}`, headers: write("panel:pc:v2")}, 400},
		{"закрытие: служба с маской", call{method: "POST", path: "/v1/machines/" + id + "/ports/close",
			body: `{"protocol":"tcp","port":80,"expected_process":"x","action":"stop_service","service_name":"Term*"}`, headers: write("panel:pc:v3")}, 400},
		{"закрытие: процесс с кавычкой", call{method: "POST", path: "/v1/machines/" + id + "/ports/close",
			body: `{"protocol":"tcp","port":80,"expected_process":"a';calc","action":"stop_process"}`, headers: write("panel:pc:v4")}, 400},
		{"закрытие: лишнее действие", call{method: "POST", path: "/v1/machines/" + id + "/ports/close",
			body: `{"protocol":"tcp","port":80,"expected_process":"x","action":"restart"}`, headers: write("panel:pc:v5")}, 400},
		{"закрытие: нет машины", call{method: "POST", path: "/v1/machines/" + unknown + "/ports/close", body: closeBody, headers: write("panel:pc:v6")}, 404},
		{"запуск службы: имя с пробелом", call{method: "POST", path: "/v1/machines/" + id + "/services/start",
			body: `{"service_name":"a b"}`, headers: write("panel:ss:v1")}, 400},
		{"запуск службы: без ключа", call{method: "POST", path: "/v1/machines/" + id + "/services/start",
			body: `{"service_name":"Spooler"}`, headers: portHeaders()}, 400},
		{"список без токена", call{method: "GET", path: "/v1/machines/" + id + "/ports", auth: "none"}, 401},
		{"опрос без токена", call{method: "POST", path: "/v1/machines/" + id + "/ports/refresh", auth: "none", headers: portHeaders()}, 401},
		{"опрос всех без токена", call{method: "POST", path: "/v1/ports/refresh", auth: "none", headers: portHeaders()}, 401},
		{"поиск без токена", call{method: "GET", path: "/v1/ports/search?port=80", auth: "none"}, 401},
		{"брандмауэр без токена", call{method: "GET", path: "/v1/machines/" + id + "/firewall", auth: "none"}, 401},
		{"закрытие без токена", call{method: "POST", path: "/v1/machines/" + id + "/ports/close", body: closeBody, auth: "none", headers: write("panel:pc:v7")}, 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if r := f.do(t, tc.c); r.status != tc.want {
				t.Errorf("%d, ожидалось %d: %s", r.status, tc.want, r.body)
			}
		})
	}
	if f.ssh.portsRuns.Load()+f.ssh.fwRuns.Load()+f.ssh.closeRuns.Load()+f.ssh.startRuns.Load() != 0 {
		t.Error("отклонённые запросы не должны ходить по SSH")
	}
}

func TestPorts_NoWayToLogIn(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true, noKey: true})
	id := f.addMachine(t, "11.100.0.10")
	if r := f.refreshPorts(t, id); r.status != 409 || r.json(t)["code"] != "conflict" {
		t.Errorf("опрос без способа входа: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/ports/refresh", headers: portHeaders()}); r.status != 409 {
		t.Errorf("общий опрос без способа входа: %d %s", r.status, r.body)
	}
	fw := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/firewall/refresh", headers: portHeaders()})
	if fw.status != 409 {
		t.Errorf("опрос брандмауэра без способа входа: %d %s", fw.status, fw.body)
	}
}

func TestPorts_RefreshAll(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true, noKey: true})
	a := f.addMachinePw(t, "11.100.0.10", sshPassword)
	b := f.addMachinePw(t, "11.100.0.11", sshPassword)
	skipped := f.addMachine(t, "11.100.0.12") // пароля нет — пропускается с причиной
	ro := f.create(t, "panel:m:pro", fmt.Sprintf(`{"name":"RO","ip":"11.100.0.13","read_only":true,"%s":"%s"}`, pwName, sshPassword))
	roID, _ := ro.json(t)["id"].(string)

	gate := make(chan struct{})
	f.ssh.setPortsGate(gate)
	r := f.do(t, call{method: "POST", path: "/v1/ports/refresh", headers: portHeaders()})
	if r.status != 202 || r.json(t)["machines"] != float64(3) {
		t.Fatalf("запуск: %d %s", r.status, r.body)
	}
	// Пока опрос идёт, второй запуск отклоняется.
	if again := f.do(t, call{method: "POST", path: "/v1/ports/refresh", headers: portHeaders()}); again.status != 409 {
		t.Errorf("второй запуск: %d %s", again.status, again.body)
	}
	close(gate)
	f.sync(t)

	for _, id := range []string{a, b, roID} {
		if got := f.ports(t, id, ""); got["count"] != float64(7) || got["error_code"] != nil {
			t.Errorf("машина %s: %v", id, got)
		}
	}
	if got := f.ports(t, skipped, ""); got["error_code"] != "ssh_not_configured" || got["count"] != float64(0) {
		t.Errorf("пропущенная машина: %v", got)
	}
	eventually(t, "повторный запуск разрешён", func() bool {
		return f.do(t, call{method: "POST", path: "/v1/ports/refresh", headers: portHeaders()}).status == 202
	})
	f.sync(t)
}

// --- брандмауэр ---

func (f *fixture) firewall(t *testing.T, id, query string) map[string]any {
	t.Helper()
	path := "/v1/machines/" + id + "/firewall"
	if query != "" {
		path += "?" + query
	}
	r := f.do(t, call{method: "GET", path: path})
	if r.status != 200 {
		t.Fatalf("firewall: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func ruleNames(m map[string]any) string {
	var out []string
	items, _ := m["items"].([]any)
	for _, it := range items {
		out = append(out, fmt.Sprint(it.(map[string]any)["display_name"]))
	}
	return strings.Join(out, "|")
}

func TestFirewall_RefreshAndList(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if got := f.firewall(t, id, ""); got["collected_at"] != nil || got["count"] != float64(0) || len(got["items"].([]any)) != 0 || len(got["profiles"].([]any)) != 0 {
		t.Errorf("до опроса: %v", got)
	}
	if f.ssh.fwRuns.Load() != 0 {
		t.Error("чтение не должно ходить по SSH")
	}
	r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/firewall/refresh", headers: portHeaders()})
	if st := r.json(t); r.status != 200 || st["count"] != float64(2) || st["error_code"] != nil || st["collected_at"] == nil {
		t.Fatalf("опрос: %d %s", r.status, r.body)
	}
	got := f.firewall(t, id, "")
	profiles := got["profiles"].([]any)
	if len(profiles) != 3 || profiles[0].(map[string]any)["profile"] != "domain" || profiles[2].(map[string]any)["enabled"] != false ||
		profiles[0].(map[string]any)["default_inbound"] != "block" {
		t.Errorf("профили: %v", profiles)
	}
	if ruleNames(got) != "Block telnet|Удалённый рабочий стол" {
		t.Errorf("правила: %s", ruleNames(got))
	}
	rdp := got["items"].([]any)[1].(map[string]any)
	// Программа — только имя файла, без пути профиля пользователя.
	if rdp["program"] != "app.exe" || rdp["direction"] != "inbound" || rdp["action"] != "allow" || rdp["local_ports"] != "3389" || rdp["enabled"] != true {
		t.Errorf("правило: %v", rdp)
	}
	if strings.Contains(string(f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/firewall"}).body), "someone") {
		t.Error("путь программы не должен попадать в ответ")
	}
	for q, want := range map[string]string{
		"direction=outbound":              "Block telnet",
		"action=allow":                    "Удалённый рабочий стол",
		"enabled=false":                   "Block telnet",
		"enabled=true":                    "Удалённый рабочий стол",
		"q=" + url.QueryEscape("РАБОЧИЙ"): "Удалённый рабочий стол",
		"q=nothing":                       "",
	} {
		if got := ruleNames(f.firewall(t, id, q)); got != want {
			t.Errorf("%s: %q, ожидалось %q", q, got, want)
		}
	}
}

func TestFirewall_FailureKeepsOldSnapshot(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	refresh := func() reply {
		return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/firewall/refresh", headers: portHeaders()})
	}
	if r := refresh(); r.status != 200 {
		t.Fatalf("первый опрос: %d %s", r.status, r.body)
	}
	before := f.firewall(t, id, "")
	// Отказ скрипта (нет прав администратора): снимок остаётся, причина записана, текст ошибки не цитируется.
	f.ssh.mu.Lock()
	f.ssh.fwFail = true
	f.ssh.mu.Unlock()
	r := refresh()
	if r.status != 200 || r.json(t)["error_code"] != "script_failed" {
		t.Fatalf("отказ скрипта: %d %s", r.status, r.body)
	}
	after := f.firewall(t, id, "")
	if ruleNames(after) != ruleNames(before) || after["collected_at"] != before["collected_at"] || after["error_code"] != "script_failed" {
		t.Errorf("снимок должен сохраниться: %v", after)
	}
	f.ssh.mu.Lock()
	f.ssh.fwFail, f.ssh.fwOut = false, `{"profiles":[],"rules":[`
	f.ssh.mu.Unlock()
	if r := refresh(); r.json(t)["error_code"] != domain.StatusErrBadOutput {
		t.Errorf("битый вывод: %s", r.body)
	}
	acts := f.auditActions(t, id)
	var fw []string
	for _, a := range acts {
		if strings.HasPrefix(a, "machine.firewall_refresh/") {
			fw = append(fw, a)
		}
	}
	if len(fw) != 3 || !strings.HasPrefix(fw[0], "machine.firewall_refresh/ok/") || !strings.HasPrefix(fw[1], "machine.firewall_refresh/error/") {
		t.Fatalf("аудит: %v", acts)
	}
	if strings.Contains(strings.Join(fw, " "), "Access is denied") && !strings.Contains(strings.Join(fw, " "), "script_failed") {
		t.Errorf("аудит: %v", fw)
	}
}

// --- закрытие порта и запуск службы ---

func (f *fixture) closePort(t *testing.T, id, key, body string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ports/close", body: body, headers: write(key)})
}

const (
	closeRDP = `{"protocol":"tcp","port":3389,"expected_process":"svchost","action":"stop_service","service_name":"TermService"}`
	closeApp = `{"protocol":"tcp","port":8080,"expected_process":"myapp","action":"stop_process"}`
)

func TestClosePort_GuardDenies(t *testing.T) {
	for name, mode := range map[string]domain.WriteMode{"mode_off": domain.WriteOff, "read_only_machine": domain.WriteAll} {
		t.Run(name, func(t *testing.T) {
			f := newFixtureOpts(t, fixtureOpts{writeMode: mode})
			id := f.addMachine(t, "11.100.0.10")
			if mode == domain.WriteAll {
				f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, body: `{"read_only":true}`, headers: write("panel:m:" + id + ":ro:1")})
			}
			for _, r := range []reply{
				f.closePort(t, id, "panel:pc:"+id+":1", closeRDP),
				f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/services/start", body: `{"service_name":"Spooler"}`, headers: write("panel:ss:" + id + ":1")}),
			} {
				if r.status != 403 || r.json(t)["code"] != "forbidden_by_guard" {
					t.Fatalf("защита: %d %s", r.status, r.body)
				}
			}
			if f.ssh.server().Connections() != 0 {
				t.Error("при отказе защиты по SSH ходить нельзя")
			}
			acts := f.auditActions(t, id)
			if last := acts[len(acts)-1]; !strings.HasPrefix(last, "machine.service_start/denied/") {
				t.Errorf("в аудите должен быть отказ denied: %q", acts)
			}
		})
	}
}

func TestClosePort_ProtectedList(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	for i, body := range []string{
		`{"protocol":"tcp","port":22,"expected_process":"sshd","action":"stop_service","service_name":"sshd"}`,
		`{"protocol":"tcp","port":135,"expected_process":"svchost","action":"stop_service","service_name":"RpcSs"}`,
		`{"protocol":"tcp","port":135,"expected_process":"svchost","action":"stop_process"}`,
		`{"protocol":"tcp","port":445,"expected_process":"System","action":"stop_process"}`,
		`{"protocol":"tcp","port":80,"expected_process":"System","action":"stop_service","service_name":"W3SVC"}`,
		`{"protocol":"tcp","port":49664,"expected_process":"lsass","action":"stop_process"}`,
	} {
		r := f.closePort(t, id, fmt.Sprintf("panel:pc:%s:%d", id, i), body)
		if r.status != 403 || r.json(t)["code"] != "forbidden_by_guard" {
			t.Errorf("случай %d: %d %s", i, r.status, r.body)
		}
	}
	if sp := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/services/start", body: `{"service_name":"sshd"}`, headers: write("panel:ss:" + id)}); sp.status != 403 {
		t.Errorf("запуск службы из защитного списка: %d %s", sp.status, sp.body)
	}
	if f.ssh.closeRuns.Load() != 0 || f.ssh.startRuns.Load() != 0 || f.ssh.server().Connections() != 0 {
		t.Error("защитный список отказывает до обращения к машине")
	}
	acts := f.auditActions(t, id)
	denied := 0
	for _, a := range acts {
		if strings.HasPrefix(a, "machine.port_close/denied/защитный список") {
			denied++
		}
	}
	if denied != 6 {
		t.Errorf("отказы в аудите: %d (%v)", denied, acts)
	}
}

func TestClosePort_Success(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	f.refreshPorts(t, id)
	key := "panel:pc:" + id + ":rdp"

	r := f.closePort(t, id, key, closeRDP)
	res := r.json(t)
	if r.status != 200 || res["outcome"] != "closed" || res["port"] != float64(3389) || res["protocol"] != "tcp" ||
		res["action"] != "stop_service" || res["service_name"] != "TermService" || res["machine_id"] != id {
		t.Fatalf("закрытие: %d %s", r.status, r.body)
	}
	args := f.ssh.closeArgs
	if args["protocol"] != "tcp" || args["port"] != "3389" || args["expected_process"] != "svchost" || args["action"] != "stop_service" || args["service_name"] != "TermService" {
		t.Errorf("параметры скрипта: %v", args)
	}
	// Снимок обновлён: порта больше нет.
	if got := strings.Join(portKeys(f.ports(t, id, "")), " "); strings.Contains(got, "tcp/3389") {
		t.Errorf("порт остался в снимке: %s", got)
	}
	// Тот же ключ — тот же ответ, команда не запускается снова.
	runs := f.ssh.closeRuns.Load()
	again := f.closePort(t, id, key, closeRDP)
	if again.status != 200 || string(again.body) != string(r.body) || f.ssh.closeRuns.Load() != runs {
		t.Errorf("повтор: %d %s (запусков было %d, стало %d)", again.status, again.body, runs, f.ssh.closeRuns.Load())
	}
	// Тот же ключ с другим телом — конфликт.
	if other := f.closePort(t, id, key, closeApp); other.status != 422 && other.status != 409 {
		t.Errorf("ключ с другим телом: %d %s", other.status, other.body)
	}

	want := []string{"machine.create/ok/<nil>", "machine.ports_refresh/ok/опрос портов",
		"machine.port_close/ok/начато: tcp/3389 stop_service TermService", "machine.port_close/ok/порт закрыт: tcp/3389 stop_service TermService"}
	if got := f.auditActions(t, id); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("аудит:\n got %q\nwant %q", got, want)
	}
}

func TestClosePort_StopProcessAndStillOpen(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	f.ssh.setWrite("", "", true, false) // остановка «удалась», но порт остался
	r := f.closePort(t, id, "panel:pc:"+id+":app", closeApp)
	if r.status != 200 || r.json(t)["outcome"] != "still_open" {
		t.Fatalf("порт остался открытым: %d %s", r.status, r.body)
	}
	if f.ssh.closeArgs["action"] != "stop_process" || f.ssh.closeArgs["service_name"] != "" {
		t.Errorf("параметры: %v", f.ssh.closeArgs)
	}
	acts := f.auditActions(t, id)
	if last := acts[len(acts)-1]; !strings.HasPrefix(last, "machine.port_close/error/остановка выполнена, порт остался открытым") {
		t.Errorf("аудит: %q", acts)
	}
}

func TestClosePort_Refusals(t *testing.T) {
	for status, want := range map[string]int{
		"owner_changed": 409, "not_listening": 409, "has_service": 409, "not_found": 409, "protected": 403, "failed": 502,
	} {
		t.Run(status, func(t *testing.T) {
			f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
			id := f.addMachine(t, "11.100.0.10")
			f.ssh.setWrite(fmt.Sprintf(`{"status":%q,"detail":"x"}`, status), "", false, false)
			key := "panel:pc:" + id + ":" + status
			r := f.closePort(t, id, key, closeRDP)
			if r.status != want {
				t.Fatalf("%d, ожидалось %d: %s", r.status, want, r.body)
			}
			if strings.Contains(string(r.body), "TermService") || strings.Contains(string(r.body), "svchost") {
				t.Errorf("в ошибке имена процесса или службы: %s", r.body)
			}
			// Исход известен (ничего не остановлено): ключ освобождается, повтор выполняется заново.
			f.ssh.setWrite("", "", false, false)
			if retry := f.closePort(t, id, key, closeRDP); retry.status != 200 || retry.json(t)["outcome"] != "closed" {
				t.Errorf("повтор после отказа: %d %s", retry.status, retry.body)
			}
		})
	}
}

func TestClosePort_ScriptCrashAndNoAnswer(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	// Ответ скрипта не разобран при коде 0: остановка могла состояться — исход неизвестен.
	f.ssh.setWrite("not a json", "", false, false)
	r := f.closePort(t, id, "panel:pc:"+id+":noans", closeRDP)
	if r.status != 504 || r.json(t)["code"] != "outcome_unknown" {
		t.Fatalf("нет ответа: %d %s", r.status, r.body)
	}
	acts := f.auditActions(t, id)
	if last := acts[len(acts)-1]; !strings.HasPrefix(last, "machine.port_close/error/исход неизвестен") {
		t.Errorf("аудит: %q", acts)
	}
}

func TestClosePort_OutcomeUnknownIsNotRetriedBlindly(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	f.ssh.setWrite("", "", false, true) // обрыв после отправки команды
	key := "panel:pc:" + id + ":drop"
	r := f.closePort(t, id, key, closeRDP)
	if r.status != 504 || r.json(t)["code"] != "outcome_unknown" {
		t.Fatalf("обрыв после отправки: %d %s", r.status, r.body)
	}
	conns := f.ssh.server().Connections()
	f.ssh.setWrite("", "", false, false)
	again := f.closePort(t, id, key, closeRDP)
	if again.status != 504 || again.json(t)["code"] != "outcome_unknown" || f.ssh.server().Connections() != conns || f.ssh.closeRuns.Load() != 1 {
		t.Errorf("повтор с тем же ключом: %d %s", again.status, again.body)
	}
	// Осознанный повтор — новый ключ.
	if retry := f.closePort(t, id, key+"2", closeRDP); retry.status != 200 {
		t.Errorf("повтор с новым ключом: %d %s", retry.status, retry.body)
	}
}

func TestStartService(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	start := func(key, name string) reply {
		return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/services/start",
			body: fmt.Sprintf(`{"service_name":%q}`, name), headers: write(key)})
	}
	f.closePort(t, id, "panel:pc:"+id+":x", closeRDP) // порт закрыт — служба «остановлена»
	r := start("panel:ss:"+id+":1", "TermService")
	if res := r.json(t); r.status != 200 || res["state"] != "started" || res["service_name"] != "TermService" || res["machine_id"] != id {
		t.Fatalf("запуск: %d %s", r.status, r.body)
	}
	if f.ssh.startArgs["service_name"] != "TermService" || f.ssh.portsRuns.Load() == 0 {
		t.Errorf("параметры: %v", f.ssh.startArgs)
	}
	f.ssh.setWrite("", `{"status":"already_running"}`, false, false)
	if r := start("panel:ss:"+id+":2", "TermService"); r.json(t)["state"] != "already_running" {
		t.Errorf("уже запущена: %s", r.body)
	}
	f.ssh.setWrite("", `{"status":"not_found"}`, false, false)
	if r := start("panel:ss:"+id+":3", "NoSuchSvc"); r.status != 409 {
		t.Errorf("нет службы: %d %s", r.status, r.body)
	}
	f.ssh.setWrite("", "", false, true)
	if r := start("panel:ss:"+id+":4", "TermService"); r.status != 504 || r.json(t)["code"] != "outcome_unknown" {
		t.Errorf("обрыв: %d %s", r.status, r.body)
	}
	var started int
	for _, a := range f.auditActions(t, id) {
		if strings.HasPrefix(a, "machine.service_start/ok/служба запущена: TermService") {
			started++
		}
	}
	if started != 2 {
		t.Errorf("записей о запуске: %d", started)
	}
}

// Имена процессов, адреса и вывод скриптов — недоверенные данные: в журнал, аудит и метрики не идут
// (имя службы и порт при записи — идут, они прошли проверку формы).
func TestPorts_NoDataInLogsAuditMetrics(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	r := f.create(t, "panel:m:pdp", `{"name":"PC-01","ip":"11.100.0.10","assignee":"Выдуманов Выдуман Выдуманович"}`)
	id, _ := r.json(t)["id"].(string)
	f.ssh.setPorts([]fxPort{
		{"tcp", "10.55.66.77", 8080, 4242, "СекретныйПроцесс-маркер", []string{"Marker-Svc"}},
		{"tcp", "0.0.0.0", 3389, 4243, "svchost", []string{"TermService"}},
	})
	f.ssh.mu.Lock()
	f.ssh.fwOut = `{"profiles":[],"rules":[{"name":"{Z}","display_name":"Секретное-правило-маркер","direction":"Inbound","action":"Allow","enabled":true,` +
		`"profile":"Any","protocol":"TCP","local_ports":"1","remote_ports":"Any","program":"C:\\Users\\marker-user\\x.exe","group":""}]}`
	f.ssh.mu.Unlock()
	f.refreshPorts(t, id)
	f.do(t, call{method: "POST", path: "/v1/ports/refresh", headers: portHeaders()})
	f.sync(t)
	f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/firewall/refresh", headers: portHeaders()})
	f.closePort(t, id, "panel:pc:"+id+":pd", closeRDP)
	// Битый вывод с теми же значениями: сообщение об ошибке не должно цитировать вывод.
	f.ssh.setPortsOut(`{"items":[{"proto":"tcp","address":"10.55.66.77","process":"СекретныйПроцесс-маркер"`)
	f.refreshPorts(t, id)
	f.ports(t, id, "q="+url.QueryEscape("секретный"))
	f.do(t, call{method: "GET", path: "/v1/ports/search?port=8080"})

	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	metricsText := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	logs := f.logs.String()
	if audit.status != 200 || !strings.Contains(string(metricsText.body), "ports_listening") {
		t.Fatalf("аудит/метрики: %d %d", audit.status, metricsText.status)
	}
	for name, text := range map[string]string{"журнал": logs, "аудит": string(audit.body), "метрики": string(metricsText.body)} {
		for _, secret := range []string{"СекретныйПроцесс", "Marker-Svc", "Секретное-правило", "marker-user", "10.55.66.77", "Выдуманов",
			"11.100.0.10", sshPassword, testBearer} {
			if strings.Contains(text, secret) {
				t.Errorf("в %s есть %q", name, secret[:min(len(secret), 4)]+"…")
			}
		}
	}
	if !strings.Contains(logs, `"actor":"admin.test"`) {
		t.Error("в журнале нет имени администратора")
	}
}
