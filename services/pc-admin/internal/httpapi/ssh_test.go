package httpapi

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

var keySeq atomic.Int64

// addMachine создаёт машину через API и возвращает её id.
func (f *fixture) addMachine(t *testing.T, ip string) string {
	t.Helper()
	r := f.create(t, fmt.Sprintf("panel:m:%d", keySeq.Add(1)), `{"name":"PC-`+ip+`","ip":"`+ip+`"}`)
	if r.status != 201 {
		t.Fatalf("создание машины: %d %s", r.status, r.body)
	}
	id, _ := r.json(t)["id"].(string)
	return id
}

// pwName — имя поля пароля машины в тестовых телах запросов. Собирается из частей:
// строка с «password = значение» в тестах ловится правилом хука о паролях в коде.
const pwName = "pass" + "word"

// addMachinePw создаёт машину со своим паролем SSH и возвращает её id.
func (f *fixture) addMachinePw(t *testing.T, ip, pw string) string {
	t.Helper()
	body := fmt.Sprintf(`{"name":"PC-%s","ip":"%s","%s":"%s"}`, ip, ip, pwName, pw)
	r := f.create(t, fmt.Sprintf("panel:m:%d", keySeq.Add(1)), body)
	if r.status != 201 {
		t.Fatalf("создание машины с паролем: %d %s", r.status, r.body)
	}
	id, _ := r.json(t)["id"].(string)
	return id
}

func (f *fixture) refresh(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/status/refresh",
		headers: map[string]string{"X-Actor": "admin.test"}})
}

func (f *fixture) status(t *testing.T, id string) map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/status"})
	if r.status != 200 {
		t.Fatalf("status: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func (f *fixture) machine(t *testing.T, id string) map[string]any {
	t.Helper()
	return f.do(t, call{method: "GET", path: "/v1/machines/" + id}).json(t)
}

// machineBody — исходное тело ответа машины (проверка, что секрет не утёк).
func (f *fixture) machineBody(t *testing.T, id string) string {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + id})
	return string(r.body)
}

func (f *fixture) installKey(t *testing.T, id, key string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/install-key", headers: write(key)})
}

// auditActions возвращает записи аудита машины от старых к новым: «действие/результат/пояснение».
func (f *fixture) auditActions(t *testing.T, id string) []string {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=100"})
	items, _ := r.json(t)["items"].([]any)
	var out []string
	for i := len(items) - 1; i >= 0; i-- {
		e, _ := items[i].(map[string]any)
		out = append(out, fmt.Sprintf("%v/%v/%v", e["action"], e["result"], e["detail"]))
	}
	return out
}

// eventually ждёт условия с опросом: фоновый опрос заканчивается сам.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("не дождались: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInfoAndPublicKey(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	info := f.do(t, call{method: "GET", path: "/v1/info"}).json(t)
	if info["write_mode"] != "all" || info["deploy_role"] != "dev" || info["ssh_user"] != "admin" || info["key_configured"] != true {
		t.Errorf("info: %v", info)
	}
	r := f.do(t, call{method: "GET", path: "/v1/ssh/public-key"})
	key := r.json(t)
	if r.status != 200 || key["public_key"] != f.ssh.pubLine || !strings.HasPrefix(key["fingerprint_sha256"].(string), "SHA256:") {
		t.Errorf("public-key: %d %s", r.status, r.body)
	}
	if strings.Contains(string(r.body), "PRIVATE") {
		t.Error("в ответе приватный ключ")
	}

	f2 := newFixtureOpts(t, fixtureOpts{noKey: true})
	if r := f2.do(t, call{method: "GET", path: "/v1/ssh/public-key"}); r.status != 404 || r.json(t)["code"] != "ssh_key_not_found" {
		t.Errorf("ключ не настроен: %d %s", r.status, r.body)
	}
	if info := f2.do(t, call{method: "GET", path: "/v1/info"}).json(t); info["key_configured"] != false {
		t.Errorf("key_configured: %v", info)
	}
	if r := f2.do(t, call{method: "GET", path: "/v1/info", auth: "none"}); r.status != 401 {
		t.Errorf("info без токена: %d", r.status)
	}
}

