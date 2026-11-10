package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// basesPC — поддельный ПК для прописывания баз: состояние файла списка и параметра в 1cestart.cfg, ответы скриптов
// apply/remove/verify. Скрипты настоящие тестируются отдельно (internal/catalog); здесь важен протокол с сервисом.
type basesPC struct {
	mu         sync.Mutex
	listSHA    string // хэш файла списка на «ПК» (пусто — файла нет)
	cfg        bool   // в 1cestart.cfg есть наш путь
	conflict   bool   // в 1cestart.cfg чужой общий список
	noPlatform bool   // папки conf нет
	drop       bool   // обрыв связи после отправки команды
	reply      string // готовый ответ apply вместо обычного
	gate       chan struct{}
	runs       map[string]int
	lastBases  string // параметр bases последнего apply
	lastSHA    string // параметр expected_sha256 последнего apply
	lastPath   string
	stdinKeys  map[string]bool // имена параметров, которые приходили в apply
	cur, max   atomic.Int64
}

func (p *basesPC) count(kind string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs[kind]
}

func (p *basesPC) set(f func(*basesPC)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

func (p *basesPC) handle(script string, params map[string]string) sshxtest.Reply {
	kind := "verify"
	switch {
	case strings.Contains(script, "# catalog:onec_bases_apply"):
		kind = "apply"
	case strings.Contains(script, "# catalog:onec_bases_remove"):
		kind = "remove"
	}
	p.mu.Lock()
	if p.runs == nil {
		p.runs = map[string]int{}
	}
	p.runs[kind]++
	drop, gate := p.drop, p.gate
	p.mu.Unlock()
	if kind != "verify" && drop {
		return sshxtest.Reply{Drop: true}
	}
	if kind == "apply" && gate != nil {
		n := p.cur.Add(1)
		for {
			m := p.max.Load()
			if n <= m || p.max.CompareAndSwap(m, n) {
				break
			}
		}
		<-gate
		p.cur.Add(-1)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := func(v any) sshxtest.Reply {
		b, _ := json.Marshal(v)
		return sshxtest.Reply{Stdout: []byte(noiseLine + string(b) + string(nl))}
	}
	switch kind {
	case "apply":
		p.lastBases, p.lastSHA, p.lastPath = params["bases"], params["expected_sha256"], params["list_path"]
		p.stdinKeys = map[string]bool{}
		for k := range params {
			p.stdinKeys[k] = true
		}
		if p.reply != "" {
			return sshxtest.Reply{Stdout: []byte(noiseLine + p.reply + string(nl))}
		}
		switch {
		case p.noPlatform:
			return out(map[string]any{"status": "no_platform"})
		case p.conflict:
			return out(map[string]any{"status": "common_list_conflict"})
		}
		changed := p.listSHA != params["expected_sha256"]
		cfgChanged := 0
		if !p.cfg {
			cfgChanged = 1
		}
		p.listSHA, p.cfg = params["expected_sha256"], true
		return out(map[string]any{"status": "ok", "list_sha256": p.listSHA, "list_changed": changed, "cfg_changed": cfgChanged,
			"cfg_ok": 1, "confs": 1, "users_can_read": true, "verified": true})
	case "remove":
		if p.noPlatform {
			return out(map[string]any{"status": "no_platform"})
		}
		had := p.listSHA != "" || p.cfg
		cfgChanged := 0
		if p.cfg {
			cfgChanged = 1
		}
		p.listSHA, p.cfg = "", false
		status := "ok"
		if !had {
			status = "not_applied"
		}
		return out(map[string]any{"status": status, "list_sha256": "", "list_changed": had, "cfg_changed": cfgChanged, "cfg_ok": 1,
			"confs": 1, "users_can_read": false, "verified": true})
	}
	path := params["list_path"]
	vals := []string{}
	if p.cfg {
		vals = append(vals, path)
	}
	if p.conflict {
		vals = []string{"D:/other/list.v8i"}
	}
	conf := func(arch string, exists bool) map[string]any {
		return map[string]any{"arch": arch, "root_exists": exists, "conf_exists": exists, "platform_versions": []string{"8.3.27.2342"},
			"cfg_exists": exists && len(vals) > 0, "cfg_readable": true, "cfg_size": 10, "cfg_sha256": "", "cfg_encoding": "utf8_bom",
			"cfg_eol": "crlf", "cfg_keys": []string{"CommonInfoBases"}, "common_info_bases": vals, "common_info_bases_lines": len(vals)}
	}
	return out(map[string]any{"confs": []any{conf("x64", false), conf("x86", false), conf("common", true)},
		"list": map[string]any{"exists": p.listSHA != "", "readable": true, "size": 100, "sha256": p.listSHA, "encoding": "utf8_bom", "users_can_read": true}})
}

// ---------------------------------------------------------------------------------------------------------------------

var basesKeySeq atomic.Int64

func bkey(kind string) map[string]string {
	return write(fmt.Sprintf("panel:onec-bases:%s:%d", kind, basesKeySeq.Add(1)))
}

// basesFixture — сервис с обменкой 1С, прописыванием баз и записью «all»; эталон 1С — updVersion.
func basesFixture(t *testing.T, o ...func(*fixtureOpts)) *fixture {
	t.Helper()
	opts := fixtureOpts{withOneC: true, withBases: true, writeMode: domain.WriteAll}
	for _, fn := range o {
		fn(&opts)
	}
	f := newFixtureOpts(t, opts)
	f.seedOnecReady(t)
	return f
}

// basesMachine — машина с актуальной платформой 1С.
func (f *fixture) basesMachine(t *testing.T, ip string) string {
	t.Helper()
	id := f.addMachine(t, ip)
	f.setInstalled(t, id, updVersion)
	return id
}

// catalogBase создаёт запись каталога и возвращает её id.
func (f *fixture) catalogBase(t *testing.T, name, srvr, ref string) string {
	t.Helper()
	r := f.do(t, call{method: "POST", path: "/v1/onec/bases", body: fmt.Sprintf(`{"name":%q,"srvr":%q,"ref":%q}`, name, srvr, ref), headers: bkey("catalog")})
	if r.status != 201 {
		t.Fatalf("создание базы каталога: %d %s", r.status, r.body)
	}
	return r.json(t)["id"].(string)
}

func (f *fixture) assign(t *testing.T, machineID string, baseIDs ...string) reply {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"base_ids": baseIDs})
	return f.do(t, call{method: "PUT", path: "/v1/machines/" + machineID + "/onec/bases/assigned", body: string(b), headers: bkey("assign")})
}

