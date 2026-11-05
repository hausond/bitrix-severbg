package sshx_test

import (
	"strings"
	"testing"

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