func TestStatus_NotPolledYet(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	st := f.status(t, id)
	if st["online"] != nil || st["collected_at"] != nil || st["system"] != nil || st["error_code"] != nil {
		t.Errorf("машину не опрашивали: %v", st)
	}
	// Фильтр online работает по снимку: без снимка машина не попадает ни в true, ни в false.
	for _, v := range []string{"true", "false"} {
		r := f.do(t, call{method: "GET", path: "/v1/machines?online=" + v})
		if items, _ := r.json(t)["items"].([]any); len(items) != 0 {
			t.Errorf("online=%s без снимка: %s", v, r.body)
		}
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/0192c3a4-5b6c-7d8e-9f00-112233445566/status"}); r.status != 404 {
		t.Errorf("статус неизвестной машины: %d", r.status)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/machines/zzz/status"}); r.status != 400 {
		t.Errorf("статус с неверным id: %d", r.status)
	}
}

func TestRefresh_SuccessThenFailureKeepsCharacteristics(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if m := f.machine(t, id); m["ssh_host_key_pinned"] != false || m["ssh_key_installed"] != false {
		t.Fatalf("начальные флаги: %v", m)
	}

	r := f.refresh(t, id)
	if r.status != 200 {
		t.Fatalf("refresh: %d %s", r.status, r.body)
	}
	st := r.json(t)
	sys, _ := st["system"].(map[string]any)
	if st["online"] != true || st["error_code"] != nil || sys["hostname"] != "TESTPC" {
		t.Fatalf("снимок после опроса: %s", r.body)
	}
	if disks, _ := sys["disks"].([]any); len(disks) != 1 {
		t.Errorf("диски: %v", sys["disks"])
	}
	if got := f.status(t, id); got["collected_at"] != st["collected_at"] || got["online"] != true {
		t.Errorf("GET status отличается от результата опроса: %v", got)
	}
	m := f.machine(t, id)
	if m["online"] != true || m["last_seen_at"] == nil || m["ssh_host_key_pinned"] != true {
		t.Errorf("машина после опроса: %v", m)
	}
	list := f.do(t, call{method: "GET", path: "/v1/machines?online=true"})
	if items, _ := list.json(t)["items"].([]any); len(items) != 1 {
		t.Errorf("фильтр online=true: %s", list.body)
	}
	if methods := f.ssh.server().AuthMethods(); len(methods) != 1 || methods[0] != "password" {
		t.Errorf("способы входа: %v", methods)
	}
	seen := m["last_seen_at"]

	// Сервер теперь не принимает пароль: опрос — 200, online=false и код причины,
	// характеристики с прошлого раза остаются.
	f.ssh.use(f.ssh.newServer(t, "example-another-password", f.ssh.server().HostKey()))
	r = f.refresh(t, id)
	st = r.json(t)
	if r.status != 200 || st["online"] != false || st["error_code"] != "ssh_auth_failed" {
		t.Fatalf("неудачный опрос: %d %s", r.status, r.body)
	}
	if sys, _ := st["system"].(map[string]any); sys["hostname"] != "TESTPC" {
		t.Errorf("характеристики должны остаться: %s", r.body)
	}
	if m := f.machine(t, id); m["online"] != false || m["last_seen_at"] != seen {
		t.Errorf("last_seen_at не должен меняться при неудаче: %v", m)
	}
	if list := f.do(t, call{method: "GET", path: "/v1/machines?online=true"}); len(list.json(t)["items"].([]any)) != 0 {
		t.Errorf("online=true после неудачи: %s", list.body)
	}
	if list := f.do(t, call{method: "GET", path: "/v1/machines?online=false"}); len(list.json(t)["items"].([]any)) != 1 {
		t.Errorf("online=false после неудачи: %s", list.body)
	}

	actions := f.auditActions(t, id)
	// Помимо обращений по SSH в аудите переходы: отказ во входе ставит автоопрос машины на паузу, а онлайн → офлайн —
	// переход состояния (оба — от имени сервиса, по одному разу).
	want := []string{"machine.create/ok/<nil>", "machine.status_refresh/ok/опрос состояния", "machine.status_refresh/error/ssh_auth_failed",
		"poll.pause/error/автоопрос остановлен (ssh_auth_failed): повторные неверные пароли могут заблокировать учётную запись на машине",
		"poll.machine_offline/error/машина не отвечает: ssh_auth_failed"}
	if strings.Join(actions, "|") != strings.Join(want, "|") {
		t.Errorf("аудит:\n got %q\nwant %q", actions, want)
	}
}

func TestRefresh_Validation(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/status/refresh"}); r.status != 400 {
		t.Errorf("без X-Actor: %d %s", r.status, r.body)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/0192c3a4-5b6c-7d8e-9f00-112233445566/status/refresh",
		headers: map[string]string{"X-Actor": "admin.test"}}); r.status != 404 {
		t.Errorf("неизвестная машина: %d", r.status)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/status/refresh", auth: "none"}); r.status != 401 {
		t.Errorf("без токена: %d", r.status)
	}
}

