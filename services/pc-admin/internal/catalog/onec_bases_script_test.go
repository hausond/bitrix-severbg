package catalog

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Скрипт читает файлы только по путям из констант: три файла 1cestart.cfg, C:\Users и один относительный путь.
func TestOnecBasesCollect_ReadsOnlyListedFiles(t *testing.T) {
	s := OnecBasesCollect.Script
	if got := psStrings(t, s, "CfgFiles"); !sameSet(got, []string{
		`C:\ProgramData\1C\1CEStart\1cestart.cfg`, `C:\Program Files\1cv8\conf\1cestart.cfg`, `C:\Program Files (x86)\1cv8\conf\1cestart.cfg`}) {
		t.Errorf("файлы конфигурации: %v", got)
	}
	if got := psString(t, s, "ProfilesRoot"); got != `C:\Users` {
		t.Errorf("корень профилей: %q", got)
	}
	if got := psString(t, s, "UserListRelPath"); got != `AppData\Roaming\1C\1CEStart\ibases.v8i` {
		t.Errorf("личный список: %q", got)
	}
	if got := psStrings(t, s, "SystemProfiles"); !sameSet(got, []string{"Default", "Default User", "Public", "All Users", "defaultuser0", "WDAGUtilityAccount"}) {
		t.Errorf("системные профили: %v", got)
	}

	// Любая строка-литерал с обратной косой чертой или буквой диска в скрипте — только из констант.
	allowed := map[string]bool{
		`C:\ProgramData\1C\1CEStart\1cestart.cfg`: true, `C:\Program Files\1cv8\conf\1cestart.cfg`: true, `C:\Program Files (x86)\1cv8\conf\1cestart.cfg`: true,
		`C:\Users`: true, `AppData\Roaming\1C\1CEStart\ibases.v8i`: true,
	}
	code := stripComments(s)
	for _, m := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(code, -1) {
		lit := m[1]
		if (strings.Contains(lit, `\`) || regexp.MustCompile(`^[A-Za-z]:`).MatchString(lit)) && !allowed[lit] && !regexRelated(lit) {
			t.Errorf("недопустимый путь-литерал в скрипте: %q", lit)
		}
	}

	// Чтение файлов — только через Read-TextFile; никаких перечислений и записи.
	if n := strings.Count(code, "ReadAllBytes"); n != 1 {
		t.Errorf("ReadAllBytes встречается %d раз, ожидается один (в Read-TextFile)", n)
	}
	if n := strings.Count(code, "GetDirectories"); n != 1 || !strings.Contains(code, "GetDirectories($ProfilesRoot)") {
		t.Errorf("перечисление каталогов — только C:\\Users: %d", n)
	}
	for _, bad := range []string{"Get-ChildItem", "gci ", "Get-Content", "-Recurse", "GetFiles", "EnumerateFiles", "GetFileSystemEntries",
		"Set-", "Out-File", "New-Item", "Remove-", "Copy-", "Move-", "WriteAll", "Start-Process", "Invoke-Expression", "Invoke-WebRequest",
		"Get-ItemProperty", "Add-Content", "Clear-", "Rename-", "AppendAll", "Environment]::GetFolderPath", "$env:"} {
		if strings.Contains(code, bad) {
			t.Errorf("в скрипте не должно быть %q", bad)
		}
	}
}

// regexRelated — литералы регулярных выражений и разделителей с обратной косой чертой (не пути).
func regexRelated(lit string) bool {
	return strings.ContainsAny(lit, `^$[]()*+?|`) || lit == `\` || strings.HasPrefix(lit, `\r`)
}

func stripComments(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func psString(t *testing.T, script, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\$` + name + ` = '([^']*)'\s*$`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("в скрипте нет строки $%s", name)
	}
	return m[1]
}

func powershell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell 5.1 есть только на Windows")
	}
	p, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("powershell.exe не найден")
	}
	return p
}