func (f *fixture) assigned(t *testing.T, machineID string) map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/machines/" + machineID + "/onec/bases/assigned"})
	if r.status != 200 {
		t.Fatalf("назначения: %d %s", r.status, r.body)
	}
	return r.json(t)
}

func (f *fixture) apply(t *testing.T, machineID string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + machineID + "/onec/bases/apply", headers: bkey("apply")})
}

func (f *fixture) removeBases(t *testing.T, machineID string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/machines/" + machineID + "/onec/bases/remove", headers: bkey("remove")})
}

func (f *fixture) verifyBases(t *testing.T, machineID string) reply {
	t.Helper()
	return f.do(t, call{method: "GET", path: "/v1/machines/" + machineID + "/onec/bases/verify", headers: map[string]string{"X-Actor": "admin.test"}})
}

func code(t *testing.T, r reply) string {
	t.Helper()
	return fmt.Sprint(r.json(t)["code"])
}

func TestBasesDeploy_AssignHashAndPending(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.81")
	a := f.catalogBase(t, "Бухгалтерия", "srv-1c:1541", "buh_main")
	b := f.catalogBase(t, "Зарплата", "srv-1c:1541", "zup")

	// До назначения: набора нет, хэша нет, состояние never, применять нечего.
	got := f.assigned(t, id)
	if got["deploy_state"] != "never" || got["set_hash"] != "" || len(got["bases"].([]any)) != 0 || got["blocked_reason"] != "no_assignments" {
		t.Fatalf("до назначения: %v", got)
	}
	r := f.assign(t, id, a, b)
	if r.status != 200 || len(r.json(t)["bases"].([]any)) != 2 {
		t.Fatalf("назначение: %d %s", r.status, r.body)
	}
	h1 := f.assigned(t, id)["set_hash"].(string)
	if len(h1) != 64 {
		t.Fatalf("хэш набора: %q", h1)
	}
	// Тот же набор в другом порядке — тот же хэш; другой набор — другой.
	f.assign(t, id, b, a)
	if h := f.assigned(t, id)["set_hash"]; h != h1 {
		t.Errorf("порядок назначения не должен менять хэш: %v ≠ %v", h, h1)
	}
	f.assign(t, id, a)
	if h := f.assigned(t, id)["set_hash"]; h == h1 {
		t.Error("другой набор — другой хэш")
	}
	f.assign(t, id, a, b)

	// Применили → applied; смена названия в каталоге → pending без обращения к ПК.
	if r := f.apply(t, id); r.status != 200 {
		t.Fatalf("применение: %d %s", r.status, r.body)
	}
	if st := f.assigned(t, id)["deploy_state"]; st != "applied" {
		t.Fatalf("после применения: %v", st)
	}
	runs := f.ssh.bpc.count("apply") + f.ssh.bpc.count("verify")
	if r := f.do(t, call{method: "PATCH", path: "/v1/onec/bases/" + a, body: `{"name":"Бухгалтерия (новая)"}`, headers: bkey("catalog-edit")}); r.status != 200 {
		t.Fatalf("правка каталога: %d %s", r.status, r.body)
	}
	if st := f.assigned(t, id)["deploy_state"]; st != "pending" {
		t.Errorf("после правки каталога ждём pending, получили %v", st)
	}
	if f.ssh.bpc.count("apply")+f.ssh.bpc.count("verify") != runs {
		t.Error("смена состояния не должна ходить на ПК")
	}
	// Снятие назначения у машины меняет набор → pending, а не drift.
	f.assign(t, id, b)
	if st := f.assigned(t, id)["deploy_state"]; st != "pending" {
		t.Errorf("после снятия базы: %v", st)
	}
	// Машина видна в обзоре с тем же состоянием, у обзора есть флаг bulk_running.
	list := f.do(t, call{method: "GET", path: "/v1/onec/bases/machines"}).json(t)
	items := list["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["deploy_state"] != "pending" || list["bulk_running"] != false {
		t.Errorf("обзор: %v", list)
	}
	if r := f.do(t, call{method: "GET", path: "/v1/onec/bases/machines?state=applied"}); len(r.json(t)["items"].([]any)) != 0 {
		t.Errorf("фильтр state=applied: %s", r.body)
	}
}