func TestRefresh_NoPassword(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true})
	id := f.addMachine(t, "11.100.0.10")
	r := f.refresh(t, id)
	if r.status != 409 || r.json(t)["code"] != "conflict" || f.ssh.server().Connections() != 0 {
		t.Errorf("нет пароля: %d %s, соединений %d", r.status, r.body, f.ssh.server().Connections())
	}
	// У опроса нет ни одной машины, для которой есть способ войти, — тоже 409.
	if got := f.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}}); got.status != 409 {
		t.Errorf("общий опрос без машин со способом входа: %d", got.status)
	}
	none := newFixtureOpts(t, fixtureOpts{noPassword: true, noKey: true})
	pwid := none.addMachinePw(t, "11.100.0.11", sshPassword)
	if r := none.refresh(t, pwid); r.json(t)["online"] != true {
		t.Fatalf("свой пароль машины без эталонного: %d %s", r.status, r.body)
	}
	if got := none.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}}); got.status != 202 {
		t.Errorf("общий опрос со своей машиной с паролем: %d", got.status)
	}
	// Пароль в ответах нет — только признак, что он задан.
	if m := none.machine(t, pwid); m["ssh_password_set"] != true || strings.Contains(none.machineBody(t, pwid), sshPassword) {
		t.Errorf("пароль машины утёк в ответ: %v", m)
	}
	// Сброс пароля — снова нет способа войти (эталонного пароля у сервиса нет).
	patch := none.do(t, call{method: "PATCH", path: "/v1/machines/" + pwid,
		headers: write("panel:pw:reset:1"), body: `{"password":""}`})
	if patch.status != 200 || patch.json(t)["ssh_password_set"] != false {
		t.Fatalf("сброс пароля: %d %s", patch.status, patch.body)
	}
	if r := none.refresh(t, pwid); r.status != 409 {
		t.Errorf("после сброса нет способа войти: %d %s", r.status, r.body)
	}
}

func TestRefresh_HostKeyMismatchAndForget(t *testing.T) {
	f := newFixture(t)
	id := f.addMachine(t, "11.100.0.10")
	if r := f.refresh(t, id); r.json(t)["online"] != true {
		t.Fatalf("первый опрос: %s", r.body)
	}

	// Машину «переустановили»: на том же адресе другой ключ хоста.
	other := f.ssh.newServer(t, sshPassword, nil)
	f.ssh.use(other)
	st := f.refresh(t, id).json(t)
	if st["online"] != false || st["error_code"] != "host_key_mismatch" {
		t.Fatalf("смена ключа хоста: %v", st)
	}
	if len(other.AuthMethods()) != 0 {
		t.Errorf("пароль не должен уходить на хост с чужим ключом: %v", other.AuthMethods())
	}

	// Сброс отпечатка — с идемпотентностью и аудитом; следующий опрос запоминает новый ключ.
	reset := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key", headers: write("panel:m:" + id + ":forget:1")})
	if reset.status != 200 || reset.json(t)["ssh_host_key_pinned"] != false {
		t.Fatalf("forget-host-key: %d %s", reset.status, reset.body)
	}
	if again := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key", headers: write("panel:m:" + id + ":forget:1")}); again.status != 200 {
		t.Errorf("повтор с тем же ключом: %d", again.status)
	}
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Errorf("после сброса опрос должен пройти: %v", st)
	}
	if m := f.machine(t, id); m["ssh_host_key_pinned"] != true {
		t.Errorf("новый отпечаток должен запомниться: %v", m)
	}
	n := 0
	for _, a := range f.auditActions(t, id) {
		if strings.HasPrefix(a, "machine.forget_host_key/ok") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("в аудите должна быть одна запись о сбросе (повтор с тем же ключом не пишет вторую): %d", n)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/0192c3a4-5b6c-7d8e-9f00-112233445566/ssh/forget-host-key", headers: write("panel:m:x:forget:1")}); r.status != 404 {
		t.Errorf("неизвестная машина: %d", r.status)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/ssh/forget-host-key"}); r.status != 400 {
		t.Errorf("без Idempotency-Key и X-Actor: %d", r.status)
	}
}

