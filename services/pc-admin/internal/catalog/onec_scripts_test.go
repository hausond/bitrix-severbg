package catalog

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

var onecScripts = []Command{OnecPreflight, OnecStage, OnecInstallStart, OnecJobStatus, OnecCleanup}

func sha(c byte) string { return strings.Repeat(string(c), 64) }

func goodFiles() []domain.ManifestFile {
	return []domain.ManifestFile{
		{RelPath: "1CEnterprise 8 (x86-64).msi", Size: 1000, SHA256: sha('a')},
		{RelPath: "1049.mst", Size: 10, SHA256: sha('b')},
		{RelPath: "sub dir/Data1.cab", Size: 5, SHA256: sha('c')},
	}
}

func goodAccess() ShareAccess {
	return ShareAccess{Host: "11.100.0.1", Share: "exchange", Path: "Версии 1с/8.3.27.2342", User: "reader", Domain: ".", Password: "example-pw-1"}
}

// Скрипты записи и чтения не подставляют параметры в текст и не запускают произвольных команд.
func TestOnecScripts_NoInjectionSurface(t *testing.T) {
	banned := regexp.MustCompile(`(?i)Invoke-Expression|\biex\b|cmd\.exe|-EncodedCommand|Restart-Computer|Stop-Computer|shutdown|` +
		`Win32_Product|schtasks|Register-ScheduledTask|New-Service|\$\(\$P\.|"[^"\n]*\$P\.|Write-Host|Write-Output|Write-Verbose`)
	for _, c := range onecScripts {
		if m := banned.FindString(c.Script); m != "" {
			t.Errorf("%s содержит %q", c.Name, m)
		}
		if !strings.Contains(c.Script, "$ErrorActionPreference = 'Stop'") {
			t.Errorf("%s: нет $ErrorActionPreference = 'Stop'", c.Name)
		}
	}
	// Start-Process допустим только в оболочке задачи (run.ps1: msiexec с фиксированными аргументами).
	for _, c := range onecScripts {
		if strings.Contains(c.Script, "Start-Process") {
			t.Errorf("%s запускает процесс: допустимо только в run.ps1", c.Name)
		}
	}
}

// Учётная запись обменки: временное подключение, снятие в finally, пароль не в выводе и не в тексте ошибок.
func TestOnecStage_SecretHandling(t *testing.T) {
	s := OnecStage.Script
	for _, want := range []string{"New-SmbMapping", "-Persistent $false", "Remove-SmbMapping", "finally", "$P.password = $null"} {
		if !strings.Contains(s, want) {
			t.Errorf("onec_stage: нет %q", want)
		}
	}
	if m := regexp.MustCompile(`(?i)net\s+use|cmdkey|-Credential|ConvertTo-SecureString|\$pw[^\n]*(Result|throw)|throw[^\n]*\$pw`).FindString(s); m != "" {
		t.Errorf("onec_stage: недопустимое обращение с паролем: %q", m)
	}
	if !strings.Contains(s, "Get-FileHash") || !strings.Contains(s, "hash_mismatch") {
		t.Error("onec_stage должен сверять sha256 каждого файла")
	}
}

// Оболочка задачи: ASCII (читается Windows PowerShell 5.1 без метки BOM), фиксированные аргументы msiexec, без перезагрузки.
func TestOnecRun_Fixed(t *testing.T) {
	s := OnecRunScript()
	for i := 0; i < len(s); i++ {
		if s[i] > 0x7e || (s[i] < 0x20 && s[i] != '\n' && s[i] != '\r' && s[i] != '\t') {
			t.Fatalf("run.ps1: не-ASCII байт на позиции %d", i)
		}
	}
	for _, want := range []string{"/i ", "/qn", "/norestart", "/L*v", "TRANSFORMS=", "msiexec.exe", "3010", "1641"} {
		if !strings.Contains(s, want) {
			t.Errorf("run.ps1: нет %q", want)
		}
	}
	if m := regexp.MustCompile(`(?i)/forcerestart|/promptrestart|/passive|Restart-Computer|ADDLOCAL|REMOVE=|INSTALLDIR|Invoke-Expression`).FindString(s); m != "" {
		t.Errorf("run.ps1 содержит %q", m)
	}
}

func TestOnecScripts_Syntax(t *testing.T) {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("powershell.exe не найден")
	}
	dir := t.TempDir()
	texts := map[string]string{"run": OnecRunScript()}
	for _, c := range onecScripts {
		texts[c.Name] = c.Script
	}
	for name, text := range texts {
		path := filepath.Join(dir, name+".ps1")
		if err := os.WriteFile(path, []byte("\ufeff"+text), 0o600); err != nil {
			t.Fatal(err)
		}
		probe := `$e=$null;$t=$null;[void][System.Management.Automation.Language.Parser]::ParseFile($env:PS_PROBE_FILE,[ref]$t,[ref]$e);` +
			`if($e.Count -gt 0){ $e | ForEach-Object { 'L' + $_.Extent.StartLineNumber + ': ' + $_.Message }; exit 1 }`
		cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-Command", probe)
		cmd.Env = append(os.Environ(), "PS_PROBE_FILE="+path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s: синтаксическая ошибка: %s", name, strings.TrimSpace(string(out)))
		}
	}
}