func TestBasesDeploy_DeleteAssignedBase_409(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.82")
	a := f.catalogBase(t, "База А", "srv-1c:1541", "a")
	f.assign(t, id, a)
	r := f.do(t, call{method: "DELETE", path: "/v1/onec/bases/" + a, headers: bkey("catalog-del")})
	if r.status != 409 || code(t, r) != "base_assigned" {
		t.Fatalf("удаление назначенной: %d %s", r.status, r.body)
	}
	f.assign(t, id)
	if r := f.do(t, call{method: "DELETE", path: "/v1/onec/bases/" + a, headers: bkey("catalog-del")}); r.status != 204 {
		t.Errorf("удаление после снятия: %d %s", r.status, r.body)
	}
}

func TestBasesDeploy_ApplyVerifyDriftRemove(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.83")
	a := f.catalogBase(t, "Бухгалтерия", "srv-1c:1541", "buh_main")
	f.assign(t, id, a)

	pv := f.do(t, call{method: "GET", path: "/v1/machines/" + id + "/onec/bases/preview"})
	if pv.status != 200 {
		t.Fatalf("предпросмотр: %d %s", pv.status, pv.body)
	}
	if f.ssh.bpc.count("apply")+f.ssh.bpc.count("verify") != 0 {
		t.Error("предпросмотр не должен ходить на ПК")
	}
	pvj := pv.json(t)
	if pvj["bases"] != float64(1) || !strings.Contains(pvj["content"].(string), "[Бухгалтерия]") || len(pvj["cfg_plan"].([]any)) < 3 {
		t.Errorf("предпросмотр: %s", pv.body)
	}

	r := f.apply(t, id)
	res := r.json(t)
	if r.status != 200 || res["verified"] != true || res["bases"] != float64(1) || res["list_changed"] != true || res["restart_required"] != true ||
		res["deploy_state"] != "applied" {
		t.Fatalf("применение: %d %s", r.status, r.body)
	}
	// На ПК ушёл тот же хэш, что показал предпросмотр, и только перечисленные параметры.
	f.ssh.bpc.mu.Lock()
	sent, keys := f.ssh.bpc.lastSHA, f.ssh.bpc.stdinKeys
	f.ssh.bpc.mu.Unlock()
	if sent != pvj["content_sha256"] {
		t.Errorf("хэш на ПК %q ≠ предпросмотр %v", sent, pvj["content_sha256"])
	}
	for k := range keys {
		if k != "list_path" && k != "bases" && k != "expected_sha256" {
			t.Errorf("лишний параметр команды: %s", k)
		}
	}
	// Повтор — ничего не изменилось.
	if again := f.apply(t, id).json(t); again["unchanged"] != true || again["list_changed"] != false {
		t.Errorf("повтор: %v", again)
	}
	// Проверка: совпало.
	v := f.verifyBases(t, id).json(t)
	if v["match"] != true || v["deploy_state"] != "applied" || v["reachable"] != true {
		t.Fatalf("проверка: %v", v)
	}
	// Дрейф: на ПК файл заменили.
	f.ssh.bpc.set(func(p *basesPC) { p.listSHA = strings.Repeat("c", 64) })
	v = f.verifyBases(t, id).json(t)
	if v["match"] != false || v["deploy_state"] != "drift" {
		t.Fatalf("дрейф: %v", v)
	}
	if st := f.assigned(t, id)["deploy_state"]; st != "drift" {
		t.Errorf("состояние после дрейфа: %v", st)
	}
	// Нет файла и параметра — тоже расхождение, проверка не падает.
	f.ssh.bpc.set(func(p *basesPC) { p.listSHA, p.cfg = "", false })
	if v = f.verifyBases(t, id).json(t); v["match"] != false {
		t.Errorf("нет файла: %v", v)
	}
	// Повторное применение лечит; откат убирает и сбрасывает состояние.
	if r := f.apply(t, id); r.status != 200 {
		t.Fatalf("применение после дрейфа: %d %s", r.status, r.body)
	}
	if rm := f.removeBases(t, id); rm.status != 200 || rm.json(t)["deploy_state"] != "never" {
		t.Fatalf("откат: %d %s", rm.status, rm.body)
	}
	f.ssh.bpc.mu.Lock()
	left := f.ssh.bpc.listSHA != "" || f.ssh.bpc.cfg
	f.ssh.bpc.mu.Unlock()
	if left {
		t.Error("после отката на ПК остался файл или параметр")
	}
	// Откат без применения — не ошибка.
	if rm := f.removeBases(t, id); rm.status != 200 || rm.json(t)["unchanged"] != true {
		t.Errorf("повторный откат: %d %s", rm.status, rm.body)
	}
}