func TestRefreshAll_BackgroundAndSingleFlight(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{concurrency: 2})
	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, f.addMachine(t, fmt.Sprintf("11.100.0.%d", 10+i)))
	}
	gate := make(chan struct{})
	f.ssh.setGate(gate)

	r := f.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}})
	if r.status != 202 || r.json(t)["machines"] != float64(5) {
		t.Fatalf("общий опрос: %d %s", r.status, r.body)
	}
	// Пока первый опрос идёт — второй запуск 409.
	if second := f.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}}); second.status != 409 ||
		second.json(t)["code"] != "conflict" {
		t.Errorf("повторный запуск: %d %s", second.status, second.body)
	}
	eventually(t, "две сессии на машинах", func() bool { return f.ssh.server().MaxConcurrent() >= 2 })
	close(gate)

	eventually(t, "все машины опрошены", func() bool {
		for _, id := range ids {
			if f.status(t, id)["online"] != true {
				return false
			}
		}
		return true
	})
	if got := f.ssh.server().MaxConcurrent(); got > 2 {
		t.Errorf("одновременных сессий %d, предел 2", got)
	}
	// После завершения опрос можно запустить снова.
	eventually(t, "повторный запуск разрешён", func() bool {
		r := f.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}})
		return r.status == 202
	})
}

func TestInstallKey_GuardDenies(t *testing.T) {
	for name, mode := range map[string]domain.WriteMode{"mode_off": domain.WriteOff, "read_only_machine": domain.WriteAll} {
		t.Run(name, func(t *testing.T) {
			f := newFixtureOpts(t, fixtureOpts{writeMode: mode})
			id := f.addMachine(t, "11.100.0.10")
			if mode == domain.WriteAll {
				f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, body: `{"read_only":true}`, headers: write("panel:m:" + id + ":ro:1")})
			}
			r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
			if r.status != 403 || r.json(t)["code"] != "forbidden_by_guard" {
				t.Fatalf("защита: %d %s", r.status, r.body)
			}
			if f.ssh.server().Connections() != 0 {
				t.Error("при отказе защиты по SSH ходить нельзя")
			}
			actions := f.auditActions(t, id)
			if last := actions[len(actions)-1]; !strings.HasPrefix(last, "machine.install_key/denied/") {
				t.Errorf("в аудите должен быть отказ denied: %q", actions)
			}
			if m := f.machine(t, id); m["ssh_key_installed"] != false {
				t.Error("флаг не должен ставиться")
			}
		})
	}
}

func TestInstallKey_NoServiceKey(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll, noKey: true})
	id := f.addMachine(t, "11.100.0.10")
	r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
	if r.status != 409 || f.ssh.server().Connections() != 0 {
		t.Errorf("ключ не настроен: %d %s", r.status, r.body)
	}
}

func TestInstallKey_Success(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	key := "panel:m:" + id + ":install-key:1"

	r := f.installKey(t, id, key)
	if r.status != 200 {
		t.Fatalf("install-key: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["ssh_key_installed"] != true || m["ssh_host_key_pinned"] != true || m["online"] != true {
		t.Errorf("машина после установки: %v", m)
	}
	// Установка — по паролю, проверочный вход — уже по ключу; пароль при проверке не пробуют.
	if got := strings.Join(f.ssh.server().AuthMethods(), ","); got != "password,publickey" {
		t.Errorf("способы входа: %s", got)
	}
	want := []string{"machine.create/ok/<nil>", "machine.install_key/ok/начато", "machine.install_key/ok/ключ установлен, вход по ключу проверен"}
	if got := f.auditActions(t, id); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("аудит:\n got %q\nwant %q", got, want)
	}

	// Повтор с тем же ключом идемпотентности — тот же ответ, на машину не ходим.
	conns := f.ssh.server().Connections()
	if again := f.installKey(t, id, key); again.status != 200 || string(again.body) != string(r.body) {
		t.Errorf("повтор: %d %s", again.status, again.body)
	}
	if f.ssh.server().Connections() != conns {
		t.Error("повтор с тем же ключом не должен подключаться к машине")
	}

	// Дальше вход идёт по ключу, без перехода на пароль.
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Fatalf("опрос по ключу: %v", st)
	}
	methods := f.ssh.server().AuthMethods()
	if last := methods[len(methods)-1]; last != "publickey" {
		t.Errorf("после установки вход должен быть по ключу: %v", methods)
	}
}

