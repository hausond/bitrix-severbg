//go:build integration

package sshx_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

// Запуск вручную (только Windows, только чтение): go test -tags integration ./internal/sshx
// Проверяет, что скрипт system_status через bootstrap на локальном Windows PowerShell 5.1
// возвращает JSON, который разбирает домен. SSH и сеть не используются.
func TestBootstrap_LocalPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("нужен Windows PowerShell")
	}
	cmdline, stdin, err := sshx.Bootstrap(catalog.SystemStatus.Script, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(cmdline)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("powershell: %v (stderr: %s)", err, stderr.String())
	}
	st, err := domain.ParseSystemStatus(stdout.Bytes())
	if err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if st.Hostname == "" || st.Memory.TotalMB <= 0 || len(st.Disks) == 0 || st.BootTime.IsZero() {
		t.Errorf("неполный ответ: hostname=%q memory=%d disks=%d", st.Hostname, st.Memory.TotalMB, len(st.Disks))
	}
}

// Синтаксис всех скриптов каталога проверяется парсером PowerShell (без запуска).
func TestCatalog_ScriptsParse(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("нужен Windows PowerShell")
	}
	for _, c := range catalog.All() {
		cmdline, stdin, err := sshx.Bootstrap(`param($P)
$errs = $null; $tokens = $null
$text = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($P.body))
[void][System.Management.Automation.Language.Parser]::ParseInput($text, [ref]$tokens, [ref]$errs)
@{ errors = @($errs | ForEach-Object { $_.Message }) }`, map[string]string{"body": b64(c.Script)})
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Fields(cmdline)
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if !strings.Contains(string(out), `"errors":[]`) {
			t.Errorf("%s: синтаксические ошибки: %s", c.Name, out)
		}
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// Запуск вручную (только Windows, только чтение реестра HKLM): go test -tags integration ./internal/sshx
// Выполняет software_inventory через bootstrap на локальном Windows PowerShell 5.1 и проверяет, что
// домен разбирает ответ и в нём нет путей установки и команд удаления. Названия программ не выводятся.
func TestBootstrap_LocalSoftwareInventory(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("нужен Windows PowerShell")
	}
	cmdline, stdin, err := sshx.Bootstrap(catalog.SoftwareInventory.Script, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(cmdline)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("powershell: %v (stderr: %s)", err, stderr.String())
	}
	inv, err := domain.ParseSoftwareInventory(stdout.Bytes())
	if err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if len(inv.Items) == 0 {
		t.Fatal("пустой список на рабочей Windows")
	}
	for _, key := range []string{"uninstall", "install_location", "InstallLocation", "UninstallString"} {
		if strings.Contains(stdout.String(), key) {
			t.Errorf("в выводе есть %q", key)
		}
	}
	t.Logf("программ: %d, обрезано: %v, вывод: %d байт, время: %s", len(inv.Items), inv.Truncated, stdout.Len(), time.Since(start).Round(time.Millisecond))
}
