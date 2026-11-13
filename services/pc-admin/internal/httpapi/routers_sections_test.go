package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

const (
	rtIfaceOut  = "0 R name=ether1 type=ether mtu=1500 rx-byte=100 tx-byte=200 rx-packet=1 tx-packet=2\n1 X name=ether2 type=ether mtu=1500\n"
	rtConfigV1  = "# 2026-11-12 10:00:00 by RouterOS 7.14.3\n/ip address\nadd address=192.0.2.1/24 interface=ether1\n"
	rtConfigV2  = "# 2026-11-12 11:00:00 by RouterOS 7.14.3\n/ip address\nadd address=192.0.2.1/24 interface=ether1\nadd address=192.0.2.2/24 interface=ether2\n"
	rtLogSecret = "12:00:01 system,info user-example logged in from 192.0.2.99 via ssh"
)

func (f *fixture) rrefresh(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/refresh", headers: write(rkey("refresh"))})
}

func (f *fixture) rsnapshot(t *testing.T, id string) reply {
	t.Helper()
	return f.do(t, call{method: "POST", path: "/v1/routers/" + id + "/config/snapshot", headers: write(rkey("snapshot"))})
}

func actorGet(path string) call {
	return call{method: "GET", path: path, headers: map[string]string{"X-Actor": "admin.test"}}
}

func TestRoutersRefresh_SectionsAndReads(t *testing.T) {
	f := newFixture(t)
	f.rt.setOutput(routeros.SectionCommands(false)[0], sshxtest.Reply{Stdout: []byte(rtIfaceOut)})
	id := f.rcreate(t, "198.51.100.210", rtGoodPW)
	r := f.rrefresh(t, id)
	if r.status != 200 {
		t.Fatalf("обновление: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["result"] == nil || m["clients"] != float64(3) {
		t.Fatalf("устройства собираются как при сборе: %s", r.body)
	}
	secs, _ := m["sections"].([]any)
	if len(secs) != 11 {
		t.Fatalf("итоги разделов: %s", r.body)
	}
	// Нераспознанные раздел-команды у поддельного роутера дают «bad command name» → failed; interfaces — ok.
	var ifaceOK bool
	for _, s := range secs {
		if e := s.(map[string]any); e["section"] == "interfaces" && e["state"] == "ok" {
			ifaceOK = true
		}
	}
	if !ifaceOK {
		t.Fatalf("interfaces должен быть ok: %s", r.body)
	}

	list := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/sections"})
	if list.status != 200 || len(items(t, list)) == 0 {
		t.Fatalf("список разделов: %d %s", list.status, list.body)
	}
	d := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/sections/interfaces"})
	if d.status != 200 {
		t.Fatalf("раздел: %d %s", d.status, d.body)
	}
	dm := d.json(t)
	rows := dm["data"].(map[string]any)["interfaces"].([]any)
	if dm["state"] != "ok" || len(rows) != 2 || rows[0].(map[string]any)["name"] != "ether1" || rows[0].(map[string]any)["running"] != true ||
		rows[1].(map[string]any)["disabled"] != true {
		t.Fatalf("данные раздела: %s", d.body)
	}
	if bad := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/sections/nope"}); bad.status != http.StatusBadRequest {
		t.Fatalf("неизвестный раздел: %d %s", bad.status, bad.body)
	}
	// Роутера нет.
	if nf := f.do(t, call{method: "GET", path: "/v1/routers/0192c3a4-5b6c-7d8e-9f00-112233445566/sections"}); nf.status != 404 {
		t.Fatalf("нет роутера: %d", nf.status)
	}
	// Аудит: действие обновления есть, данных нет.
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=20"})
	if acts := auditActions(t, audit); !strings.Contains(acts, "router_refresh:ok") {
		t.Fatalf("аудит: %s", acts)
	}
	if strings.Contains(string(audit.body), "ether1") {
		t.Fatalf("данные раздела попали в аудит: %s", audit.body)
	}
	// Защита от повторного входа: сразу же второе обновление — 429.
	if again := f.rrefresh(t, id); again.status != 429 {
		t.Fatalf("повтор: %d %s", again.status, again.body)
	}
}

func TestRoutersRefresh_NoPassword(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.211", "")
	r := f.rrefresh(t, id)
	if r.status != 409 || r.json(t)["code"] != "router_no_password" {
		t.Fatalf("без пароля: %d %s", r.status, r.body)
	}
	if n := f.rt.server().Connections(); n != 0 {
		t.Fatalf("подключений %d", n)
	}
}

