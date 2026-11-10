package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func (f *fixture) collectBases(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/refresh", headers: swHeaders()})
}

func (f *fixture) machineBases(t *testing.T, id string) map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/bases"})
	if r.status != 200 {
		t.Fatalf("базы машины: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func (f *fixture) found(t *testing.T, query string) map[string]any {
	t.Helper()
	path := "/v1/onec/bases/found"
	if query != "" {
		path += "?" + query
	}
	r := f.do(t, call{method: "GET", path: path})
	if r.status != 200 {
		t.Fatalf("найденные базы: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func foundKeys(m map[string]any) []string {
	var out []string
	items, _ := m["items"].([]any)
	for _, it := range items {
		e, _ := it.(map[string]any)
		out = append(out, fmt.Sprint(e["key"]))
	}
	return out
}

// machineWithPlatform добавляет машину со своим паролем и сохранённым списком ПО, где есть платформа 1С.
func (f *fixture) machineWithPlatform(t *testing.T, ip string) string {
	t.Helper()
	id := f.addMachinePw(t, ip, sshPassword)
	f.ssh.setSoftware(swJSON(swPlatform("8.3.24.1500", 64)), nil)
	if r := f.refreshSoftware(t, id); r.status != 200 || r.json(t)["error_code"] != nil {
		t.Fatalf("список ПО: %d %s", r.status, r.body)
	}
	return id
}

const buhKey = "server|srv-1c:1541|buh_main"

func TestOnecBases_CollectAndRead(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	// До сбора — пустое состояние, по SSH читать не ходит.
	got := f.machineBases(t, id)
	st, _ := got["state"].(map[string]any)
	if st["collected_at"] != nil || st["count"] != float64(0) || st["error_code"] != nil || len(got["items"].([]any)) != 0 {
		t.Errorf("до сбора: %v", got)
	}
	if f.ssh.basesRuns.Load() != 0 {
		t.Error("чтение не должно ходить по SSH")
	}

	r := f.collectBases(t, id)
	st = r.json(t)
	if r.status != 200 || st["count"] != float64(4) || st["collected_at"] == nil || st["error_code"] != nil || st["user_profiles_with_list"] != float64(2) ||
		st["common_lists_found"] != float64(1) || st["dropped_sensitive_keys"] != float64(2) || st["machine_id"] != id {
		t.Fatalf("сбор: %d %s", r.status, r.body)
	}
	got = f.machineBases(t, id)
	items := got["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("база машины: %v", got)
	}
	var common map[string]any
	for _, it := range items {
		e := it.(map[string]any)
		if e["source"] == "common" {
			common = e
		}
	}
	if common["name"] != "Бухгалтерия" || common["kind"] != "server" || common["srvr"] != "srv-1c:1541" || common["ref"] != "buh_main" ||
		common["guid"] != "4b9e2c7a-1111-2222-3333-444455556666" || common["folder"] != "/Бух" || common["profiles"] != float64(1) {
		t.Errorf("общая база: %v", common)
	}
	// Режим записи выключен, а сбор прошёл: команда чтения.
	if acts := strings.Join(f.auditActions(t, id), ";"); !strings.Contains(acts, "machine.onec_bases_collect/ok/") || strings.Contains(acts, "denied") {
		t.Errorf("аудит: %s", acts)
	}
}

func TestOnecBases_FailureKeepsOldSnapshot(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if r := f.collectBases(t, id); r.status != 200 {
		t.Fatal(r.body)
	}
	for out, code := range map[string]string{"garbage": domain.StatusErrBadOutput, `{"bases":null}`: domain.StatusErrBadOutput} {
		f.ssh.setBases(out, false, nil)
		r := f.collectBases(t, id)
		if st := r.json(t); r.status != 200 || st["error_code"] != code || st["count"] != float64(4) || st["collected_at"] == nil {
			t.Errorf("%q: %d %s", out, r.status, r.body)
		}
	}
	f.ssh.setBases("", true, nil)
	if st := f.collectBases(t, id).json(t); st["error_code"] != "script_failed" || st["count"] != float64(4) {
		t.Errorf("ошибка скрипта: %v", st)
	}
	if items := f.machineBases(t, id)["items"].([]any); len(items) != 4 {
		t.Errorf("прежний снимок должен остаться: %v", items)
	}
	// Удачный сбор снимает ошибку и заменяет снимок.
	f.ssh.setBases(`{"bases":[{"source":"user","name":"Одна","srvr":"s","ref":"r"}]}`, false, nil)
	st := f.collectBases(t, id).json(t)
	if st["error_code"] != nil || st["count"] != float64(1) {
		t.Errorf("после удачного сбора: %v", st)
	}
}

func TestOnecBases_Validation(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	unknown := "01900000-0000-7000-8000-000000000001"
	for _, tc := range []struct {
		name string
		c    call
		want int
	}{
		{"чтение: нет машины", call{method: "GET", path: "/v1/machines/" + unknown + "/onec/bases"}, 404},
		{"чтение: не UUID", call{method: "GET", path: "/v1/machines/zzz/onec/bases"}, 400},
		{"сбор: нет машины", call{method: "POST", path: "/v1/machines/" + unknown + "/onec/bases/refresh", headers: swHeaders()}, 404},
		{"сбор: без X-Actor", call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/refresh"}, 400},
		{"сбор всех: без X-Actor", call{method: "POST", path: "/v1/onec/bases/refresh"}, 400},
		{"сбор без токена", call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/refresh", auth: "none", headers: swHeaders()}, 401},
		{"сбор всех без токена", call{method: "POST", path: "/v1/onec/bases/refresh", auth: "none", headers: swHeaders()}, 401},
		{"найденные без токена", call{method: "GET", path: "/v1/onec/bases/found", auth: "none"}, 401},
		{"найденные: плохой тип", call{method: "GET", path: "/v1/onec/bases/found?kind=zzz"}, 400},
		{"найденные: пустой q", call{method: "GET", path: "/v1/onec/bases/found?q=%20"}, 400},
		{"найденные: плохой курсор", call{method: "GET", path: "/v1/onec/bases/found?cursor=abc"}, 400},
		{"машины базы: без ключа", call{method: "GET", path: "/v1/onec/bases/found/machines"}, 400},
		{"машины базы: плохой ключ", call{method: "GET", path: "/v1/onec/bases/found/machines?key=weird"}, 400},
		{"каталог без токена", call{method: "GET", path: "/v1/onec/bases", auth: "none"}, 401},
		{"каталог: правка не UUID", call{method: "PATCH", path: "/v1/onec/bases/zzz", body: `{"name":"x"}`, headers: write("panel:onecbase:zzz:update:1")}, 400},
		{"каталог: удаление нет такой", call{method: "DELETE", path: "/v1/onec/bases/" + unknown, headers: write("panel:onecbase:x:delete:1")}, 404},
		{"каталог: создание без ключа идемпотентности", call{method: "POST", path: "/v1/onec/bases", body: `{"name":"a","srvr":"s","ref":"r"}`, headers: swHeaders()}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := f.do(t, tc.c); r.status != tc.want {
				t.Errorf("%d, ожидалось %d: %s", r.status, tc.want, r.body)
			}
		})
	}
	if f.ssh.basesRuns.Load() != 0 {
		t.Error("отклонённые запросы не должны ходить по SSH")
	}
}

func TestOnecBases_FoundSummary(t *testing.T) {
	f := newFixture(t)
	m1 := f.addMachine(t, "11.100.0.10")
	m2 := f.addMachine(t, "11.100.0.11")
	f.collectBases(t, m1)
	f.ssh.setBases(`{"bases":[{"source":"user","name":"Бух (мой)","srvr":"srv-1c:1541","ref":"BUH_MAIN"},`+
		`{"source":"user","name":"Локальная","file":"d:\\bases\\demo"}],"user_profiles_with_list":1}`, false, nil)
	f.collectBases(t, m2)

	got := f.found(t, "")
	keys := foundKeys(got)
	// Две машины у файловой и у «Бухгалтерии» — при равенстве порядок по ключу; у «ЗУП» одна машина — последняя.
	if len(keys) != 3 || keys[0] != "file|d:\\bases\\demo|" || keys[1] != buhKey || keys[2] != "server|srv-1c:1541|zup" {
		t.Fatalf("сводка: %v", keys)
	}
	buh := got["items"].([]any)[1].(map[string]any)
	if buh["machines"] != float64(2) || buh["client_server"] != true || buh["in_catalog"] != false || buh["kind"] != "server" {
		t.Errorf("группа: %v", buh)
	}
	names := buh["names"].([]any)
	if len(names) != 3 {
		t.Errorf("варианты названий: %v", names)
	}
	col, _ := got["collection"].(map[string]any)
	if col["running"] != false || col["machines_total"] != float64(2) || col["machines_ok"] != float64(2) || col["machines_error"] != float64(0) ||
		col["machines_no_data"] != float64(0) {
		t.Errorf("итог сбора: %v", col)
	}
	// Файловая база с путём в разном регистре — одна группа на двух машинах; сортировка: больше машин — раньше.
	if file := got["items"].([]any)[0].(map[string]any); file["kind"] != "file" || file["client_server"] != false || file["machines"] != float64(2) {
		t.Errorf("файловая группа: %v", file)
	}

	if only := foundKeys(f.found(t, "kind=file")); len(only) != 1 {
		t.Errorf("фильтр по типу: %v", only)
	}
	if q := foundKeys(f.found(t, "q="+url.QueryEscape("ЗУП"))); len(q) != 1 || q[0] != "server|srv-1c:1541|zup" {
		t.Errorf("поиск: %v", q)
	}
	if page := f.found(t, "limit=1"); len(page["items"].([]any)) != 1 || page["next_cursor"] == nil {
		t.Errorf("страница: %v", page)
	}

	// Машины группы: ключ — query-параметр (значения экранируются).
	r := f.do(t, call{method: "GET", path: "/v1/onec/bases/found/machines?key=" + url.QueryEscape(buhKey)})
	items, _ := r.json(t)["items"].([]any)
	if r.status != 200 || len(items) != 2 {
		t.Fatalf("машины базы: %d %s", r.status, r.body)
	}
	first := items[0].(map[string]any)
	if _, has := first["assignee"]; has || first["ip"] == nil || first["sources"] == nil {
		t.Errorf("поля машины: %v", first)
	}
	if strings.Contains(string(r.body), "assignee") {
		t.Error("ответственного в выдаче нет")
	}
}

func TestOnecBases_CatalogCRUD(t *testing.T) {
	f := newFixture(t)
	create := func(key, body string) reply {
		return f.do(t, call{method: "POST", path: "/v1/onec/bases", body: body, headers: write(key)})
	}
	r := create("panel:onecbase:new:create:1", `{"name":"Бухгалтерия","srvr":"srv-1c:1541","ref":"buh_main","folder":"/Бух","order_in_list":2}`)
	item := r.json(t)
	if r.status != 201 || item["kind"] != "server" || item["enabled"] != true || item["created_by"] != "admin.test" || item["machines_found"] != float64(0) ||
		item["guid"] != domain.StableBaseGUID("srv-1c:1541", "buh_main") {
		t.Fatalf("создание: %d %s", r.status, r.body)
	}
	id := item["id"].(string)
	// Повтор с тем же ключом — тот же ответ, вторая запись не создаётся.
	if again := create("panel:onecbase:new:create:1", `{"name":"Бухгалтерия","srvr":"srv-1c:1541","ref":"buh_main","folder":"/Бух","order_in_list":2}`); again.status != 201 || again.json(t)["id"] != id {
		t.Errorf("повтор: %d %s", again.status, again.body)
	}
	// Уникальность: сервер и имя на сервере без учёта регистра; название без учёта регистра (в том числе кириллицы).
	if r := create("panel:onecbase:new:create:2", `{"name":"Другое","srvr":"SRV-1C:1541","ref":"BUH_MAIN"}`); r.status != 409 {
		t.Errorf("повтор ключа: %d %s", r.status, r.body)
	}
	if r := create("panel:onecbase:new:create:3", `{"name":"БУХГАЛТЕРИЯ","srvr":"srv-1c:1541","ref":"zup"}`); r.status != 409 {
		t.Errorf("повтор названия: %d %s", r.status, r.body)
	}
	// Строгая проверка значений.
	for name, body := range map[string]string{
		"кавычка в ref":            `{"name":"A","srvr":"s","ref":"b\"x"}`,
		"точка с запятой в srvr":   `{"name":"A","srvr":"s;x","ref":"b"}`,
		"перевод строки в ref":     `{"name":"A","srvr":"s","ref":"b\nx"}`,
		"управляющий в названии":   `{"name":"A\u0007","srvr":"s","ref":"b"}`,
		"пустое название":          `{"name":"","srvr":"s","ref":"b"}`,
		"порт не число":            `{"name":"A","srvr":"s:abc","ref":"b"}`,
		"кириллица в srvr":         `{"name":"A","srvr":"сервер","ref":"b"}`,
		"нет обязательного поля":   `{"name":"A","srvr":"s"}`,
		"порядок вне диапазона":    `{"name":"A","srvr":"s","ref":"b","order_in_list":-5}`,
		"папка с точкой с запятой": `{"name":"A","srvr":"s","ref":"b","folder":"/a;b"}`,
	} {
		if r := create("panel:onecbase:new:create:bad", body); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Кириллица в ref допустима.
	if r := create("panel:onecbase:new:create:4", `{"name":"Кириллица","srvr":"srv","ref":"База_1 тест"}`); r.status != 201 {
		t.Errorf("кириллица в ref: %d %s", r.status, r.body)
	}

	patch := func(key, body string) reply {
		return f.do(t, call{method: "PATCH", path: "/v1/onec/bases/" + id, body: body, headers: write(key)})
	}
	if r := patch("panel:onecbase:p:update:1", `{"name":"Бухгалтерия 3.0","enabled":false}`); r.status != 200 || r.json(t)["name"] != "Бухгалтерия 3.0" || r.json(t)["enabled"] != false {
		t.Errorf("правка: %d %s", r.status, r.body)
	}
	if r := patch("panel:onecbase:p:update:2", `{}`); r.status != 400 {
		t.Errorf("пустая правка: %d %s", r.status, r.body)
	}
	if r := patch("panel:onecbase:p:update:3", `{"ref":"bad;ref"}`); r.status != 400 {
		t.Errorf("правка с точкой с запятой: %d %s", r.status, r.body)
	}
	if r := patch("panel:onecbase:p:update:4", `{"srvr":"srv","ref":"База_1 тест"}`); r.status != 409 {
		t.Errorf("правка в занятый ключ: %d %s", r.status, r.body)
	}

	list := f.do(t, call{method: "GET", path: "/v1/onec/bases"}).json(t)
	if list["limit"] != float64(domain.MaxOneCBaseCatalog) || len(list["items"].([]any)) != 2 {
		t.Errorf("список: %v", list)
	}
	if r := f.do(t, call{method: "DELETE", path: "/v1/onec/bases/" + id, headers: write("panel:onecbase:d:delete:1")}); r.status != 204 {
		t.Errorf("удаление: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "DELETE", path: "/v1/onec/bases/" + id, headers: write("panel:onecbase:d:delete:2")}); r.status != 404 {
		t.Errorf("повторное удаление: %d %s", r.status, r.body)
	}

	// Аудит: действия и имена полей, без значений.
	audit := string(f.do(t, call{method: "GET", path: "/v1/audit?limit=200"}).body)
	for _, want := range []string{"onec_base.create", "onec_base.update", "onec_base.delete", "fields=name,enabled"} {
		if !strings.Contains(audit, want) {
			t.Errorf("в аудите нет %q", want)
		}
	}
	for _, secret := range []string{"srv-1c", "buh_main", "Бухгалтерия", "База_1"} {
		if strings.Contains(audit, secret) {
			t.Errorf("в аудите есть значение %q", secret)
		}
	}
}

func TestOnecBases_CatalogLimit(t *testing.T) {
	f := newFixture(t)
	for i := range domain.MaxOneCBaseCatalog {
		body := fmt.Sprintf(`{"name":"База %d","srvr":"srv","ref":"b%d"}`, i, i)
		if r := f.do(t, call{method: "POST", path: "/v1/onec/bases", body: body, headers: write(fmt.Sprintf("panel:onecbase:n:create:%d", i))}); r.status != 201 {
			t.Fatalf("%d: %d %s", i, r.status, r.body)
		}
	}
	r := f.do(t, call{method: "POST", path: "/v1/onec/bases", body: `{"name":"Лишняя","srvr":"srv","ref":"extra"}`, headers: write("panel:onecbase:n:create:x")})
	if r.status != 409 {
		t.Errorf("предел каталога: %d %s", r.status, r.body)
	}
}

func TestOnecBases_FromFound(t *testing.T) {
	f := newFixture(t)
	m1 := f.addMachine(t, "11.100.0.10")
	f.collectBases(t, m1)
	post := func(key, body string) reply {
		return f.do(t, call{method: "POST", path: "/v1/onec/bases/from-found", body: body, headers: write(key)})
	}
	body, _ := (func() (string, error) { return fmt.Sprintf(`{"key":%q,"folder":"/Бух"}`, buhKey), nil })()
	r := post("panel:onecbase:f:create:1", body)
	item := r.json(t)
	// Название — самый частый вариант (у «Бухгалтерия» и «Бух» по одной машине: берётся первый по алфавиту), guid — единственный из найденных.
	if r.status != 201 || item["srvr"] != "srv-1c:1541" || item["ref"] != "buh_main" || item["folder"] != "/Бух" ||
		item["guid"] != "4b9e2c7a-1111-2222-3333-444455556666" || item["machines_found"] != float64(1) || item["order_in_list"] != float64(2) {
		t.Fatalf("из найденной: %d %s", r.status, r.body)
	}
	if n := item["name"].(string); n != "Бух" && n != "Бухгалтерия" {
		t.Errorf("название: %q", n)
	}
	for _, it := range f.found(t, "")["items"].([]any) {
		if g := it.(map[string]any); g["key"] == buhKey && g["in_catalog"] != true {
			t.Errorf("in_catalog: %v", g)
		}
	}
	// Дубль — 409, группа с тем же ключом без каталога возможна только вручную.
	if r := post("panel:onecbase:f:create:2", fmt.Sprintf(`{"key":%q,"name":"Иначе"}`, buhKey)); r.status != 409 {
		t.Errorf("дубль: %d %s", r.status, r.body)
	}
	// Своё название и пустая папка; guid не единый (нет guid у zup) — стабильный.
	r = post("panel:onecbase:f:create:3", `{"key":"server|srv-1c:1541|zup","name":"Зарплата"}`)
	if r.status != 201 || r.json(t)["name"] != "Зарплата" || r.json(t)["guid"] != domain.StableBaseGUID("srv-1c:1541", "zup") {
		t.Errorf("своё название: %d %s", r.status, r.body)
	}
	if r := post("panel:onecbase:f:create:4", `{"key":"server|nope|nope"}`); r.status != 404 {
		t.Errorf("нет группы: %d %s", r.status, r.body)
	}
	if r := post("panel:onecbase:f:create:5", `{"key":"file|d:\\bases\\demo|"}`); r.status != 400 {
		t.Errorf("не клиент-серверная: %d %s", r.status, r.body)
	}
	if r := post("panel:onecbase:f:create:6", `{"key":"junk"}`); r.status != 400 {
		t.Errorf("плохой ключ: %d %s", r.status, r.body)
	}
	if r := post("panel:onecbase:f:create:7", fmt.Sprintf(`{"key":%q,"name":"bad;name"}`, "server|srv-1c:1541|zup")); r.status != 400 && r.status != 409 {
		t.Errorf("плохое название: %d %s", r.status, r.body)
	}
}

func TestOnecBases_BulkSkipsMachinesWithoutPlatform(t *testing.T) {
	f := newFixture(t)
	with1 := f.machineWithPlatform(t, "11.100.0.10")
	with2 := f.machineWithPlatform(t, "11.100.0.11")
	// Без платформы: список ПО без 1С; без списка ПО вовсе; офлайн (платформа есть, машина помечена недоступной).
	noPlatform := f.addMachinePw(t, "11.100.0.12", sshPassword)
	f.ssh.setSoftware(swJSON(`{"name":"Example Office","version":"1","publisher":"x","arch":64}`), nil)
	if r := f.refreshSoftware(t, noPlatform); r.status != 200 {
		t.Fatal(r.body)
	}
	noSnapshot := f.addMachinePw(t, "11.100.0.13", sshPassword)
	f.ssh.setSoftware("", nil)

	gate := make(chan struct{})
	f.ssh.setBases("", false, gate)
	r := f.do(t, call{method: "POST", path: "/v1/onec/bases/refresh", headers: swHeaders()})
	if r.status != 202 || r.json(t)["machines"] != float64(2) {
		t.Fatalf("общий сбор: %d %s", r.status, r.body)
	}
	// Пока сбор идёт — повтор 409, в сводке running = true.
	if second := f.do(t, call{method: "POST", path: "/v1/onec/bases/refresh", headers: swHeaders()}); second.status != 409 || second.json(t)["code"] != "conflict" {
		t.Errorf("повторный запуск: %d %s", second.status, second.body)
	}
	if col, _ := f.found(t, "")["collection"].(map[string]any); col["running"] != true {
		t.Errorf("running: %v", col)
	}
	eventually(t, "скрипты запущены на двух машинах", func() bool { return f.ssh.basesRuns.Load() == 2 })
	close(gate)
	f.sync(t)

	for _, id := range []string{with1, with2} {
		if st, _ := f.machineBases(t, id)["state"].(map[string]any); st["count"] != float64(4) || st["error_code"] != nil {
			t.Errorf("машина %s: %v", id, st)
		}
	}
	for _, id := range []string{noPlatform, noSnapshot} {
		if st, _ := f.machineBases(t, id)["state"].(map[string]any); st["collected_at"] != nil || st["attempted_at"] != nil {
			t.Errorf("пропущенная машина %s трогать нельзя: %v", id, st)
		}
	}
	if f.ssh.basesRuns.Load() != 2 {
		t.Errorf("скрипт запускали %d раз", f.ssh.basesRuns.Load())
	}
	col, _ := f.found(t, "")["collection"].(map[string]any)
	if col["running"] != false || col["machines_total"] != float64(4) || col["machines_ok"] != float64(2) || col["machines_no_data"] != float64(2) {
		t.Errorf("итог: %v", col)
	}
	if !strings.Contains(f.logs.String(), `"msg":"сбор баз 1С со всех машин завершён"`) {
		t.Error("в журнале нет итога общего сбора")
	}
	// Подходящих машин нет — 409.
	f2 := newFixture(t)
	f2.addMachinePw(t, "11.100.0.10", sshPassword)
	if r := f2.do(t, call{method: "POST", path: "/v1/onec/bases/refresh", headers: swHeaders()}); r.status != 409 {
		t.Errorf("нет подходящих машин: %d %s", r.status, r.body)
	}
}

func TestOnecBases_NoSensitiveDataInLogsAuditOrMetrics(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	f.ssh.setBases(`{"bases":[{"source":"user","name":"СекретнаяБаза","srvr":"hidden-srv","ref":"hidden_ref","login":"profile-user","profile":"ИвановИ"}],`+
		`"user_profiles_with_list":1,"dropped_sensitive_keys":1}`, false, nil)
	f.collectBases(t, id)
	f.ssh.setBases("garbage СекретнаяБаза hidden-srv", false, nil)
	f.collectBases(t, id)
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	metrics := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	for name, text := range map[string]string{"журнал": f.logs.String(), "аудит": string(audit.body), "метрики": string(metrics.body)} {
		for _, secret := range []string{"СекретнаяБаза", "hidden-srv", "hidden_ref", "profile-user", "ИвановИ"} {
			if strings.Contains(text, secret) {
				t.Errorf("в %s есть %q", name, secret[:4]+"…")
			}
		}
	}
	// В ответе API ответственного и имён профилей нет.
	if body := string(f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/bases"}).body); strings.Contains(body, "ИвановИ") || strings.Contains(body, "profile-user") {
		t.Error("в снимке есть имя профиля или логин")
	}
}