func TestStageParams(t *testing.T) {
	p, err := StageParams(goodAccess(), "8.3.27.2342", `C:\ProgramData\bitrix-auto\onec`, goodFiles())
	if err != nil {
		t.Fatal(err)
	}
	if p["version"] != "8.3.27.2342" || len(p["files"].([]StageFile)) != 3 {
		t.Errorf("параметры: %v", p["version"])
	}
	bad := map[string]func(*ShareAccess, *string, *string, *[]domain.ManifestFile){
		"версия":            func(_ *ShareAccess, v *string, _ *string, _ *[]domain.ManifestFile) { *v = "8.3.27" },
		"каталог":           func(_ *ShareAccess, _ *string, d *string, _ *[]domain.ManifestFile) { *d = `C:\x\..\y` },
		"каталог без диска": func(_ *ShareAccess, _ *string, d *string, _ *[]domain.ManifestFile) { *d = `onec` },
		"хост с портом":     func(a *ShareAccess, _ *string, _ *string, _ *[]domain.ManifestFile) { a.Host = "srv:445" },
		"хост с путём":      func(a *ShareAccess, _ *string, _ *string, _ *[]domain.ManifestFile) { a.Host = `srv\x` },
		"ресурс":            func(a *ShareAccess, _ *string, _ *string, _ *[]domain.ManifestFile) { a.Share = `a\b` },
		"без учётки":        func(a *ShareAccess, _ *string, _ *string, _ *[]domain.ManifestFile) { a.Password = "" },
		"путь обменки":      func(a *ShareAccess, _ *string, _ *string, _ *[]domain.ManifestFile) { a.Path = "a/../b" },
		"нет файлов":        func(_ *ShareAccess, _ *string, _ *string, f *[]domain.ManifestFile) { *f = nil },
		"путь файла":        func(_ *ShareAccess, _ *string, _ *string, f *[]domain.ManifestFile) { (*f)[0].RelPath = "../x.msi" },
		"хэш файла":         func(_ *ShareAccess, _ *string, _ *string, f *[]domain.ManifestFile) { (*f)[0].SHA256 = "ZZ" },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			acc, ver, dir, files := goodAccess(), "8.3.27.2342", `C:\ProgramData\bitrix-auto\onec`, goodFiles()
			mut(&acc, &ver, &dir, &files)
			_, err := StageParams(acc, ver, dir, files)
			if err == nil {
				t.Fatal("ожидалась ошибка")
			}
			if strings.Contains(err.Error(), "example-pw-1") {
				t.Error("пароль в тексте ошибки")
			}
		})
	}
}

func TestInstallStartParams(t *testing.T) {
	job := strings.Repeat("ab", 16)
	p, err := InstallStartParams(job, "8.3.27.2342", `C:\ProgramData\bitrix-auto\onec`, "1CEnterprise 8 (x86-64).msi")
	if err != nil {
		t.Fatal(err)
	}
	if p["transform"] != "1049.mst" || p["run_script_b64"] == "" {
		t.Error("трансформация и текст run.ps1 обязательны")
	}
	for name, args := range map[string][4]string{
		"задача":      {"zz", "8.3.27.2342", `C:\x`, "a.msi"},
		"версия":      {job, "9.1", `C:\x`, "a.msi"},
		"каталог":     {job, "8.3.27.2342", `\\srv\share`, "a.msi"},
		"не msi":      {job, "8.3.27.2342", `C:\x`, "a.exe"},
		"подкаталог":  {job, "8.3.27.2342", `C:\x`, "d/a.msi"},
		"выход вверх": {job, "8.3.27.2342", `C:\x`, "..\\a.msi"},
	} {
		if _, err := InstallStartParams(args[0], args[1], args[2], args[3]); err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
		}
	}
}

func TestJobStatusAndCleanupParams(t *testing.T) {
	job := strings.Repeat("0f", 16)
	if _, err := JobStatusParams(job, `C:\x`); err != nil {
		t.Error(err)
	}
	if _, err := JobStatusParams("short", `C:\x`); err == nil {
		t.Error("короткий идентификатор должен отклоняться")
	}
	if _, err := CleanupParams(job, "8.3.27.2342", `C:\x`, 7); err != nil {
		t.Error(err)
	}
	for _, days := range []int{0, 366, -1} {
		if _, err := CleanupParams(job, "8.3.27.2342", `C:\x`, days); err == nil {
			t.Errorf("stale_days=%d должен отклоняться", days)
		}
	}
}

// Поиск 1С на ПК (kind=install) только читает: проверяет наличие каталога 1cv8 и записи реестра, содержимое профилей не
// читает и ничего не пишет.
func TestOnecPreflight_PresenceSearchIsReadOnly(t *testing.T) {
	s := OnecPreflight.Script
	for _, want := range []string{"'install'", "1cv8", "ProgramFiles(x86)", `AppData\Local\Programs\1cv8`,
		`HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, `HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`, "onec_present"} {
		if !strings.Contains(s, want) {
			t.Errorf("в скрипте нет %q", want)
		}
	}
	for _, banned := range []string{"Remove-Item", "Set-Item", "New-Item", "Set-Content", "Out-File", "Add-Content", "Get-Content", "Copy-Item", "Move-Item"} {
		if strings.Contains(s, banned) {
			t.Errorf("скрипт чтения содержит %s", banned)
		}
	}
}