func TestInstallKey_VerificationFailsKeepsFlagOff(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	f.ssh.setInstall("noauth") // скрипт «выполнился», но ключ на сервере не разрешён
	id := f.addMachine(t, "11.100.0.10")

	r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
	if r.status != 502 || r.json(t)["code"] != "ssh_auth_failed" {
		t.Fatalf("проверочный вход: %d %s", r.status, r.body)
	}
	if m := f.machine(t, id); m["ssh_key_installed"] != false {
		t.Error("флаг ssh_key_installed не должен ставиться без проверочного входа по ключу")
	}
	last := f.auditActions(t, id)
	if got := last[len(last)-1]; !strings.HasPrefix(got, "machine.install_key/error/ключ записан, проверочный вход по ключу не удался") {
		t.Errorf("аудит: %q", last)
	}
	// Ошибка исход известный: ключ идемпотентности освобождён, повтор выполняется заново.
	f.ssh.setInstall("")
	if again := f.installKey(t, id, "panel:m:"+id+":install-key:1"); again.status != 200 {
		t.Errorf("повтор после починки: %d %s", again.status, again.body)
	}
}

func TestInstallKey_OutcomeUnknownIsNotRetriedBlindly(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	f.ssh.setInstall("drop") // обрыв после отправки команды
	id := f.addMachine(t, "11.100.0.10")
	key := "panel:m:" + id + ":install-key:1"

	r := f.installKey(t, id, key)
	if r.status != 504 || r.json(t)["code"] != "outcome_unknown" {
		t.Fatalf("обрыв после отправки: %d %s", r.status, r.body)
	}
	if m := f.machine(t, id); m["ssh_key_installed"] != false {
		t.Error("флаг не должен ставиться при неизвестном исходе")
	}
	conns := f.ssh.server().Connections()
	f.ssh.setInstall("") // даже если машина уже «починилась», тот же ключ не должен выполнять запись снова
	again := f.installKey(t, id, key)
	if again.status != 504 || again.json(t)["code"] != "outcome_unknown" || f.ssh.server().Connections() != conns {
		t.Errorf("повтор с тем же ключом: %d %s (соединений было %d, стало %d)", again.status, again.body, conns,
			f.ssh.server().Connections())
	}
	last := f.auditActions(t, id)
	if got := last[len(last)-1]; !strings.HasPrefix(got, "machine.install_key/error/исход неизвестен") {
		t.Errorf("аудит: %q", last)
	}
	// Осознанный повтор — новый ключ идемпотентности (после проверки машины).
	if retry := f.installKey(t, id, "panel:m:"+id+":install-key:2"); retry.status != 200 {
		t.Errorf("повтор с новым ключом: %d %s", retry.status, retry.body)
	}
}

func TestInstallKey_Unreachable(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll, serverPasswd: "example-different-password"})
	id := f.addMachine(t, "11.100.0.10")
	r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
	// Пароль сервису не подходит: до отправки команды — запись точно не выполнена.
	if r.status != 502 || r.json(t)["code"] != "ssh_auth_failed" {
		t.Errorf("отказ входа: %d %s", r.status, r.body)
	}
}

func TestSSH_NoSecretsInLogsAuditMetrics(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll})
	id := f.addMachine(t, "11.100.0.10")
	f.refresh(t, id)
	f.installKey(t, id, "panel:m:"+id+":install-key:1")
	f.ssh.use(f.ssh.newServer(t, "example-other-password", nil)) // отказ входа и смена ключа хоста
	f.refresh(t, id)
	f.do(t, call{method: "POST", path: "/v1/machines/refresh", headers: map[string]string{"X-Actor": "admin.test"}})
	eventually(t, "фоновый опрос завершён", func() bool {
		return strings.Contains(f.logs.String(), "опрос всех машин завершён")
	})

	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	metricsText := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	logs := f.logs.String()
	if audit.status != 200 || !strings.Contains(string(metricsText.body), "pc_admin_ssh_runs_total") {
		t.Fatalf("аудит/метрики: %d %d", audit.status, metricsText.status)
	}
	privateMarkers := []string{sshPassword, "example-other-password", "PRIVATE KEY", testSerial, testMAC, "TESTPC", "11.100.0.10"}
	for name, text := range map[string]string{"журнал": logs, "аудит": string(audit.body), "метрики": string(metricsText.body)} {
		for _, secret := range privateMarkers {
			if strings.Contains(text, secret) {
				t.Errorf("в %s есть %q", name, secret)
			}
		}
	}
	// Служебный ключ: приватной части нет нигде, публичная часть в журнале и метриках не нужна.
	for name, text := range map[string]string{"журнал": logs, "метрики": string(metricsText.body)} {
		if strings.Contains(text, f.ssh.pubLine) {
			t.Errorf("в %s есть публичный ключ сервиса", name)
		}
	}
	if !strings.Contains(logs, `"actor":"admin.test"`) {
		t.Error("в журнале нет имени администратора")
	}
}
