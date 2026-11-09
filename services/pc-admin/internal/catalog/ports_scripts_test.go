package catalog

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// psStrings возвращает строки массива PowerShell вида $Name = @('a', 'b').
func psStrings(t *testing.T, script, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\$` + name + ` = @\((.*)\)\s*$`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("в скрипте нет массива $%s", name)
	}
	var out []string
	for _, s := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(m[1], -1) {
		out = append(out, s[1])
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = append([]string{}, a...), append([]string{}, b...)
	sort.Strings(a)
	sort.Strings(b)
	return strings.Join(a, "\x00") == strings.Join(b, "\x00")
}

// Защитный список скрипта port_close повторяет список сервиса (domain/portguard.go): расхождение делает проверку
// на машине слабее или строже проверки сервиса.
func TestPortClose_ProtectedListsMatchService(t *testing.T) {
	s := PortClose.Script
	if got := psStrings(t, s, "ProtectedServices"); !sameSet(got, domain.ProtectedServices) {
		t.Errorf("службы: скрипт %v, сервис %v", got, domain.ProtectedServices)
	}
	if got := psStrings(t, s, "ProtectedProcesses"); !sameSet(got, domain.ProtectedProcesses) {
		t.Errorf("процессы: скрипт %v, сервис %v", got, domain.ProtectedProcesses)
	}
	m := regexp.MustCompile(`(?m)^\$ProtectedPIDs = @\(([^)]*)\)`).FindStringSubmatch(s)
	if m == nil {
		t.Fatal("в скрипте нет $ProtectedPIDs")
	}
	var pids []int
	for _, p := range strings.Split(m[1], ",") {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			t.Fatalf("PID: %v", err)
		}
		pids = append(pids, n)
	}
	if len(pids) != len(domain.ProtectedPIDs) {
		t.Fatalf("PID: скрипт %v, сервис %v", pids, domain.ProtectedPIDs)
	}
	for i := range pids {
		if pids[i] != domain.ProtectedPIDs[i] {
			t.Errorf("PID: скрипт %v, сервис %v", pids, domain.ProtectedPIDs)
		}
	}
	kernel := regexp.MustCompile(`'([a-z]+/\d+)' = '([^']+)'`).FindAllStringSubmatch(
		regexp.MustCompile(`(?m)^\$KernelPortServices = @\{(.*)\}\s*$`).FindString(s), -1)
	if len(kernel) != len(domain.KernelPortServices) {
		t.Errorf("порты ядра: скрипт %v, сервис %v", kernel, domain.KernelPortServices)
	}
	for _, k := range kernel {
		if domain.KernelPortServices[k[1]] != k[2] {
			t.Errorf("порт ядра %s: скрипт %s, сервис %s", k[1], k[2], domain.KernelPortServices[k[1]])
		}
	}
	if !strings.Contains(s, "$port -eq 22") {
		t.Error("скрипт должен отказывать по tcp/22 (SSH управления)")
	}
}

// service_start отказывает по тому же списку служб, что и сервис.
func TestServiceStart_ProtectedListMatchesService(t *testing.T) {
	if got := psStrings(t, ServiceStart.Script, "ProtectedServices"); !sameSet(got, domain.ProtectedServices) {
		t.Errorf("службы: скрипт %v, сервис %v", got, domain.ProtectedServices)
	}
}

// Скрипты чтения портов и брандмауэра ничего не меняют и не собирают лишнего.
func TestPortsAndFirewallScripts_ReadOnly(t *testing.T) {
	banned := regexp.MustCompile(`(?i)\b(Set|Remove|New|Stop|Start|Restart|Enable|Disable|Add|Clear|Invoke|Out|Copy|Move|Rename)-(NetFirewall|Service|Process|Item|ItemProperty|Content|Expression|WebRequest|File|NetIPAddress|Variable\s+-Scope)\w*|` +
		`netsh\b|taskkill|sc\.exe|Stop-|Remove-|Set-Content|Out-File|\bWin32_Product\b|GetOwner|CommandLine|\.Path\b|\.MainModule|Get-LocalUser|Win32_LoggedOnUser|HKCU`)
	for _, c := range []Command{PortsListening, FirewallRules} {
		if m := banned.FindString(c.Script); m != "" {
			t.Errorf("%s содержит %q", c.Name, m)
		}
		if c.Kind != Read {
			t.Errorf("%s — команда чтения", c.Name)
		}
	}
	// Полный путь программы приходит со скриптом, но сервис оставляет только имя файла: см. TestProgramNameIsFileOnly
	// в domain и проверку ответа в httpapi.
}

