package catalog

import (
	"crypto/ed25519"
	"crypto/rand"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func newPublicKeyLine(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func TestCatalog_Commands(t *testing.T) {
	cmds := All()
	var names []string
	for _, c := range cmds {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "firewall_rules,install_service_key,onec_bases_apply,onec_bases_collect,onec_bases_remove,onec_bases_verify,onec_cleanup,onec_install_start,onec_job_status,onec_preflight,onec_stage,port_close,ports_listening,service_start,software_inventory,system_status" {
		t.Fatalf("команды каталога: %s", got)
	}
	for _, c := range []Command{SystemStatus, SoftwareInventory, PortsListening, FirewallRules, OnecPreflight, OnecJobStatus, OnecBasesCollect, OnecBasesVerify} {
		if c.Kind != Read {
			t.Errorf("%s — команда чтения", c.Name)
		}
	}
	for _, c := range []Command{InstallServiceKey, PortClose, ServiceStart, OnecStage, OnecInstallStart, OnecCleanup, OnecBasesApply, OnecBasesRemove} {
		if c.Kind != Write {
			t.Errorf("%s — команда записи", c.Name)
		}
	}
	for _, c := range cmds {
		if got, ok := Lookup(c.Name); !ok || got.Name != c.Name {
			t.Errorf("Lookup(%q)", c.Name)
		}
		if !strings.HasPrefix(c.Script, "# catalog:"+c.Name) {
			t.Errorf("%s: скрипт должен начинаться с метки «# catalog:%s»", c.Name, c.Name)
		}
		if !strings.Contains(c.Script, "param($P)") {
			t.Errorf("%s: скрипт получает параметры аргументом param($P)", c.Name)
		}
		if c.Description == "" {
			t.Errorf("%s: нет описания", c.Name)
		}
	}
	if _, ok := Lookup("произвольная_команда"); ok {
		t.Error("произвольной команды в каталоге быть не должно")
	}
}

func TestCatalog_SystemStatusDoesNotCollectPersonalData(t *testing.T) {
	// Скрипт чтения не должен собирать пользователей, процессы, файлы и переменные окружения.
	banned := regexp.MustCompile(`Get-Process|Win32_Process\b|UserName|Get-ChildItem|Get-LocalUser|Win32_LoggedOnUser|` +
		`Win32_UserAccount|quser|Get-Content|\$env:|Win32_Product`)
	if m := banned.FindString(SystemStatus.Script); m != "" {
		t.Errorf("system_status содержит %q", m)
	}
}

func TestInvoke_Parameters(t *testing.T) {
	good := newPublicKeyLine(t)
	inv, err := InstallServiceKey.Invoke(map[string]string{ParamPublicKey: good + " чужой-комментарий"})
	if err != nil {
		t.Fatal(err)
	}
	// Ключ нормализуется: комментарий заменён на pc-admin.
	if got := inv.Params[ParamPublicKey]; got != good+" pc-admin" {
		t.Errorf("нормализованный ключ: %q", got)
	}
	if _, err := SystemStatus.Invoke(nil); err != nil {
		t.Errorf("system_status без параметров: %v", err)
	}
	if _, err := SystemStatus.Invoke(map[string]string{"x": "y"}); err == nil {
		t.Error("неизвестный параметр должен отклоняться")
	}
	if _, err := InstallServiceKey.Invoke(nil); err == nil {
		t.Error("отсутствующий параметр должен отклоняться")
	}
}

func TestValidatePublicKey_CommentIsDropped(t *testing.T) {
	good := newPublicKeyLine(t)
	inv, err := InstallServiceKey.Invoke(map[string]string{ParamPublicKey: good + ` "; Remove-Item C:\ ; "`})
	if err != nil {
		t.Fatal(err)
	}
	if got := inv.Params[ParamPublicKey]; strings.Contains(got, "Remove-Item") || !strings.HasSuffix(got, " pc-admin") {
		t.Errorf("комментарий должен заменяться на pc-admin: %q", got)
	}
}

func TestValidatePublicKey_Rejects(t *testing.T) {
	good := newPublicKeyLine(t)
	blob := strings.Fields(good)[1]
	tests := map[string]string{
		"пусто":           "",
		"мусор":           "not a key",
		"другой_тип":      "ssh-rsa " + blob,
		"опции":           `command="calc" ` + good,
		"две_строки":      good + "\n" + good,
		"перевод_строки":  good + "\r\nssh-ed25519 AAAA",
		"битый_base64":    "ssh-ed25519 !!!!",
		"подмена_типа":    "ssh-ed25519 " + strings.Replace(blob, "AAAAC3NzaC1lZDI1NTE5", "AAAAB3NzaC1yc2E", 1),
		"слишком_длинный": good + " " + strings.Repeat("a", 300),
	}
	for name, v := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := InstallServiceKey.Invoke(map[string]string{ParamPublicKey: v})
			if err == nil {
				t.Fatalf("ключ %q должен быть отклонён", v)
			}
			if strings.Contains(err.Error(), "Remove-Item") {
				t.Error("значение параметра в тексте ошибки")
			}
		})
	}
}

// Ни один скрипт каталога не обращается к классу Win32_Product: его перечисление запускает
// переконфигурацию установленных MSI-пакетов, то есть меняет систему.
func TestCatalog_NoScriptUsesWin32Product(t *testing.T) {
	for _, c := range All() {
		if strings.Contains(strings.ToLower(c.Script), "win32_product") {
			t.Errorf("%s: скрипт использует Win32_Product", c.Name)
		}
	}
}

// software_inventory читает только ветки Uninstall в HKLM и ничего не пишет и не запускает.
func TestCatalog_SoftwareInventoryReadsOnlyUninstallKeys(t *testing.T) {
	s := SoftwareInventory.Script
	for _, want := range []string{
		`HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`,
		`HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("software_inventory не читает ветку %s", want)
		}
	}
	banned := regexp.MustCompile(`(?i)HKCU|HKEY_CURRENT_USER|UninstallString|InstallLocation|InstallSource|Set-ItemProperty|` +
		`New-Item|Remove-Item|Set-Content|Out-File|Start-Process|Invoke-Expression|Invoke-WebRequest|Get-Content|` +
		`Get-Process|Win32_Process\b|Get-LocalUser|Win32_LoggedOnUser|\$env:|Get-AppxPackage|msiexec`)
	if m := banned.FindString(s); m != "" {
		t.Errorf("software_inventory содержит %q", m)
	}
	if _, err := SoftwareInventory.Invoke(nil); err != nil {
		t.Errorf("software_inventory без параметров: %v", err)
	}
	if _, err := SoftwareInventory.Invoke(map[string]string{"x": "y"}); err == nil {
		t.Error("неизвестный параметр должен отклоняться")
	}
}