// Синтаксический разбор скрипта парсером PowerShell.
func TestOnecBasesCollect_Syntax(t *testing.T) {
	ps := powershell(t)
	path := filepath.Join(t.TempDir(), "s.ps1")
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, OnecBasesCollect.Script...), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(filepath.Dir(path), "w.ps1")
	const parse = `param($f)
$e=$null;$t=$null
[void][System.Management.Automation.Language.Parser]::ParseInput([System.IO.File]::ReadAllText($f),[ref]$t,[ref]$e)
if($e.Count -gt 0){$e|%{$_.Message};exit 1}
`
	if err := os.WriteFile(wrapper, []byte(parse), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", wrapper, path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("синтаксис: %v\n%s", err, out)
	}
}

func utf16le(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := []byte{0xFF, 0xFE}
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

const (
	fixtureServer = "[Бухгалтерия]\r\nConnect=Srvr=\"srv-1c:1541\";Ref=\"buh_main\";Usr=\"user-x\";Pwd=\"pw-x\";\r\nID=4b9e2c7a-1111-2222-3333-444455556666\r\n" +
		"Folder=/Бух\r\nOrderInList=3\r\nOrderInTree=8\r\nExternal=0\r\nApp=ThinClient\r\nVersion=8.3\r\nAppArch=x86\r\nUsrHash=abc\r\nOtherKey=zzz\r\n" +
		"[Файловая]\r\nConnect=File=\"D:\\Bases\\Demo\";\r\nID=aaaaaaaa-1111-2222-3333-444455556666\r\n" +
		"[Веб]\r\nConnect=ws=\"http://example.org/base\";\r\n" +
		"[Сломанная\r\nConnect=Srvr=\"x\";Ref=\"y\";\r\n" +
		"[Без подключения]\r\nFolder=/X\r\n"
	fixtureOther = "[Бух другое имя]\r\nConnect=Srvr=\"SRV-1C:1541\";Ref=\"BUH_MAIN\";\r\n"
)

// runScript выполняет скрипт каталога на фикстурах: константы путей подменяются путями во временном каталоге.
func runScript(t *testing.T, cfg1 string, common map[string][]byte, profiles map[string][]byte, extraProfiles []string) domain.OneCBasesCollected {
	t.Helper()
	ps := powershell(t)
	root := t.TempDir()
	users := filepath.Join(root, "Users")
	for name, body := range profiles {
		p := filepath.Join(users, name, `AppData\Roaming\1C\1CEStart`)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "ibases.v8i"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range extraProfiles {
		if err := os.MkdirAll(filepath.Join(users, name, `AppData\Roaming\1C\1CEStart`), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(root, "1cestart.cfg")
	cfgText := cfg1
	for name, body := range common {
		fp := filepath.Join(root, name)
		if err := os.WriteFile(fp, body, 0o600); err != nil {
			t.Fatal(err)
		}
		cfgText = strings.ReplaceAll(cfgText, "{"+name+"}", fp)
	}
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	s := OnecBasesCollect.Script
	s = regexp.MustCompile(`(?m)^\$CfgFiles = .*$`).ReplaceAllLiteralString(s, "$CfgFiles = @('"+cfgPath+"')")
	s = regexp.MustCompile(`(?m)^\$ProfilesRoot = .*$`).ReplaceAllLiteralString(s, "$ProfilesRoot = '"+users+"'")
	script := filepath.Join(root, "run.ps1")
	if err := os.WriteFile(script, append([]byte{0xEF, 0xBB, 0xBF}, s...), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "w.ps1")
	const run = `param($s)
$r = & $s @{}
$j = ConvertTo-Json -InputObject $r -Depth 6 -Compress
$j = [regex]::Replace($j, '[^\x00-\x7F]', { param($m) '\u{0:x4}' -f [int][char]$m.Value })
[Console]::Out.Write($j)
`
	if err := os.WriteFile(wrapper, []byte(run), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", wrapper, script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("скрипт: %v\n%s", err, stderr.String())
	}
	col, err := domain.ParseOneCBases(out)
	if err != nil {
		t.Fatalf("разбор: %v\n%s", err, out)
	}
	return col
}

func TestOnecBasesCollect_RunOnFixtures(t *testing.T) {
	powershell(t)
	cfg := "NoiseKey=1\r\nCommonInfoBases={common.v8i}\r\nCommonInfoBases=\\\\fileserver\\share\\bases.v8i\r\nCommonInfoBases=relative.v8i\r\nCommonInfoBases={missing.v8i}\r\n"
	col := runScript(t, cfg,
		map[string][]byte{"common.v8i": append([]byte{0xEF, 0xBB, 0xBF}, fixtureOther...), "missing.v8i": nil},
		map[string][]byte{
			"alice":              append([]byte{0xEF, 0xBB, 0xBF}, fixtureServer...),
			"bob":                utf16le(fixtureServer),
			"carol":              []byte(fixtureServer), // UTF-8 без BOM
			"Public":             []byte(fixtureServer), // системный профиль: пропускается
			"Default":            []byte(fixtureServer),
			"service$":           []byte(fixtureServer), // профиль на «$»: пропускается
			"WDAGUtilityAccount": []byte(fixtureServer),
		}, []string{"dave"})
	// missing.v8i создан пустым файлом (nil) — читается как пустой общий список; считаем найденные списки.
	if col.UserProfilesWithList != 3 {
		t.Errorf("профилей со списком: %d, ожидалось 3 (системные и «$» пропущены)", col.UserProfilesWithList)
	}
	if col.UnsupportedCommonPaths != 2 {
		t.Errorf("пропущенных путей CommonInfoBases: %d, ожидалось 2 (сетевой и относительный)", col.UnsupportedCommonPaths)
	}
	if col.CommonListsFound < 1 {
		t.Errorf("общих списков: %d", col.CommonListsFound)
	}
	// Отброшено на каждый из трёх профилей: Usr, Pwd (Connect) и UsrHash (ключ записи) = 3; OtherKey не «чувствительный».
	if col.DroppedSensitiveKeys != 9 {
		t.Errorf("отброшенных ключей: %d, ожидалось 9", col.DroppedSensitiveKeys)
	}
	var server, file, web, user, common domain.OneCBase
	for _, b := range col.Bases {
		switch {
		case b.Kind == domain.BaseKindServer && b.Source == "user":
			user = b
		case b.Kind == domain.BaseKindServer && b.Source == "common":
			common = b
		case b.Kind == domain.BaseKindFile:
			file = b
		case b.Kind == domain.BaseKindWeb:
			web = b
		}
	}
	_ = server
	if user.Name != "Бухгалтерия" || user.Srvr != "srv-1c:1541" || user.Ref != "buh_main" || user.Profiles != 3 ||
		user.GUID != "4b9e2c7a-1111-2222-3333-444455556666" || user.Folder != "/Бух" || user.OrderInList != 3 || user.App != "ThinClient" || user.VersionHint != "8.3" {
		t.Errorf("серверная база: %+v", user)
	}
	if common.Profiles != 1 || common.Key() != user.Key() {
		t.Errorf("общий список: %+v", common)
	}
	if file.FilePath != `D:\Bases\Demo` || web.WSURL != "http://example.org/base" {
		t.Errorf("файловая/веб: %+v %+v", file, web)
	}
	// Ни логины, ни пароли, ни имена профилей не попадают в результат.
	dump := strings.ToLower(strings.Join([]string{user.Name, user.Srvr, user.Ref, user.Folder, user.App, file.FilePath}, "|"))
	for _, s := range []string{"user-x", "pw-x", "abc", "zzz", "alice", "bob", "carol", "dave", "users"} {
		if strings.Contains(dump, s) {
			t.Errorf("в результате есть %q", s)
		}
	}
}

func TestOnecBasesCollect_Limits(t *testing.T) {
	powershell(t)
	var many strings.Builder
	for i := range 600 {
		fmt.Fprintf(&many, "[Base %d]\r\nConnect=Srvr=\"s\";Ref=\"r%d\";\r\n", i, i)
	}
	huge := []byte("[Big]\r\nConnect=Srvr=\"s\";Ref=\"big\";\r\n" + strings.Repeat("; padding line\r\n", 70000))
	col := runScript(t, "", nil, map[string][]byte{"many": []byte(many.String()), "huge": huge}, nil)
	if col.UserProfilesWithList != 1 {
		t.Errorf("файл больше 1 МБ должен игнорироваться: профилей со списком %d", col.UserProfilesWithList)
	}
	if len(col.Bases) != 500 {
		t.Errorf("записей на файл не больше 500, получено %d", len(col.Bases))
	}
}