func TestRoutersConfig_SnapshotListDiffDownload(t *testing.T) {
	f := newFixture(t)
	f.rt.setOutput("/export hide-sensitive", sshxtest.Reply{Stdout: []byte(rtConfigV1)})
	id := f.rcreate(t, "198.51.100.212", rtGoodPW)
	r := f.rsnapshot(t, id)
	if r.status != 200 {
		t.Fatalf("снимок: %d %s", r.status, r.body)
	}
	m := r.json(t)
	v1 := m["version"].(map[string]any)
	if m["changed"] != true || m["error_code"] != nil || v1["reason"] != "manual" || v1["id"] == nil {
		t.Fatalf("ответ: %s", r.body)
	}
	// Тот же текст (другой заголовок) — новой версии нет.
	f.rt.advance(2 * time.Minute)
	f.rt.setOutput("/export hide-sensitive", sshxtest.Reply{Stdout: []byte(strings.Replace(rtConfigV1, "10:00:00", "10:05:00", 1))})
	r2 := f.rsnapshot(t, id)
	if r2.status != 200 || r2.json(t)["changed"] != false {
		t.Fatalf("без изменений: %d %s", r2.status, r2.body)
	}
	// Изменённая конфигурация — вторая версия.
	f.rt.advance(2 * time.Minute)
	f.rt.setOutput("/export hide-sensitive", sshxtest.Reply{Stdout: []byte(rtConfigV2)})
	r3 := f.rsnapshot(t, id)
	if r3.status != 200 || r3.json(t)["changed"] != true {
		t.Fatalf("новая версия: %d %s", r3.status, r3.body)
	}
	v2 := r3.json(t)["version"].(map[string]any)

	list := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/snapshots"})
	its := items(t, list)
	if len(its) != 2 || its[0]["id"] != v2["id"] || list.json(t)["keep"] != float64(20) {
		t.Fatalf("список версий: %s", list.body)
	}
	if strings.Contains(string(list.body), "192.0.2") {
		t.Fatalf("список версий не должен содержать текст: %s", list.body)
	}
	one := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/snapshots/" + idStr(v2["id"])})
	if one.status != 200 || !strings.Contains(one.json(t)["content"].(string), "192.0.2.2/24") {
		t.Fatalf("версия: %d %s", one.status, one.body)
	}
	diff := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/diff?from=" + idStr(v1["id"]) + "&to=" + idStr(v2["id"])})
	dm := diff.json(t)
	if diff.status != 200 || dm["added"] != float64(1) || dm["removed"] != float64(0) || !strings.Contains(dm["text"].(string), "+ add address=192.0.2.2/24") {
		t.Fatalf("дифф: %d %s", diff.status, diff.body)
	}
	if nf := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/snapshots/999999"}); nf.status != 404 {
		t.Fatalf("нет версии: %d %s", nf.status, nf.body)
	}

	// Скачивание: вложение, имя без адреса и названия, запись в аудите.
	dl := f.do(t, actorGet("/v1/routers/"+id+"/config/snapshots/"+idStr(v2["id"])+"/download"))
	if dl.status != 200 || !strings.HasPrefix(dl.header.Get("Content-Type"), "text/plain") ||
		!strings.HasPrefix(dl.header.Get("Content-Disposition"), `attachment; filename="router-config-`) || !strings.Contains(string(dl.body), "192.0.2.2/24") {
		t.Fatalf("скачивание: %d %v %s", dl.status, dl.header, dl.body)
	}
	if cd := dl.header.Get("Content-Disposition"); strings.Contains(cd, "198.51.100") || strings.Contains(cd, "example") {
		t.Fatalf("имя файла выдаёт данные роутера: %s", cd)
	}
	if nox := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/snapshots/" + idStr(v2["id"]) + "/download"}); nox.status != 400 {
		t.Fatalf("без X-Actor: %d", nox.status)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=30"})
	acts := auditActions(t, audit)
	if !strings.Contains(acts, "router_config_download:ok") || !strings.Contains(acts, "router_config_snapshot:ok") {
		t.Fatalf("аудит: %s", acts)
	}
	if strings.Contains(string(audit.body), "192.0.2") {
		t.Fatalf("конфигурация попала в аудит: %s", audit.body)
	}
}

