package httpapi

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

// rawDB открывает вторую связь с файлом базы фикстуры: тесты читают и правят столбец
// ssh_password напрямую, минуя хранилище.
func (f *fixture) rawDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.dbPath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// rawPassword — что лежит в столбце ssh_password; set == false — NULL.
func (f *fixture) rawPassword(t *testing.T, id string) (value string, set bool) {
	t.Helper()
	var v sql.NullString
	if err := f.rawDB(t).QueryRow("SELECT ssh_password FROM machines WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String, v.Valid
}

func TestSecrets_PasswordStoredEncrypted(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true})
	id := f.addMachinePw(t, "11.100.0.11", sshPassword)
	raw, set := f.rawPassword(t, id)
	if !set || !secretbox.IsSealed(raw) || strings.Contains(raw, sshPassword) {
		t.Fatalf("в базе не шифртекст: %q", raw)
	}
	// Шифрованный пароль работает при входе, а в ответах его нет.
	if r := f.refresh(t, id); r.json(t)["online"] != true {
		t.Fatalf("опрос с шифрованным паролем: %d %s", r.status, r.body)
	}
	if m := f.machine(t, id); m["ssh_password_set"] != true || strings.Contains(f.machineBody(t, id), raw) {
		t.Errorf("ответ: %v", m)
	}
}

func TestSecrets_NoKey_PasswordRejected(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noSecretKey: true})
	r := f.create(t, "panel:nokey:1", fmt.Sprintf(`{"name":"PC-1","ip":"11.100.0.11","%s":"%s"}`, pwName, sshPassword))
	body := r.json(t)
	if r.status != 400 || body["code"] != "validation_failed" ||
		!strings.Contains(r.json(t)["detail"].(string), "PC_ADMIN_SECRET_KEY") {
		t.Fatalf("создание с паролем без ключа: %d %s", r.status, r.body)
	}
	if strings.Contains(string(r.body), sshPassword) {
		t.Error("пароль в тексте ошибки")
	}
	if list := f.do(t, call{method: "GET", path: "/v1/machines"}); strings.Contains(string(list.body), "11.100.0.11") {
		t.Error("машина создана, хотя пароль отклонён")
	}

	// Без пароля машина создаётся, PATCH пароля отклоняется, сброс разрешён.
	id := f.addMachine(t, "11.100.0.12")
	patch := f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, headers: write("panel:nokey:2"),
		body: `{"password":"` + sshPassword + `"}`})
	if patch.status != 400 || patch.json(t)["code"] != "validation_failed" {
		t.Errorf("PATCH пароля без ключа: %d %s", patch.status, patch.body)
	}
	reset := f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, headers: write("panel:nokey:3"), body: `{"password":""}`})
	if reset.status != 200 {
		t.Errorf("сброс пароля без ключа: %d %s", reset.status, reset.body)
	}
	// Вход по общему паролю окружения не затронут.
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Errorf("опрос общим паролем: %v", st)
	}
}

func TestSecrets_LegacyPlaintext_ReadyzWarnsAndStillWorks(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noSecretKey: true, noPassword: true})
	id := f.addMachine(t, "11.100.0.11")
	if _, err := f.rawDB(t).Exec("UPDATE machines SET ssh_password = ? WHERE id = ?", sshPassword, id); err != nil {
		t.Fatal(err)
	}
	// Без ключа старое значение остаётся рабочим: вход по нему идёт.
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Fatalf("опрос по старому паролю без ключа: %v", st)
	}
	ready := f.do(t, call{method: "GET", path: "/readyz", auth: "none"})
	var found bool
	if ready.status != 200 || ready.json(t)["status"] != "ok" {
		t.Fatalf("/readyz: %d %s", ready.status, ready.body)
	}
	for _, c := range ready.json(t)["checks"].([]any) {
		m := c.(map[string]any)
		if m["name"] == "secrets" {
			found = m["ok"] == true && strings.Contains(m["detail"].(string), "1 шт.")
		}
	}
	if !found {
		t.Errorf("в /readyz нет предупреждения о паролях открытым текстом: %s", ready.body)
	}
	if strings.Contains(string(ready.body), sshPassword) {
		t.Error("пароль в /readyz")
	}
}

