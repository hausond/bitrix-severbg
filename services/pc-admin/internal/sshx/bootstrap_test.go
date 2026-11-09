package sshx_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf16"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

func TestBootstrap_ParamsNotInCommandLine(t *testing.T) {
	nasty := `x"; Remove-Item -Recurse C:\ ; $(calc) ` + "`n\r\n'quote'"
	cmd, stdin, err := sshx.Bootstrap("param($P)\n'тест'", map[string]string{"public_key": nasty})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cmd, "powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand ") {
		t.Errorf("командная строка: %.80s", cmd)
	}
	if strings.ContainsAny(cmd, "\r\n\"'$;`") || strings.Contains(cmd, "Remove-Item") {
		t.Error("в командной строке только константа: ни параметров, ни скрипта")
	}
	params, script, err := sshxtest.DecodeStdin(stdin)
	if err != nil {
		t.Fatal(err)
	}
	if params["public_key"] != nasty || script != "param($P)\n'тест'" {
		t.Errorf("параметры и скрипт должны дойти без изменений: %q %q", params, script)
	}
}

func TestBootstrap_CommandLineIndependentOfScriptSize(t *testing.T) {
	small, _, _ := sshx.Bootstrap("param($P)", nil)
	large, _, err := sshx.Bootstrap(strings.Repeat("# строка\n", 5000), nil)
	if err != nil || small != large {
		t.Errorf("командная строка не должна зависеть от размера скрипта: %v", err)
	}
	if len(large) > 7000 {
		t.Errorf("командная строка %d символов, предел cmd — 8191", len(large))
	}
}

// Загрузчик читает stdin построчно и не ждёт EOF (OpenSSH for Windows на части машин его не
// передаёт); работу без EOF проверяет TestBootstrap_NoStdinEOF (тег integration).
func TestBootstrap_DoesNotWaitForStdinEOF(t *testing.T) {
	cmd, _, err := sshx.Bootstrap("param($P)", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(cmd[strings.LastIndex(cmd, " ")+1:])
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	script := string(utf16.Decode(u))
	if strings.Contains(script, "ReadToEnd") || !strings.Contains(script, "ReadLine") {
		t.Error("загрузчик должен читать stdin построчно, без ReadToEnd")
	}
}

func TestBootstrap_RejectsNonObjectParams(t *testing.T) {
	if _, _, err := sshx.Bootstrap("param($P)", []string{"a"}); err == nil {
		t.Error("параметры-массив должны быть отклонены")
	}
}

func TestBootstrap_CatalogScriptsFit(t *testing.T) {
	for _, c := range catalog.All() {
		if _, _, err := sshx.Bootstrap(c.Script, nil); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
}

func TestScriptMessage(t *testing.T) {
	long := strings.Repeat("я", 300)
	cases := []struct{ name, in, want string }{
		{"нет метки", "какой-то вывод\n", ""},
		{"пусто", "", ""},
		{"сообщение", "script_error: Invalid class \r\nстрока 2", "Invalid class"},
		{"управляющие", "script_error: a\x00b\x07c", "abc"},
		{"длинное", "script_error: " + long, strings.Repeat("я", 200)},
	}
	for _, c := range cases {
		if got := sshx.ScriptMessage([]byte(c.in)); got != c.want {
			t.Errorf("%s: %q, ожидалось %q", c.name, got, c.want)
		}
	}
}