func TestRoutersConfig_DiffTooLarge(t *testing.T) {
	f := newFixture(t)
	id := f.rcreate(t, "198.51.100.213", rtGoodPW)
	var a, b strings.Builder
	for i := 0; i < 2500; i++ {
		a.WriteString("add a" + idStr(float64(i)) + "\n")
		b.WriteString("add b" + idStr(float64(i)) + "\n")
	}
	f.rt.setOutput("/export hide-sensitive", sshxtest.Reply{Stdout: []byte(a.String())})
	v1 := f.rsnapshot(t, id).json(t)["version"].(map[string]any)
	f.rt.advance(2 * time.Minute)
	f.rt.setOutput("/export hide-sensitive", sshxtest.Reply{Stdout: []byte(b.String())})
	v2 := f.rsnapshot(t, id).json(t)["version"].(map[string]any)
	r := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/config/diff?from=" + idStr(v1["id"]) + "&to=" + idStr(v2["id"])})
	if r.status != 422 || r.json(t)["code"] != "config_diff_too_large" {
		t.Fatalf("слишком большой дифф: %d %s", r.status, r.body)
	}
}

func TestRoutersLog_NotStored(t *testing.T) {
	f := newFixture(t)
	f.rt.setOutput("/log print without-paging", sshxtest.Reply{Stdout: []byte(rtLogSecret + "\n12:00:02 system,info second line\n")})
	f.rt.setOutput(`/log print without-paging where topics~"system"`, sshxtest.Reply{Stdout: []byte(rtLogSecret + "\n")})
	id := f.rcreate(t, "198.51.100.214", rtGoodPW)

	r := f.do(t, actorGet("/v1/routers/"+id+"/log?lines=1"))
	m := r.json(t)
	if r.status != 200 || len(m["lines"].([]any)) != 1 || m["lines"].([]any)[0] != "12:00:02 system,info second line" || m["error_code"] != nil ||
		len(m["topics"].([]any)) == 0 {
		t.Fatalf("журнал: %d %s", r.status, r.body)
	}
	f.rt.advance(2 * time.Minute)
	t2 := f.do(t, actorGet("/v1/routers/"+id+"/log?topic=system"))
	if t2.status != 200 || len(t2.json(t)["lines"].([]any)) != 1 {
		t.Fatalf("журнал по теме: %d %s", t2.status, t2.body)
	}
	for path, want := range map[string]int{"/log?lines=0": 400, "/log?lines=1001": 400, "/log?topic=%22x": 400} {
		if bad := f.do(t, actorGet("/v1/routers/"+id+path)); bad.status != want {
			t.Fatalf("%s: %d %s", path, bad.status, bad.body)
		}
	}
	if nox := f.do(t, call{method: "GET", path: "/v1/routers/" + id + "/log"}); nox.status != 400 {
		t.Fatalf("без X-Actor: %d", nox.status)
	}

	// Строки журнала не попадают ни в аудит, ни в журнал сервиса, ни в метрики.
	audit := f.do(t, call{method: "GET", path: "/v1/audit?machine_id=" + id + "&limit=30"})
	if !strings.Contains(auditActions(t, audit), "router_log_view:ok") {
		t.Fatalf("аудит: %s", audit.body)
	}
	for _, leak := range []string{"192.0.2.99", "second line", "logged in"} {
		if strings.Contains(string(audit.body), leak) || strings.Contains(f.logs.String(), leak) {
			t.Fatalf("строка журнала роутера утекла: %q", leak)
		}
	}
	if mt := string(f.do(t, call{method: "GET", path: "/metrics", auth: "none"}).body); strings.Contains(mt, "192.0.2.99") || strings.Contains(mt, "second line") {
		t.Fatal("строка журнала роутера попала в метрики")
	}
}

func TestRoutersRefreshBatch(t *testing.T) {
	f := newFixture(t)
	id1 := f.rcreate(t, "198.51.100.215", rtGoodPW)
	id2 := f.rcreate(t, "198.51.100.216", "")
	r := f.do(t, call{method: "POST", path: "/v1/routers/refresh", body: jsonOf(t, map[string]any{"ids": []string{id1, id2}}), headers: write(rkey("rbatch"))})
	if r.status != http.StatusAccepted {
		t.Fatalf("пачка: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["accepted"] != float64(1) || m["skipped_no_password"] != float64(1) {
		t.Fatalf("принято: %s", r.body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s := f.do(t, call{method: "GET", path: "/v1/routers/refresh"})
		if sm := s.json(t); s.status == 200 && sm["running"] == false {
			if sm["kind"] != "refresh" {
				t.Fatalf("вид пачки: %s", s.body)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("пачка обновлений не завершилась")
}

func idStr(v any) string {
	switch x := v.(type) {
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	}
	return ""
}