func TestSecrets_UnreadableCiphertext_NoPanicNoLogin(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true})
	id := f.addMachinePw(t, "11.100.0.11", sshPassword)
	// Подмена: правильный формат, но не наш шифртекст.
	fake := secretbox.Prefix + base64.StdEncoding.EncodeToString(make([]byte, 40))
	if _, err := f.rawDB(t).Exec("UPDATE machines SET ssh_password = ? WHERE id = ?", fake, id); err != nil {
		t.Fatal(err)
	}
	before := f.ssh.server().Connections()
	r := f.refresh(t, id)
	if r.status != 409 || f.ssh.server().Connections() != before {
		t.Errorf("повреждённый шифртекст: %d %s, соединений %d", r.status, r.body, f.ssh.server().Connections()-before)
	}
	if !strings.Contains(f.logs.String(), `"error_code":"secret_invalid"`) {
		t.Error("в журнале нет кода причины")
	}
	if strings.Contains(f.logs.String(), fake) {
		t.Error("шифртекст в журнале")
	}
}

func TestSecrets_ErasedAfterInstallKey(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll, noPassword: true})
	id := f.addMachinePw(t, "11.100.0.11", sshPassword)
	rawBefore, set := f.rawPassword(t, id)
	if !set {
		t.Fatal("пароль не сохранён")
	}
	r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
	if r.status != 200 {
		t.Fatalf("install-key: %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["ssh_key_installed"] != true || m["ssh_password_set"] != false {
		t.Errorf("после установки: %v", m)
	}
	if raw, set := f.rawPassword(t, id); set || raw != "" {
		t.Errorf("пароль не стёрт: %q", raw)
	}
	got := strings.Join(f.auditActions(t, id), "|")
	if !strings.Contains(got, "machine.install_key/ok/пароль машины стёрт после установки ключа") {
		t.Errorf("в аудите нет факта стирания: %s", got)
	}
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	for name, text := range map[string]string{"аудит": string(audit.body), "журнал": f.logs.String()} {
		for _, s := range []string{sshPassword, rawBefore} {
			if strings.Contains(text, s) {
				t.Errorf("в %s есть значение пароля или шифртекст", name)
			}
		}
	}
	// Дальше вход по ключу; пароль не нужен.
	if st := f.refresh(t, id).json(t); st["online"] != true {
		t.Errorf("опрос по ключу: %v", st)
	}
}

func TestSecrets_NotErasedWhenKeyVerificationFails(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{writeMode: domain.WriteAll, noPassword: true})
	f.ssh.setInstall("noauth")
	id := f.addMachinePw(t, "11.100.0.11", sshPassword)
	rawBefore, _ := f.rawPassword(t, id)

	r := f.installKey(t, id, "panel:m:"+id+":install-key:1")
	if r.status != 502 {
		t.Fatalf("проверочный вход: %d %s", r.status, r.body)
	}
	if raw, set := f.rawPassword(t, id); !set || raw != rawBefore {
		t.Error("пароль стёрт или изменён при неудачной проверке по ключу")
	}
	if m := f.machine(t, id); m["ssh_key_installed"] != false || m["ssh_password_set"] != true {
		t.Errorf("машина после неудачи: %v", m)
	}
	// Повтор после починки проходит и тогда стирает.
	f.ssh.setInstall("")
	if again := f.installKey(t, id, "panel:m:"+id+":install-key:2"); again.status != 200 || again.json(t)["ssh_password_set"] != false {
		t.Errorf("повтор: %d %s", again.status, again.body)
	}
}

func TestLogs_NoPassword(t *testing.T) {
	f := newFixtureOpts(t, fixtureOpts{noPassword: true})
	id := f.addMachinePw(t, "11.100.0.11", sshPassword)
	raw, _ := f.rawPassword(t, id)
	f.do(t, call{method: "GET", path: "/v1/machines"})
	f.do(t, call{method: "PATCH", path: "/v1/machines/" + id, headers: write("panel:logs:1"), body: `{"password":"` + sshPassword + `"}`})
	f.refresh(t, id)
	audit := f.do(t, call{method: "GET", path: "/v1/audit?limit=200"})
	list := f.do(t, call{method: "GET", path: "/v1/machines"})
	metricsText := f.do(t, call{method: "GET", path: "/metrics", auth: "none"})
	for name, text := range map[string]string{"журнал": f.logs.String(), "аудит": string(audit.body),
		"список": string(list.body), "метрики": string(metricsText.body)} {
		for _, s := range []string{sshPassword, raw, secretbox.Prefix} {
			if strings.Contains(text, s) {
				t.Errorf("в %s есть пароль или шифртекст (%q)", name, s[:min(len(s), 3)])
			}
		}
	}
}