func TestBasesDeploy_ApplyConditions(t *testing.T) {
	t.Run("защита записи", func(t *testing.T) {
		f := basesFixture(t, func(o *fixtureOpts) { o.writeMode = domain.WriteOff })
		id := f.basesMachine(t, "11.100.0.84")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		r := f.apply(t, id)
		if r.status != 403 || code(t, r) != "forbidden_by_guard" {
			t.Fatalf("%d %s", r.status, r.body)
		}
		if f.ssh.bpc.count("apply") != 0 {
			t.Error("при выключенной записи на ПК обращений нет")
		}
		if r := f.removeBases(t, id); r.status != 403 {
			t.Errorf("откат при выключенной записи: %d", r.status)
		}
		// Массовое применение — сразу 403, фоновая работа не запускается.
		b, _ := json.Marshal(map[string]any{"machine_ids": []string{id}})
		if r := f.do(t, call{method: "POST", path: "/v1/onec/bases/apply", body: string(b), headers: bkey("bulk")}); r.status != 403 {
			t.Errorf("массовое при выключенной записи: %d %s", r.status, r.body)
		}
	})
	t.Run("нет назначений", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.85")
		r := f.apply(t, id)
		if r.status != 409 || code(t, r) != "no_assignments" || f.ssh.bpc.count("apply") != 0 {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	t.Run("отключённые базы не считаются назначением", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.86")
		a := f.catalogBase(t, "А", "s:1541", "a")
		f.assign(t, id, a)
		f.do(t, call{method: "PATCH", path: "/v1/onec/bases/" + a, body: `{"enabled":false}`, headers: bkey("catalog-edit")})
		if r := f.apply(t, id); r.status != 409 || code(t, r) != "no_assignments" {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	t.Run("платформа не актуальна", func(t *testing.T) {
		f := basesFixture(t)
		id := f.addMachine(t, "11.100.0.87")
		f.setInstalled(t, id, "8.3.24.1667")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		r := f.apply(t, id)
		if r.status != 409 || code(t, r) != "platform_not_current" || f.ssh.bpc.count("apply") != 0 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		if got := f.assigned(t, id); got["blocked_reason"] != "platform_not_current" {
			t.Errorf("причина в обзоре: %v", got["blocked_reason"])
		}
	})
	t.Run("серверная ОС", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.88")
		f.ssh.mu.Lock()
		f.ssh.osName = "Microsoft Windows Server 2022 Standard"
		f.ssh.mu.Unlock()
		f.refresh(t, id)
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		if r := f.apply(t, id); r.status != 409 || code(t, r) != "server_os" {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	t.Run("чужой общий список", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.89")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		f.ssh.bpc.set(func(p *basesPC) { p.conflict = true })
		r := f.apply(t, id)
		if r.status != 409 || code(t, r) != "common_list_conflict" {
			t.Fatalf("%d %s", r.status, r.body)
		}
		if st := f.assigned(t, id); st["deploy_state"] != "blocked" || st["error_code"] != "common_list_conflict" {
			t.Errorf("состояние: %v", st)
		}
	})
	t.Run("нет платформы на ПК", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.90")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		f.ssh.bpc.set(func(p *basesPC) { p.noPlatform = true })
		if r := f.apply(t, id); r.status != 409 || code(t, r) != "no_platform" {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	t.Run("самопроверка не прошла", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.91")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		f.ssh.bpc.set(func(p *basesPC) {
			p.reply = `{"status":"ok","verified":false,"list_changed":true,"cfg_changed":1,"cfg_ok":0,"confs":1}`
		})
		r := f.apply(t, id)
		if r.status != 502 || code(t, r) != "write_failed" {
			t.Fatalf("%d %s", r.status, r.body)
		}
		if st := f.assigned(t, id)["deploy_state"]; st != "failed" {
			t.Errorf("состояние: %v", st)
		}
	})
	t.Run("отказ скрипта по хэшу", func(t *testing.T) {
		f := basesFixture(t)
		id := f.basesMachine(t, "11.100.0.92")
		f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
		f.ssh.bpc.set(func(p *basesPC) { p.reply = `{"status":"content_mismatch"}` })
		if r := f.apply(t, id); r.status != 502 || code(t, r) != "content_mismatch" {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
}

func TestBasesDeploy_OutcomeUnknown(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.93")
	f.assign(t, id, f.catalogBase(t, "А", "s:1541", "a"))
	f.ssh.bpc.set(func(p *basesPC) { p.drop = true })
	hdr := bkey("apply-drop")
	r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply", headers: hdr})
	if r.status != 504 || code(t, r) != "outcome_unknown" {
		t.Fatalf("обрыв: %d %s", r.status, r.body)
	}
	runs := f.ssh.bpc.count("apply")
	// Повтор с тем же ключом — тот же ответ без обращения к ПК.
	if again := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply", headers: hdr}); again.status != 504 {
		t.Errorf("повтор с ключом: %d", again.status)
	}
	if f.ssh.bpc.count("apply") != runs {
		t.Error("повтор с тем же ключом не должен ходить на ПК")
	}
	// Новый ключ — вслепую не применяем, пока машина не проверена.
	f.ssh.bpc.set(func(p *basesPC) { p.drop = false })
	r = f.apply(t, id)
	if r.status != 409 || code(t, r) != domain.UpdErrUnknownUnresolved || f.ssh.bpc.count("apply") != runs {
		t.Fatalf("слепой повтор: %d %s", r.status, r.body)
	}
	// Проверка снимает запрет: на ПК ничего нет → never, после чего применение работает.
	if v := f.verifyBases(t, id).json(t); v["deploy_state"] != "never" {
		t.Fatalf("проверка после обрыва: %v", v)
	}
	if r := f.apply(t, id); r.status != 200 {
		t.Fatalf("применение после проверки: %d %s", r.status, r.body)
	}
}

func TestBasesDeploy_Validation_StrictBodies(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.94")
	a := f.catalogBase(t, "А", "s:1541", "a")
	post := func(path, body string) reply {
		return f.do(t, call{method: "POST", path: path, body: body, headers: bkey("v")})
	}
	// Значения в теле не принимаются ни в каком виде.
	for name, c := range map[string]call{
		"apply с bases":   {method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply", body: `{"bases":[{"srvr":"x","ref":"y"}]}`},
		"apply с path":    {method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply", body: `{"list_path":"C:/x.v8i"}`},
		"remove с path":   {method: "POST", path: "/v1/machines/" + id + "/onec/bases/remove", body: `{"list_path":"C:/x.v8i"}`},
		"put с connect":   {method: "PUT", path: "/v1/machines/" + id + "/onec/bases/assigned", body: `{"base_ids":[],"connect":"Srvr=x"}`},
		"bulk с name":     {method: "POST", path: "/v1/onec/bases/assignments/bulk", body: `{"machine_ids":["` + id + `"],"add":["` + a + `"],"name":"x"}`},
		"bulk apply path": {method: "POST", path: "/v1/onec/bases/apply", body: `{"machine_ids":["` + id + `"],"path":"x"}`},
	} {
		c.headers = bkey("strict")
		if r := f.do(t, c); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Идентификаторы и пределы.
	over := make([]string, domain.MaxBasesBulk+1)
	for i := range over {
		over[i] = id
	}
	ob, _ := json.Marshal(map[string]any{"machine_ids": over, "add": []string{a}})
	for name, r := range map[string]reply{
		"не UUID":                       post("/v1/onec/bases/assignments/bulk", `{"machine_ids":["x"],"add":["`+a+`"]}`),
		"пустой список машин":           post("/v1/onec/bases/assignments/bulk", `{"machine_ids":[],"add":["`+a+`"]}`),
		"ни add ни remove":              post("/v1/onec/bases/assignments/bulk", `{"machine_ids":["`+id+`"]}`),
		"больше 50 машин":               post("/v1/onec/bases/assignments/bulk", string(ob)),
		"массовое применение > 50":      post("/v1/onec/bases/apply", `{"machine_ids":`+mustJSON(over)+`}`),
		"массовое: не UUID":             post("/v1/onec/bases/apply", `{"machine_ids":["zzz"]}`),
		"put: не UUID":                  f.do(t, call{method: "PUT", path: "/v1/machines/" + id + "/onec/bases/assigned", body: `{"base_ids":["zzz"]}`, headers: bkey("v")}),
		"apply: плохой id машины":       f.do(t, call{method: "POST", path: "/v1/machines/zzz/onec/bases/apply", headers: bkey("v")}),
		"preview: плохой id машины":     f.do(t, call{method: "GET", path: "/v1/machines/zzz/onec/bases/preview"}),
		"список: неизвестное состояние": f.do(t, call{method: "GET", path: "/v1/onec/bases/machines?state=weird"}),
	} {
		if r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// Неизвестная база и неизвестная машина — 404; ничего не назначено частично.
	unknown := "01890f4e-0000-7000-8000-000000000001"
	if r := f.assign(t, id, a, unknown); r.status != 404 {
		t.Errorf("неизвестная база: %d %s", r.status, r.body)
	}
	if n := len(f.assigned(t, id)["bases"].([]any)); n != 0 {
		t.Errorf("частичное назначение: %d", n)
	}
	if r := f.do(t, call{method: "PUT", path: "/v1/machines/" + unknown + "/onec/bases/assigned", body: `{"base_ids":[]}`, headers: bkey("v")}); r.status != 404 {
		t.Errorf("неизвестная машина: %d", r.status)
	}
	// Заголовки обязательны.
	if r := f.do(t, call{method: "PUT", path: "/v1/machines/" + id + "/onec/bases/assigned", body: `{"base_ids":[]}`}); r.status != 400 {
		t.Errorf("без заголовков: %d", r.status)
	}
	if r := f.do(t, call{method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply", headers: map[string]string{"X-Actor": "admin.test"}}); r.status != 400 {
		t.Errorf("без Idempotency-Key: %d", r.status)
	}
	if f.ssh.bpc.count("apply") != 0 {
		t.Error("отклонённые запросы не должны ходить на ПК")
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestBasesDeploy_IdempotentAssign(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.95")
	a := f.catalogBase(t, "А", "s:1541", "a")
	b, _ := json.Marshal(map[string]any{"base_ids": []string{a}})
	hdr := bkey("idem")
	c := call{method: "PUT", path: "/v1/machines/" + id + "/onec/bases/assigned", body: string(b), headers: hdr}
	r1, r2 := f.do(t, c), f.do(t, c)
	if r1.status != 200 || r2.status != 200 || string(r1.body) != string(r2.body) {
		t.Fatalf("повтор: %d %s / %d %s", r1.status, r1.body, r2.status, r2.body)
	}
	// Тот же ключ с другим телом — конфликт.
	c.body = `{"base_ids":[]}`
	if r := f.do(t, c); r.status != 409 {
		t.Errorf("другое тело под тем же ключом: %d %s", r.status, r.body)
	}
	// Одно назначение — одна запись аудита.
	n := 0
	for _, e := range f.audit(t) {
		if e["action"] == domain.ActionOneCBasesAssign && e["machine_id"] == id {
			n++
		}
	}
	if n != 1 {
		t.Errorf("записей аудита назначения: %d, ждём 1", n)
	}
}

func (f *fixture) audit(t *testing.T) []map[string]any {
	t.Helper()
	r := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	var out []map[string]any
	for _, it := range r.json(t)["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestBasesDeploy_BulkAssign(t *testing.T) {
	f := basesFixture(t)
	m1, m2 := f.basesMachine(t, "11.100.0.96"), f.basesMachine(t, "11.100.0.97")
	a, b := f.catalogBase(t, "А", "s:1541", "a"), f.catalogBase(t, "Б", "s:1541", "b")
	body := mustJSON(map[string]any{"machine_ids": []string{m1, m2, m1}, "add": []string{a, b}})
	r := f.do(t, call{method: "POST", path: "/v1/onec/bases/assignments/bulk", body: body, headers: bkey("bulk-assign")})
	res := r.json(t)
	if r.status != 200 || res["machines"] != float64(2) || res["added"] != float64(4) || res["removed"] != float64(0) {
		t.Fatalf("массовое назначение: %d %s", r.status, r.body)
	}
	for _, id := range []string{m1, m2} {
		if n := len(f.assigned(t, id)["bases"].([]any)); n != 2 {
			t.Errorf("у %s баз: %d", id, n)
		}
	}
	body = mustJSON(map[string]any{"machine_ids": []string{m1}, "remove": []string{b}})
	r = f.do(t, call{method: "POST", path: "/v1/onec/bases/assignments/bulk", body: body, headers: bkey("bulk-assign")})
	if res := r.json(t); r.status != 200 || res["removed"] != float64(1) || res["added"] != float64(0) {
		t.Fatalf("массовое снятие: %d %s", r.status, r.body)
	}
	if n := len(f.assigned(t, m1)["bases"].([]any)); n != 1 {
		t.Errorf("после снятия у m1: %d", n)
	}
	// Неизвестная машина — отказ целиком.
	body = mustJSON(map[string]any{"machine_ids": []string{m2, "01890f4e-0000-7000-8000-000000000002"}, "remove": []string{a}})
	if r := f.do(t, call{method: "POST", path: "/v1/onec/bases/assignments/bulk", body: body, headers: bkey("bulk-assign")}); r.status != 404 {
		t.Errorf("неизвестная машина: %d %s", r.status, r.body)
	}
	if n := len(f.assigned(t, m2)["bases"].([]any)); n != 2 {
		t.Errorf("частичное снятие у m2: %d", n)
	}
}

func TestBasesDeploy_BulkApply(t *testing.T) {
	f := basesFixture(t)
	gate := make(chan struct{})
	f.ssh.bpc.set(func(p *basesPC) { p.gate = gate })
	a := f.catalogBase(t, "А", "s:1541", "a")
	var ids []string
	for i := 0; i < 5; i++ {
		id := f.basesMachine(t, fmt.Sprintf("11.100.0.%d", 100+i))
		f.assign(t, id, a)
		ids = append(ids, id)
	}
	// Шестая — без назначений: получит blocked, на ПК не пойдёт.
	idle := f.basesMachine(t, "11.100.0.110")
	ids = append(ids, idle)

	body := mustJSON(map[string]any{"machine_ids": ids})
	r := f.do(t, call{method: "POST", path: "/v1/onec/bases/apply", body: body, headers: bkey("bulk-apply")})
	if r.status != 202 || r.json(t)["machines"] != float64(6) {
		t.Fatalf("запуск: %d %s", r.status, r.body)
	}
	// Пока идёт — повторный запуск отклоняется, обзор показывает bulk_running.
	if r2 := f.do(t, call{method: "POST", path: "/v1/onec/bases/apply", body: body, headers: bkey("bulk-apply")}); r2.status != 409 || code(t, r2) != "apply_in_progress" {
		t.Errorf("второй запуск: %d %s", r2.status, r2.body)
	}
	if l := f.do(t, call{method: "GET", path: "/v1/onec/bases/machines"}).json(t); l["bulk_running"] != true {
		t.Errorf("bulk_running: %v", l["bulk_running"])
	}
	// Ждём, пока заняты оба слота параллельности, и проверяем, что третий не стартовал.
	deadline := time.Now().Add(5 * time.Second)
	for f.ssh.bpc.cur.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if cur := f.ssh.bpc.cur.Load(); cur != 2 {
		t.Errorf("параллельно применяется %d, ждём 2 (предел)", cur)
	}
	close(gate)
	f.bases.Wait()
	if mx := f.ssh.bpc.max.Load(); mx > 2 {
		t.Errorf("превышен предел параллельности: %d", mx)
	}
	if n := f.ssh.bpc.count("apply"); n != 5 {
		t.Errorf("команд apply: %d, ждём 5 (по одной на машину с назначением)", n)
	}
	for _, id := range ids[:5] {
		if st := f.assigned(t, id)["deploy_state"]; st != "applied" {
			t.Errorf("%s: %v", id, st)
		}
	}
	if got := f.assigned(t, idle); got["deploy_state"] != "blocked" || got["error_code"] != "no_assignments" {
		t.Errorf("машина без назначений: %v", got)
	}
	// Новый запуск после завершения принимается.
	if r := f.do(t, call{method: "POST", path: "/v1/onec/bases/apply", body: mustJSON(map[string]any{"machine_ids": ids[:1]}), headers: bkey("bulk-apply")}); r.status != 202 {
		t.Errorf("запуск после завершения: %d %s", r.status, r.body)
	}
	f.bases.Wait()
}

func TestBasesDeploy_AfterInstall(t *testing.T) {
	f := basesFixture(t)
	withBases := f.basesMachine(t, "11.100.0.120")
	without := f.basesMachine(t, "11.100.0.121")
	f.assign(t, withBases, f.catalogBase(t, "А", "s:1541", "a"))
	who := remote.Who{Actor: "admin.test", Caller: "panel"}
	f.bases.AfterInstall(context.Background(), who, without)
	if f.ssh.bpc.count("apply") != 0 {
		t.Error("без назначенных баз после установки ничего не пишется")
	}
	f.bases.AfterInstall(context.Background(), who, withBases)
	if f.ssh.bpc.count("apply") != 1 || f.assigned(t, withBases)["deploy_state"] != "applied" {
		t.Errorf("автоприменение: запусков %d, состояние %v", f.ssh.bpc.count("apply"), f.assigned(t, withBases)["deploy_state"])
	}
	// Отказ применения (чужой список) состояние установки не затрагивает и не паникует.
	f.ssh.bpc.set(func(p *basesPC) { p.conflict = true })
	third := f.basesMachine(t, "11.100.0.122")
	f.assign(t, third, f.catalogBase(t, "Б", "s:1541", "b"))
	f.bases.AfterInstall(context.Background(), who, third)
	if st := f.assigned(t, third)["deploy_state"]; st != "blocked" {
		t.Errorf("отказ после установки: %v", st)
	}
	hasAuto := false
	for _, e := range f.audit(t) {
		if e["machine_id"] == withBases && strings.Contains(fmt.Sprint(e["detail"]), "автоматически") {
			hasAuto = true
		}
	}
	if !hasAuto {
		t.Error("в аудите нет пометки автоматического применения")
	}
}

func TestBasesDeploy_RolesAndAuth(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.123")
	for _, c := range []call{
		{method: "GET", path: "/v1/onec/bases/machines"},
		{method: "GET", path: "/v1/machines/" + id + "/onec/bases/assigned"},
		{method: "GET", path: "/v1/machines/" + id + "/onec/bases/preview"},
		{method: "POST", path: "/v1/machines/" + id + "/onec/bases/apply"},
	} {
		c.auth = "none"
		if r := f.do(t, c); r.status != 401 {
			t.Errorf("%s %s без токена: %d", c.method, c.path, r.status)
		}
	}
}

func TestBasesDeploy_NoSensitiveDataAndNoAssignee(t *testing.T) {
	f := basesFixture(t)
	id := f.basesMachine(t, "11.100.0.124")
	a := f.catalogBase(t, "СекретнаяБаза", "hidden-srv:1541", "hidden_ref")
	f.assign(t, id, a)
	f.apply(t, id)
	f.verifyBases(t, id)
	f.ssh.bpc.set(func(p *basesPC) { p.conflict = true })
	f.apply(t, id)
	f.removeBases(t, id)
	f.ssh.bpc.set(func(p *basesPC) { p.drop = true })
	f.apply(t, id)

	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	metrics := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	secrets := []string{"СекретнаяБаза", "hidden-srv", "hidden_ref", domain.DefaultCommonListPath, domain.StableBaseGUID("hidden-srv:1541", "hidden_ref")}
	for name, text := range map[string]string{"журнал": f.logs.String(), "аудит": string(audit.body), "метрики": string(metrics.body)} {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("в %s есть значение %q…", name, s[:4])
			}
		}
	}
	// Ответственного нет ни в одном ответе раздела.
	for _, path := range []string{"/v1/onec/bases/machines", "/v1/machines/" + id + "/onec/bases/assigned", "/v1/machines/" + id + "/onec/bases/preview"} {
		body := strings.ToLower(string(f.do(t, call{method: "GET", path: path}).body))
		for _, w := range []string{"assignee", "responsible", "ответствен"} {
			if strings.Contains(body, w) {
				t.Errorf("%s: в ответе есть %q", path, w)
			}
		}
	}
	// Аудит содержит действие, актёра и машину.
	found := map[string]bool{}
	for _, e := range f.audit(t) {
		if e["machine_id"] == id && e["actor"] == "admin.test" {
			found[fmt.Sprint(e["action"])] = true
		}
	}
	for _, act := range []string{domain.ActionOneCBasesAssign, domain.ActionOneCBasesApply, domain.ActionOneCBasesRemove} {
		if !found[act] {
			t.Errorf("в аудите нет действия %s", act)
		}
	}
}
