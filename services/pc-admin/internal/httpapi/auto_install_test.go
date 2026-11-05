package httpapi

import (
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// autoFixture — режим записи all, служебный ключ настроен, автоустановка включена.
func autoFixture(t *testing.T, o fixtureOpts) *fixture {
	t.Helper()
	o.writeMode, o.autoInstall = domain.WriteAll, true
	return newFixtureOpts(t, o)
}

func keyInstalled(f *fixture, t *testing.T, id string) bool {
	t.Helper()
	return f.machine(t, id)["ssh_key_installed"] == true
}

func TestAutoInstall_OnCreate(t *testing.T) {
	f := autoFixture(t, fixtureOpts{})
	if info := f.do(t, call{method: "GET", path: "/v1/info"}).json(t); info["auto_install_key"] != true {
		t.Fatalf("info.auto_install_key: %v", info)
	}
	id := f.addMachine(t, "11.100.0.10")
	eventually(t, "ключ установлен", func() bool { return keyInstalled(f, t, id) })

	// Установка по паролю, проверочный вход — по ключу; пароль после этого не нужен.
	if got := strings.Join(f.ssh.server().AuthMethods(), ","); got != "password,publickey" {
		t.Errorf("способы входа: %s", got)
	}
	want := []string{
		"machine.create/ok/<nil>",
		"machine.install_key/ok/автоматически при добавлении машины",
		"machine.install_key/ok/начато",
		"machine.install_key/ok/ключ установлен, вход по ключу проверен",
	}
	if got := f.auditActions(t, id); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("аудит:\n got %q\nwant %q", got, want)
	}
	if m := f.machine(t, id); m["online"] != true || m["ssh_host_key_pinned"] != true {
		t.Errorf("проверочный вход обновляет снимок и запоминает отпечаток: %v", m)
	}

	// Дальше — только ключ: пароль больше не пробуется.
	before := len(f.ssh.server().AuthMethods())
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Fatalf("опрос по ключу: %v", st)
	}
	for _, m := range f.ssh.server().AuthMethods()[before:] {
		if m != "publickey" {
			t.Errorf("после установки ключа вход по паролю: %v", f.ssh.server().AuthMethods())
		}
	}
}

func TestAutoInstall_SkipsReadOnlyAndDisabled(t *testing.T) {
	f := autoFixture(t, fixtureOpts{})
	r := f.create(t, "panel:m:ro-1", `{"name":"RO","ip":"11.100.0.20","read_only":true}`)
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	f.sync(t)
	if f.ssh.server().Connections() != 0 {
		t.Error("read_only: по SSH ходить нельзя")
	}

	off := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll}) // автоустановка выключена
	id := off.addMachine(t, "11.100.0.21")
	off.sync(t)
	if off.ssh.server().Connections() != 0 || keyInstalled(off, t, id) {
		t.Error("автоустановка выключена: машина не должна опрашиваться при добавлении")
	}
	if info := off.do(t, call{method: "GET", path: "/v1/info"}).json(t); info["auto_install_key"] != false {
		t.Errorf("info: %v", info)
	}
}

func TestAutoInstall_FailureKeepsMachine(t *testing.T) {
	f := autoFixture(t, fixtureOpts{serverPasswd: "example-different-password"}) // пароль сервиса не подходит
	id := f.addMachine(t, "11.100.0.10")
	f.sync(t)
	if keyInstalled(f, t, id) {
		t.Fatal("флаг не должен ставиться")
	}
	if f.do(t, call{method: "GET", path: "/v1/machines/" + id}).status != 200 {
		t.Error("неудача установки ключа не удаляет машину")
	}
	last := f.auditActions(t, id)
	if got := last[len(last)-1]; got != "machine.install_key/error/ssh_auth_failed" {
		t.Errorf("аудит: %q", last)
	}
}

func TestAutoInstall_ImportOnlyNewMachines(t *testing.T) {
	f := autoFixture(t, fixtureOpts{})
	existing := f.addMachine(t, "11.100.0.30")
	f.sync(t)
	eventually(t, "ключ у первой машины", func() bool { return keyInstalled(f, t, existing) })
	conns := f.ssh.server().Connections()

	csv := "name,ip,read_only\nA,11.100.0.30,\nB,11.100.0.31,\nC,11.100.0.32,\nD,11.100.0.33,true\n"
	dry := f.do(t, call{method: "POST", path: "/v1/machines/import?dry_run=true", body: csv, contentType: "text/csv", headers: write("panel:import:1")})
	if dry.status != 200 {
		t.Fatalf("dry_run: %d %s", dry.status, dry.body)
	}
	f.sync(t)
	if f.ssh.server().Connections() != conns {
		t.Fatal("dry_run не должен подключаться к машинам")
	}

	real := f.do(t, call{method: "POST", path: "/v1/machines/import", body: csv, contentType: "text/csv", headers: write("panel:import:2")})
	if real.status != 200 || real.json(t)["created"] != float64(3) || real.json(t)["skipped"] != float64(1) {
		t.Fatalf("импорт: %d %s", real.status, real.body)
	}
	list := f.do(t, call{method: "GET", path: "/v1/machines?limit=50"}).json(t)["items"].([]any)
	installed := map[string]bool{}
	for _, it := range list {
		m := it.(map[string]any)
		installed[m["name"].(string)] = false
	}
	eventually(t, "ключи у B и C", func() bool {
		n := 0
		for _, it := range f.do(t, call{method: "GET", path: "/v1/machines?limit=50"}).json(t)["items"].([]any) {
			m := it.(map[string]any)
			if m["ssh_key_installed"] == true {
				n++
			}
		}
		return n == 3 // первая + B + C; D read_only, A существовала
	})
	f.sync(t)
	for _, it := range f.do(t, call{method: "GET", path: "/v1/machines?limit=50"}).json(t)["items"].([]any) {
		m := it.(map[string]any)
		if m["name"] == "D" && m["ssh_key_installed"] == true {
			t.Error("read_only D: ключ ставить нельзя")
		}
	}
}

func TestAutoInstall_ReplayedCreateDoesNotInstallTwice(t *testing.T) {
	f := autoFixture(t, fixtureOpts{})
	body := `{"name":"PC-01","ip":"11.100.0.10"}`
	r := f.create(t, "panel:m:auto-replay", body)
	id, _ := r.json(t)["id"].(string)
	eventually(t, "ключ установлен", func() bool { return keyInstalled(f, t, id) })
	f.sync(t)
	conns := f.ssh.server().Connections()
	if again := f.create(t, "panel:m:auto-replay", body); again.status != 201 {
		t.Fatalf("повтор: %d", again.status)
	}
	f.sync(t)
	if f.ssh.server().Connections() != conns {
		t.Error("повтор с тем же ключом идемпотентности не должен запускать установку снова")
	}
}
