package deployrole

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envWith(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name        string
		path        string
		want        Role
		wantWarning bool
	}{
		{"no_file", filepath.Join(dir, "missing"), RoleDev, true},
		{"reference", write("ref", "reference"), RoleReference, false},
		{"production_crlf_bom", write("prod", "\xef\xbb\xbfproduction\r\n"), RoleProduction, false},
		{"garbage", write("junk", "please-let-me-write"), RoleDev, true},
		{"empty", write("empty", ""), RoleDev, true},
		{"upper_case", write("upper", "Reference"), RoleDev, true},
		{"two_words", write("two", "reference production"), RoleDev, true},
		{"too_large", write("large", "reference"+strings.Repeat(" ", maxFileBytes)), RoleDev, true},
		{"directory", dir, RoleDev, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Load(envWith(map[string]string{EnvFile: c.path}))
			if got.Role != c.want || (got.Warning != "") != c.wantWarning || got.Path != c.path {
				t.Errorf("Load = %+v, ожидалась роль %s, предупреждение %t", got, c.want, c.wantWarning)
			}
		})
	}
}

func TestLoad_WarningHasNoContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "role")
	if err := os.WriteFile(p, []byte("example-secret-text"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := Load(envWith(map[string]string{EnvFile: p}))
	if strings.Contains(got.Warning, "example-secret-text") {
		t.Errorf("содержимое файла попало в предупреждение: %q", got.Warning)
	}
}

func TestDefaultPath(t *testing.T) {
	cases := []struct {
		name, goos, programData, want string
	}{
		{"linux", "linux", `D:\Data`, "/etc/bitrix-auto/deploy-role"},
		{"windows", "windows", `D:\Data\`, `D:\Data\bitrix-auto\deploy-role`},
		{"windows_no_env", "windows", "", `C:\ProgramData\bitrix-auto\deploy-role`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DefaultPath(c.goos, envWith(map[string]string{"ProgramData": c.programData}))
			if got != c.want {
				t.Errorf("DefaultPath = %q, ожидалось %q", got, c.want)
			}
		})
	}
}

func TestRole_AllowsLiveAll(t *testing.T) {
	for role, want := range map[Role]bool{RoleDev: false, RoleReference: true, RoleProduction: true, "": false} {
		if got := role.AllowsLiveAll(); got != want {
			t.Errorf("%q.AllowsLiveAll() = %t, ожидалось %t", role, got, want)
		}
	}
}