// Остановка без -Force и только по имени из проверенных параметров: ни Invoke-Expression, ни подстановки в текст.
func TestWriteScripts_NoInjectionSurface(t *testing.T) {
	for _, c := range []Command{PortClose, ServiceStart} {
		if c.Kind != Write {
			t.Errorf("%s — команда записи", c.Name)
		}
		if strings.Contains(c.Script, "-Force") && strings.Contains(c.Script, "Stop-") {
			// -Force допустим только в чтении (например, Get-Process); у остановки его быть не должно.
			for _, line := range strings.Split(c.Script, "\n") {
				if strings.Contains(line, "Stop-") && strings.Contains(line, "-Force") {
					t.Errorf("%s: остановка с -Force: %s", c.Name, strings.TrimSpace(line))
				}
			}
		}
		if m := regexp.MustCompile(`(?i)Invoke-Expression|\biex\b|Start-Process|cmd\.exe|-EncodedCommand|\$\(\$P\.|"[^"\n]*\$P\.`).FindString(c.Script); m != "" {
			t.Errorf("%s содержит %q", c.Name, m)
		}
	}
	if !strings.Contains(PortClose.Script, "Stop-Service") && !strings.Contains(PortClose.Script, "Stop-Process") {
		t.Error("port_close должен останавливать службу или процесс")
	}
}

// Команды записи портов принимают только объявленные параметры и проверяют их форму.
func TestPortClose_Invoke(t *testing.T) {
	ok := map[string]string{ParamProtocol: "tcp", ParamPort: "3389", ParamExpectedProcess: "svchost", ParamAction: "stop_service", ParamServiceName: "TermService"}
	if _, err := PortClose.Invoke(ok); err != nil {
		t.Fatalf("корректные параметры: %v", err)
	}
	for name, mut := range map[string]func(map[string]string){
		"порт 0":          func(p map[string]string) { p[ParamPort] = "0" },
		"порт текстом":    func(p map[string]string) { p[ParamPort] = "80;calc" },
		"протокол":        func(p map[string]string) { p[ParamProtocol] = "icmp" },
		"процесс":         func(p map[string]string) { p[ParamExpectedProcess] = "a'; calc" },
		"действие":        func(p map[string]string) { p[ParamAction] = "kill" },
		"служба":          func(p map[string]string) { p[ParamServiceName] = "a b" },
		"лишний параметр": func(p map[string]string) { p["pid"] = "4" },
		"нет параметра":   func(p map[string]string) { delete(p, ParamPort) },
	} {
		p := map[string]string{}
		for k, v := range ok {
			p[k] = v
		}
		mut(p)
		if _, err := PortClose.Invoke(p); err == nil {
			t.Errorf("%s: параметры должны отклоняться", name)
		}
	}
	if _, err := ServiceStart.Invoke(map[string]string{ParamServiceName: "Spooler"}); err != nil {
		t.Errorf("service_start: %v", err)
	}
	for _, bad := range []string{"", "a b", "x;y", "Term*", strings.Repeat("a", 81)} {
		if _, err := ServiceStart.Invoke(map[string]string{ParamServiceName: bad}); err == nil {
			t.Errorf("service_start: имя %q должно отклоняться", bad)
		}
	}
}

// Свой срок и предел вывода у медленного firewall_rules, остальные команды — по умолчанию сервиса.
func TestCommands_Limits(t *testing.T) {
	if FirewallRules.Timeout == 0 || FirewallRules.Timeout > MaxCommandTimeout {
		t.Errorf("срок firewall_rules: %v (предел %v)", FirewallRules.Timeout, MaxCommandTimeout)
	}
	if FirewallRules.MaxOutput == 0 {
		t.Error("у firewall_rules должен быть свой предел вывода")
	}
	if PortsListening.Timeout > MaxCommandTimeout || PortClose.Timeout > MaxCommandTimeout {
		t.Error("сроки команд не должны превышать MaxCommandTimeout")
	}
}
