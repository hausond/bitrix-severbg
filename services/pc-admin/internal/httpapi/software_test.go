package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const swActor = "admin.test"

func swHeaders() map[string]string { return map[string]string{"X-Actor": swActor} }

func (f *fixture) refreshSoftware(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/software/refresh", headers: swHeaders()})
}

func (f *fixture) software(t *testing.T, id, query string) map[string]any {
	t.Helper()
	path := "/v1/machines/" + id + "/software"
	if query != "" {
		path += "?" + query
	}
	r := f.do(t, call{method: "GET", path: path})
	if r.status != 200 {
		t.Fatalf("software: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func itemNames(m map[string]any) []string {
	var out []string
	items, _ := m["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		out = append(out, fmt.Sprint(e["name"]))
	}
	return out
}

func TestSoftware_NotPolledYet(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	got := f.software(t, id, "")
	if got["collected_at"] != nil || got["count"] != float64(0) || got["truncated"] != false || got["error_code"] != nil {
		t.Errorf("до опроса: %v", got)
	}
	if items, ok := got["items"].([]any); !ok || len(items) != 0 {
		t.Errorf("items должен быть пустым списком: %v", got["items"])
	}
	if f.ssh.swRuns.Load() != 0 {
		t.Error("чтение списка не должно ходить по SSH")
	}
}

func TestSoftware_RefreshListFilterPaging(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")

	r := f.refreshSoftware(t, id)
	st := r.json(t)
	if r.status != 200 || st["count"] != float64(3) || st["collected_at"] == nil || st["error_code"] != nil || st["truncated"] != false {
		t.Fatalf("опрос: %d %s", r.status, r.body)
	}
	all := f.software(t, id, "")
	if got := strings.Join(itemNames(all), "|"); got != "100% Free_Tool|Example Office|Пример Архиватор" {
		t.Errorf("порядок: %q", got)
	}
	if all["count"] != float64(3) || all["next_cursor"] != nil {
		t.Errorf("сводка: %v", all)
	}
	first := all["items"].([]any)[1].(map[string]any)
	if first["version"] != "16.0.1" || first["publisher"] != "Example Corp" || first["install_date"] != "2026-03-04" || first["arch"] != float64(64) {
		t.Errorf("поля записи: %v", first)
	}

	// Поиск без учёта регистра, в том числе кириллицы; «%» и «_» — обычные символы.
	for q, want := range map[string]string{
		"OFFICE":                  "Example Office",
		url.QueryEscape("ПРИМЕР"): "Пример Архиватор",
		url.QueryEscape("%"):      "100% Free_Tool",
		url.QueryEscape("ex_m"):   "", // при LIKE «_» совпало бы с «a» в «Example»
		url.QueryEscape("o%f"):    "", // при LIKE «%» совпало бы с любой подстрокой
		url.QueryEscape("_"):      "100% Free_Tool",
		"nothing-like-this":       "",
	} {
		got := strings.Join(itemNames(f.software(t, id, "q="+q)), "|")
		if got != want {
			t.Errorf("q=%s: %q, ожидалось %q", q, got, want)
		}
	}

	// Страницы: по одной записи, курсор ведёт дальше, последняя страница без курсора.
	var seen []string
	cursor := ""
	for range 5 {
		q := "limit=1"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		page := f.software(t, id, q)
		seen = append(seen, itemNames(page)...)
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if strings.Join(seen, "|") != "100% Free_Tool|Example Office|Пример Архиватор" {
		t.Errorf("обход страницами: %q", seen)
	}
}

func TestSoftware_FailureKeepsOldList(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if r := f.refreshSoftware(t, id); r.status != 200 {
		t.Fatalf("первый опрос: %d %s", r.status, r.body)
	}
	before := f.software(t, id, "")

	// Битый вывод скрипта: запрос не ошибочный, прежний список остаётся, причина записана.
	f.ssh.setSoftware(`{"items":[{"name":"Broken"`, nil)
	r := f.refreshSoftware(t, id)
	if r.status != 200 || r.json(t)["error_code"] != domain.StatusErrBadOutput {
		t.Fatalf("битый вывод: %d %s", r.status, r.body)
	}
	after := f.software(t, id, "")
	if strings.Join(itemNames(after), "|") != strings.Join(itemNames(before), "|") ||
		after["collected_at"] != before["collected_at"] || after["count"] != before["count"] || after["error_code"] != domain.StatusErrBadOutput {
		t.Errorf("старый список должен сохраниться:\nдо    %v\nпосле %v", before, after)
	}

	// Машина недоступна: то же самое.
	f.ssh.setSoftware("", nil)
	f.ssh.use(f.ssh.newServer(t, "example-other-password", nil))
	r = f.refreshSoftware(t, id)
	if r.status != 200 || r.json(t)["error_code"] == nil {
		t.Fatalf("недоступная машина: %d %s", r.status, r.body)
	}
	if got := f.software(t, id, ""); strings.Join(itemNames(got), "|") != strings.Join(itemNames(before), "|") {
		t.Errorf("список после отказа входа: %v", got)
	}

	// Удачный опрос снимает причину и заменяет список целиком.
	f.ssh.use(f.ssh.newServer(t, sshPassword, nil))
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key", headers: write("panel:m:" + id + ":forget:1")}); r.status != 200 && r.status != 204 {
		t.Fatalf("сброс отпечатка: %d %s", r.status, r.body)
	}
	f.ssh.setSoftware(`{"items":[{"name":"Only One","version":"1","arch":64}]}`, nil)
	r = f.refreshSoftware(t, id)
	if r.status != 200 || r.json(t)["error_code"] != nil || r.json(t)["count"] != float64(1) {
		t.Fatalf("удачный опрос: %d %s", r.status, r.body)
	}
	if got := f.software(t, id, ""); strings.Join(itemNames(got), "|") != "Only One" || got["error_code"] != nil {
		t.Errorf("список заменяется целиком: %v", got)
	}
}

func TestSoftware_Truncated(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := range 6000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"P%04d","version":"1","arch":64}`, i)
	}
	b.WriteString(`]}`)
	f.ssh.setSoftware(b.String(), nil)
	r := f.refreshSoftware(t, id)
	st := r.json(t)
	if r.status != 200 || st["truncated"] != true || st["count"] != float64(domain.MaxSoftwareItems) {
		t.Fatalf("обрезка: %d %s", r.status, r.body)
	}
	if got := f.software(t, id, "limit=1"); got["truncated"] != true || got["count"] != float64(domain.MaxSoftwareItems) {
		t.Errorf("состояние в списке: %v", got)
	}
}

func TestSoftware_SearchAndMachines(t *testing.T) {
	f := newFixture(t)
	r := f.create(t, "panel:m:sw1", `{"name":"PC-A","ip":"11.100.0.10","group":"Бухгалтерия","assignee":"Выдуманов Выдуман Выдуманович"}`)
	if r.status != 201 {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	a, _ := r.json(t)["id"].(string)
	b := f.addMachine(t, "11.100.0.11")
	c := f.addMachine(t, "11.100.0.12") // не опрашивалась

	f.ssh.setSoftware(`{"items":[{"name":"Example Office","version":"16.0.1","arch":64},{"name":"Example Office","version":"15.0","arch":32},`+
		`{"name":"Only A","version":"1","arch":64}]}`, nil)
	f.refreshSoftware(t, a)
	f.ssh.setSoftware(`{"items":[{"name":"example office","version":"16.0.1","arch":64},{"name":"Example Office","version":"16.0.1","arch":64}]}`, nil)
	f.refreshSoftware(t, b)

	res := f.do(t, call{method: "GET", path: "/v1/software?q=" + url.QueryEscape("OFFICE")})
	if res.status != 200 {
		t.Fatalf("поиск: %d %s", res.status, res.body)
	}
	items := res.json(t)["items"].([]any)
	// «Example Office» и «example office» — разные названия реестра: группируются по точному имени.
	if len(items) != 2 {
		t.Fatalf("групп: %d %s", len(items), res.body)
	}
	g := items[0].(map[string]any)
	if g["name"] != "Example Office" || g["machines"] != float64(2) {
		t.Errorf("группа: %v", g)
	}
	versions := g["versions"].([]any)
	if len(versions) != 2 || versions[0].(map[string]any)["version"] != "15.0" || versions[0].(map[string]any)["machines"] != float64(1) ||
		versions[1].(map[string]any)["version"] != "16.0.1" || versions[1].(map[string]any)["machines"] != float64(2) {
		t.Errorf("версии: %v", versions)
	}
	if everything := f.do(t, call{method: "GET", path: "/v1/software"}).json(t)["items"].([]any); len(everything) != 3 {
		t.Errorf("без фильтра ожидалось 3 названия: %v", everything)
	}
	if got := f.do(t, call{method: "GET", path: "/v1/software?limit=1"}).json(t); got["next_cursor"] == nil || len(got["items"].([]any)) != 1 {
		t.Errorf("страница поиска: %v", got)
	}

	// Машины с программой.
	m := f.do(t, call{method: "GET", path: "/v1/software/machines?name=" + url.QueryEscape("Example Office")})
	rows := m.json(t)["items"].([]any)
	if m.status != 200 || len(rows) != 3 { // A: две версии, B: одна
		t.Fatalf("машины: %d %s", m.status, m.body)
	}
	// Порядок — по имени машины: «PC-11.100.0.11» раньше «PC-A».
	if rows[0].(map[string]any)["id"] != b {
		t.Errorf("порядок строк: %v", rows)
	}
	var first map[string]any
	for _, row := range rows {
		if e := row.(map[string]any); e["id"] == a {
			first = e
			break
		}
	}
	if first == nil || first["name"] != "PC-A" || first["ip"] != "11.100.0.10" || first["group"] != "Бухгалтерия" {
		t.Errorf("строка машины A: %v", first)
	}
	only := f.do(t, call{method: "GET", path: "/v1/software/machines?name=" + url.QueryEscape("Example Office") + "&version=15.0"})
	if rows := only.json(t)["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != a {
		t.Errorf("с версией: %s", only.body)
	}
	if strings.Contains(string(m.body), "Выдуманов") || strings.Contains(string(res.body), "Выдуманов") {
		t.Error("ответственный за машину не должен попадать в ответы по ПО")
	}
	if strings.Contains(string(m.body), c) {
		t.Error("неопрошенная машина в выдаче")
	}
	empty := f.do(t, call{method: "GET", path: "/v1/software/machines?name=Nope"})
	if rows, ok := empty.json(t)["items"].([]any); empty.status != 200 || !ok || len(rows) != 0 {
		t.Errorf("неизвестная программа: %d %s", empty.status, empty.body)
	}

	// Удаление машины убирает её программы.
	if d := f.do(t, call{method: "DELETE", path: "/v1/machines/" + b, headers: write("panel:m:sw-del")}); d.status != 204 {
		t.Fatalf("удаление: %d %s", d.status, d.body)
	}
	if g := f.do(t, call{method: "GET", path: "/v1/software?q=office"}).json(t)["items"].([]any); len(g) != 1 ||
		g[0].(map[string]any)["machines"] != float64(1) {
		t.Errorf("после удаления машины: %v", g)
	}
}

func TestSoftware_Validation(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	const unknown = "0192c3a4-5b6c-7d8e-9f00-112233445566"
	tests := []struct {
		name string
		c    call
		want int
	}{
		{"список: не UUID", call{method: "GET", path: "/v1/machines/zzz/software"}, 400},
		{"список: нет машины", call{method: "GET", path: "/v1/machines/" + unknown + "/software"}, 404},
		{"список: пустой q", call{method: "GET", path: "/v1/machines/" + id + "/software?q="}, 400},
		{"список: длинный q", call{method: "GET", path: "/v1/machines/" + id + "/software?q=" + strings.Repeat("a", 201)}, 400},
		{"список: плохой курсор", call{method: "GET", path: "/v1/machines/" + id + "/software?cursor=abc"}, 400},
		{"список: limit 0", call{method: "GET", path: "/v1/machines/" + id + "/software?limit=0"}, 400},
		{"опрос: нет машины", call{method: "POST", path: "/v1/machines/" + unknown + "/software/refresh", headers: swHeaders()}, 404},
		{"опрос: не UUID", call{method: "POST", path: "/v1/machines/zzz/software/refresh", headers: swHeaders()}, 400},
		{"опрос: без X-Actor", call{method: "POST", path: "/v1/machines/" + id + "/software/refresh"}, 400},
		{"опрос всех: без X-Actor", call{method: "POST", path: "/v1/software/refresh"}, 400},
		{"поиск: пустой q", call{method: "GET", path: "/v1/software?q=%20"}, 400},
		{"поиск: плохой курсор", call{method: "GET", path: "/v1/software?cursor=-3"}, 400},
		{"машины: без name", call{method: "GET", path: "/v1/software/machines"}, 400},
		{"машины: пустой name", call{method: "GET", path: "/v1/software/machines?name="}, 400},
		{"список без токена", call{method: "GET", path: "/v1/machines/" + id + "/software", auth: "none"}, 401},
		{"опрос без токена", call{method: "POST", path: "/v1/machines/" + id + "/software/refresh", auth: "none", headers: swHeaders()}, 401},
		{"опрос всех без токена", call{method: "POST", path: "/v1/software/refresh", auth: "none", headers: swHeaders()}, 401},
		{"поиск без токена", call{method: "GET", path: "/v1/software", auth: "none"}, 401},
		{"машины без токена", call{method: "GET", path: "/v1/software/machines?name=x", auth: "none"}, 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if r := f.do(t, tc.c); r.status != tc.want {
				t.Errorf("%d, ожидалось %d: %s", r.status, tc.want, r.body)
			}
		})
	}
	if f.ssh.swRuns.Load() != 0 {
		t.Error("отклонённые запросы не должны ходить по SSH")
	}
}

func TestSoftware_NoWayToLogIn(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true, noKey: true})
	id := f.addMachine(t, "11.100.0.10")
	if r := f.refreshSoftware(t, id); r.status != 409 || r.json(t)["code"] != "conflict" {
		t.Errorf("опрос без способа входа: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/software/refresh", headers: swHeaders()}); r.status != 409 {
		t.Errorf("общий опрос без способа входа: %d %s", r.status, r.body)
	}
}

func TestSoftware_RefreshAll(t *testing.T) {
	// Служебного входа нет: пропускается машина без своего пароля.
	f := newFixtureOpts(t, fixtureOpts{noPassword: true, noKey: true})
	withPw := f.addMachinePw(t, "11.100.0.10", sshPassword)
	withPw2 := f.addMachinePw(t, "11.100.0.11", sshPassword)
	ro := f.create(t, "panel:m:ro", fmt.Sprintf(`{"name":"RO","ip":"11.100.0.12","read_only":true,"%s":"%s"}`, pwName, sshPassword))
	if ro.status != 201 {
		t.Fatalf("read_only: %d %s", ro.status, ro.body)
	}
	roID, _ := ro.json(t)["id"].(string)
	none := f.addMachine(t, "11.100.0.13")

	gate := make(chan struct{})
	f.ssh.setSoftware("", gate)
	r := f.do(t, call{method: "POST", path: "/v1/software/refresh", headers: swHeaders()})
	if r.status != 202 || r.json(t)["machines"] != float64(3) {
		t.Fatalf("общий опрос: %d %s", r.status, r.body)
	}
	// Пока опрос идёт — повторный запуск 409; опрос состояния (другой флаг) не мешает.
	if second := f.do(t, call{method: "POST", path: "/v1/software/refresh", headers: swHeaders()}); second.status != 409 ||
		second.json(t)["code"] != "conflict" {
		t.Errorf("повторный запуск: %d %s", second.status, second.body)
	}
	eventually(t, "скрипты запущены на трёх машинах", func() bool { return f.ssh.swRuns.Load() == 3 })
	close(gate)
	f.sync(t)

	for _, id := range []string{withPw, withPw2, roID} {
		if got := f.software(t, id, ""); got["count"] != float64(3) || got["error_code"] != nil || got["collected_at"] == nil {
			t.Errorf("машина %s: %v", id, got)
		}
	}
	skipped := f.software(t, none, "")
	if skipped["error_code"] != domain.SoftwareErrNotConfigured || skipped["count"] != float64(0) || skipped["collected_at"] != nil {
		t.Errorf("пропущенная машина: %v", skipped)
	}
	// Пропуск не пишется в аудит как обращение по SSH; опросы — пишутся, и ни один не заблокирован режимом записи.
	if acts := f.auditActions(t, none); len(acts) != 1 { // только machine.create
		t.Errorf("аудит пропущенной машины: %v", acts)
	}
	for _, id := range []string{withPw, roID} {
		acts := strings.Join(f.auditActions(t, id), ";")
		if !strings.Contains(acts, "machine.software_refresh/ok/") || strings.Contains(acts, "denied") {
			t.Errorf("аудит машины %s: %s", id, acts)
		}
	}
	if !strings.Contains(f.logs.String(), `"msg":"опрос ПО всех машин завершён"`) {
		t.Error("в журнале нет итога общего опроса ПО")
	}
	// После завершения запуск снова возможен.
	eventually(t, "повторный запуск разрешён", func() bool {
		return f.do(t, call{method: "POST", path: "/v1/software/refresh", headers: swHeaders()}).status == 202
	})
	f.sync(t)
}

func TestSoftware_PollsWhenWritesAreOff(t *testing.T) {
	// Режим записи off и read_only не мешают чтению.
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteOff})
	r := f.create(t, "panel:m:ro1", `{"name":"RO","ip":"11.100.0.10","read_only":true}`)
	id, _ := r.json(t)["id"].(string)
	if got := f.refreshSoftware(t, id); got.status != 200 || got.json(t)["count"] != float64(3) {
		t.Fatalf("read_only при режиме off: %d %s", got.status, got.body)
	}
	acts := f.auditActions(t, id)
	if last := acts[len(acts)-1]; !strings.HasPrefix(last, "machine.software_refresh/ok/") {
		t.Errorf("аудит: %v", acts)
	}
}

func TestSoftware_AuditHasNoValues(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	f.refreshSoftware(t, id)
	f.ssh.setSoftware(`{"items":"Example Office"}`, nil)
	f.refreshSoftware(t, id)

	acts := f.auditActions(t, id)
	var sw []string
	for _, a := range acts {
		if strings.HasPrefix(a, "machine.software_refresh") {
			sw = append(sw, a)
		}
	}
	if len(sw) != 2 || !strings.HasPrefix(sw[0], "machine.software_refresh/ok/") || !strings.HasPrefix(sw[1], "machine.software_refresh/error/") {
		t.Fatalf("записи аудита: %v", acts)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=100"})
	var entry map[string]any
	for _, it := range audit.json(t)["items"].([]any) {
		e, _ := it.(map[string]any)
		if e["action"] == "machine.software_refresh" {
			entry = e
			break
		}
	}
	if entry == nil || entry["actor"] != swActor || entry["request_id"] == nil || entry["request_id"] == "" {
		t.Errorf("запись аудита: %v", entry)
	}
}

// Названия программ, издатели и вывод скрипта — недоверенные данные: в журнал, аудит и метрики не идут.
func TestSoftware_NoDataInLogsAuditMetrics(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	r := f.create(t, "panel:m:pd", `{"name":"PC-01","ip":"11.100.0.10","assignee":"Выдуманов Выдуман Выдуманович"}`)
	id, _ := r.json(t)["id"].(string)
	f.ssh.setSoftware(`{"items":[{"name":"Секретная Программа ФИО","version":"7.7.7-marker","publisher":"Издатель-маркер","arch":64},`+
		`{"name":"Example Tool","version":"1","publisher":"Example","arch":64}]}`, nil)
	f.refreshSoftware(t, id)
	f.do(t, call{method: "POST", path: "/v1/software/refresh", headers: swHeaders()})
	f.sync(t)
	// Битый вывод с теми же названиями: сообщение об ошибке не должно цитировать вывод.
	f.ssh.setSoftware(`{"items":[{"name":"Секретная Программа ФИО","version":"7.7.7-marker"`, nil)
	f.refreshSoftware(t, id)
	f.software(t, id, "q="+url.QueryEscape("секретная"))
	f.do(t, call{method: "GET", path: "/v1/software?q=" + url.QueryEscape("секретная")})

	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	metricsText := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	logs := f.logs.String()
	if audit.status != 200 || !strings.Contains(string(metricsText.body), "software_inventory") {
		t.Fatalf("аудит/метрики: %d %d", audit.status, metricsText.status)
	}
	for name, text := range map[string]string{"журнал": logs, "аудит": string(audit.body), "метрики": string(metricsText.body)} {
		for _, secret := range []string{"Секретная", "7.7.7-marker", "Издатель-маркер", "Example Tool", "Выдуманов", sshPassword, "11.100.0.10", testBearer} {
			if strings.Contains(text, secret) {
				t.Errorf("в %s есть %q", name, secret[:min(len(secret), 4)]+"…")
			}
		}
	}
	if !strings.Contains(logs, `"actor":"admin.test"`) {
		t.Error("в журнале нет имени администратора")
	}
}
