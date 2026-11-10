package catalog

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Скрипты прописывания баз запускаются на локальном PowerShell 5.1 с подставленными путями папок (в боевом
// скрипте они — константы): x64 — общая папка 1CEStart, leg64/leg86 — прежнее место (conf платформы). Файлы создаются во временном каталоге теста.

type applyFixture struct {
	root, x64, leg64, leg86, list, backup string
}

func newApplyFixture(t *testing.T, withLegacy bool) applyFixture {
	t.Helper()
	root := t.TempDir()
	f := applyFixture{root: root, x64: filepath.Join(root, "pd", "1C", "1CEStart"), leg64: filepath.Join(root, "pf", "1cv8", "conf"), leg86: filepath.Join(root, "pf86", "1cv8", "conf")}
	f.list = filepath.Join(root, "pd", "onec", "ibases.v8i")
	f.backup = filepath.Join(root, "pd", "onec", "backup")
	if err := os.MkdirAll(f.x64, 0o700); err != nil {
		t.Fatal(err)
	}
	if withLegacy {
		for _, d := range []string{f.leg64, f.leg86} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(f.list), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func testCatalog() []domain.OneCBaseCatalogItem {
	mk := func(id, name, srvr, ref string, order int, enabled bool) domain.OneCBaseCatalogItem {
		return domain.OneCBaseCatalogItem{ID: id, Name: name, Srvr: srvr, Ref: ref, OrderInList: order, GUID: domain.StableBaseGUID(srvr, ref), Enabled: enabled}
	}
	return []domain.OneCBaseCatalogItem{
		mk("b", "ЗУП - Кипсан", "srv-b.example.org", "ZUP-KIPSAN2", 20, true),
		mk("a", "1С ЖКХ", "srv-a.example.org:1541", "TSZH", 10, true),
		mk("c", "Отключена", "srv-a.example.org", "Off", 5, false),
	}
}

// runBasesScript запускает скрипт с параметрами; возвращает разобранный ответ.
func runBasesScript(t *testing.T, script string, f applyFixture, params map[string]any) domain.BasesApplyResult {
	t.Helper()
	ps := powershell(t)
	s := regexp.MustCompile(`(?m)^\$ConfDirs = .*$`).ReplaceAllLiteralString(script, "$ConfDirs = @(@{ arch = 'common'; dir = '"+f.x64+"' })")
	s2 := regexp.MustCompile(`(?m)^\$LegacyDirs = .*$`).ReplaceAllLiteralString(s,
		"$LegacyDirs = @(@{ arch = 'x64'; dir = '"+f.leg64+"' }, @{ arch = 'x86'; dir = '"+f.leg86+"' })")
	if s == script || s2 == s {
		t.Fatal("не нашлись строки $ConfDirs и $LegacyDirs")
	}
	s = s2
	sp := filepath.Join(f.root, "run.ps1")
	if err := os.WriteFile(sp, append([]byte{0xEF, 0xBB, 0xBF}, s...), 0o600); err != nil {
		t.Fatal(err)
	}
	pj, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	pp := filepath.Join(f.root, "p.json")
	if err := os.WriteFile(pp, pj, 0o600); err != nil {
		t.Fatal(err)
	}
	wp := filepath.Join(f.root, "w.ps1")
	const wrap = `param($s, $pj)
$P = [System.IO.File]::ReadAllText($pj, [System.Text.Encoding]::UTF8) | ConvertFrom-Json
$r = & $s -P $P
[Console]::Out.Write((ConvertTo-Json -InputObject $r -Depth 4 -Compress))
`
	if err := os.WriteFile(wp, []byte(wrap), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", wp, sp, pp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("скрипт: %v\n%s\n%s", err, out, stderr.String())
	}
	res, err := domain.ParseBasesApply(out)
	if err != nil {
		t.Fatalf("разбор: %v\n%s", err, out)
	}
	return res
}

func applyParams(t *testing.T, f applyFixture, items []domain.OneCBaseCatalogItem) map[string]any {
	t.Helper()
	content, err := domain.RenderBasesList(items)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"list_path": f.list, "bases": domain.BasesParams(items), "expected_sha256": domain.FileSHA256(content)}
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestOnecBasesApply_FreshMachine_CreatesFilesAndIsIdempotent(t *testing.T) {
	f := newApplyFixture(t, false)
	params := applyParams(t, f, testCatalog())
	res := runBasesScript(t, OnecBasesApply.Script, f, params)
	if res.Status != "ok" || !res.Verified || !res.ListChanged || res.CfgChanged != 1 || res.Confs != 1 || res.CfgOK != 1 {
		t.Fatalf("первый запуск: %+v", res)
	}
	// Файл списка совпадает с сгенерированным сервисом (кириллица, порядок, отключённая база не попала).
	want, _ := domain.RenderBasesList(testCatalog())
	if got := readFile(t, f.list); !bytes.Equal(got, want) {
		t.Errorf("файл списка отличается:\n%q\n%q", got, want)
	}
	if !bytes.HasPrefix(readFile(t, f.list), []byte{0xEF, 0xBB, 0xBF}) || bytes.Contains(readFile(t, f.list), []byte("Отключена")) {
		t.Error("ожидается UTF-8 с BOM без отключённой базы")
	}
	cfg := readFile(t, filepath.Join(f.x64, "1cestart.cfg"))
	if wantCfg := utf16le("CommonInfoBases=" + f.list + "\r\n"); !bytes.Equal(cfg, wantCfg) {
		t.Errorf("cfg: %q", cfg)
	}
	if !exists(filepath.Join(f.backup, "1cestart.common.created")) {
		t.Error("нет отметки «cfg создан нами»")
	}
	// Повтор: ничего не меняется.
	res2 := runBasesScript(t, OnecBasesApply.Script, f, params)
	if res2.Status != "ok" || res2.ListChanged || res2.CfgChanged != 0 || !res2.Verified {
		t.Errorf("повтор: %+v", res2)
	}
	if got := readFile(t, filepath.Join(f.x64, "1cestart.cfg")); !bytes.Equal(got, cfg) {
		t.Error("cfg изменился при повторе (строка продублирована)")
	}
}

func TestOnecBasesApply_ExistingCfg_OnlyOurLineAppended_BackupOnce(t *testing.T) {
	f := newApplyFixture(t, false)
	orig := []byte("Key1=1\nKey2=Значение")
	if err := os.WriteFile(filepath.Join(f.x64, "1cestart.cfg"), orig, 0o600); err != nil {
		t.Fatal(err)
	}
	params := applyParams(t, f, testCatalog())
	res := runBasesScript(t, OnecBasesApply.Script, f, params)
	if res.Status != "ok" || res.CfgChanged != 1 || res.Confs != 1 || !res.Verified {
		t.Fatalf("%+v", res)
	}
	got := readFile(t, filepath.Join(f.x64, "1cestart.cfg"))
	want := append(append([]byte{}, orig...), []byte("\nCommonInfoBases="+f.list+"\n")...)
	if !bytes.Equal(got, want) {
		t.Errorf("cfg должен сохранить исходные байты и получить одну строку в конце:\n%q\n%q", got, want)
	}
	if !bytes.Equal(readFile(t, filepath.Join(f.backup, "1cestart.common.cfg.orig")), orig) || exists(filepath.Join(f.backup, "1cestart.common.created")) {
		t.Error("резервная копия оригинала или отметка")
	}
	// Смена набора: файл заменён, старый — в backup, оригинал cfg не перезаписан.
	items := testCatalog()[:1]
	res = runBasesScript(t, OnecBasesApply.Script, f, applyParams(t, f, items))
	if res.Status != "ok" || !res.ListChanged || res.CfgChanged != 0 {
		t.Fatalf("смена набора: %+v", res)
	}
	prev := readFile(t, filepath.Join(f.backup, "ibases.v8i.prev"))
	if !bytes.Contains(prev, []byte("TSZH")) {
		t.Error("нет копии предыдущего списка")
	}
	if !bytes.Equal(readFile(t, filepath.Join(f.backup, "1cestart.common.cfg.orig")), orig) {
		t.Error("оригинал cfg перезаписан")
	}
}

func TestOnecBasesApply_ForeignCommonListIsConflict_NothingChanged(t *testing.T) {
	f := newApplyFixture(t, false)
	cfg := []byte("CommonInfoBases=\\\\srv\\share\\other.v8i\r\n")
	if err := os.WriteFile(filepath.Join(f.x64, "1cestart.cfg"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	res := runBasesScript(t, OnecBasesApply.Script, f, applyParams(t, f, testCatalog()))
	if res.Status != domain.BasesErrCommonConflict || res.ListChanged || res.CfgChanged != 0 {
		t.Fatalf("%+v", res)
	}
	if !bytes.Equal(readFile(t, filepath.Join(f.x64, "1cestart.cfg")), cfg) || exists(f.list) || exists(f.backup) {
		t.Error("при конфликте на машине ничего не должно меняться")
	}
}

func TestOnecBasesApply_RefusalsChangeNothing(t *testing.T) {
	f := newApplyFixture(t, false)
	p := applyParams(t, f, testCatalog())
	bad := map[string]any{}
	for k, v := range p {
		bad[k] = v
	}
	bad["expected_sha256"] = strings.Repeat("0", 64)
	if res := runBasesScript(t, OnecBasesApply.Script, f, bad); res.Status != domain.BasesErrContentMismatch {
		t.Errorf("хэш: %+v", res)
	}
	// Значения с кавычкой, «;», квадратной скобкой и управляющим символом отклоняются повторной проверкой.
	for name, mutate := range map[string]func(b map[string]any){
		"quote":   func(b map[string]any) { b["name"] = `a"b` },
		"semi":    func(b map[string]any) { b["ref"] = "a;b" },
		"bracket": func(b map[string]any) { b["name"] = "a]b" },
		"ctrl":    func(b map[string]any) { b["folder"] = "a\x01b" },
		"srvr":    func(b map[string]any) { b["srvr"] = `h";Usr="x` },
		"guid":    func(b map[string]any) { b["guid"] = "zzz" },
	} {
		q := map[string]any{"list_path": f.list, "expected_sha256": p["expected_sha256"]}
		bases := domain.BasesParams(testCatalog())
		raw, _ := json.Marshal(bases)
		var list []map[string]any
		_ = json.Unmarshal(raw, &list)
		mutate(list[0])
		q["bases"] = list
		if res := runBasesScript(t, OnecBasesApply.Script, f, q); res.Status != domain.BasesErrInvalidParams {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if res := runBasesScript(t, OnecBasesApply.Script, f, map[string]any{"list_path": `C:\a;b.v8i`, "bases": p["bases"], "expected_sha256": p["expected_sha256"]}); res.Status != domain.BasesErrInvalidParams {
		t.Errorf("путь: %+v", res)
	}
	if exists(f.list) || exists(filepath.Join(f.x64, "1cestart.cfg")) {
		t.Error("отказы не должны ничего писать")
	}
	// Нет папок conf (платформа не установлена).
	if err := os.RemoveAll(f.x64); err != nil {
		t.Fatal(err)
	}
	if res := runBasesScript(t, OnecBasesApply.Script, f, p); res.Status != domain.BasesErrNoPlatform {
		t.Errorf("no_platform: %+v", res)
	}
}

func TestOnecBasesApply_UTF16LECfgEditedKeepingEncoding(t *testing.T) {
	f := newApplyFixture(t, false)
	orig := utf16le("InstalledLocation=C:\\Program Files\\1cv8\r\nKey=Значение")
	if err := os.WriteFile(filepath.Join(f.x64, "1cestart.cfg"), orig, 0o600); err != nil {
		t.Fatal(err)
	}
	res := runBasesScript(t, OnecBasesApply.Script, f, applyParams(t, f, testCatalog()))
	if res.Status != "ok" || !res.Verified || res.CfgChanged != 1 {
		t.Fatalf("%+v", res)
	}
	want := append(append([]byte{}, orig...), utf16le("\r\nCommonInfoBases=" + f.list + "\r\n")[2:]...)
	if got := readFile(t, filepath.Join(f.x64, "1cestart.cfg")); !bytes.Equal(got, want) {
		t.Errorf("UTF-16 LE cfg: исходные байты и одна строка в конце:\n%x\n%x", got, want)
	}
	// Откат убирает только нашу строку и сохраняет кодировку.
	if res := runBasesScript(t, OnecBasesRemove.Script, f, map[string]any{"list_path": f.list}); res.Status != "ok" || !res.Verified || res.CfgChanged != 1 {
		t.Fatalf("откат: %+v", res)
	}
	if got := readFile(t, filepath.Join(f.x64, "1cestart.cfg")); !bytes.Equal(got, append(append([]byte{}, orig...), utf16le("\r\n")[2:]...)) {
		t.Errorf("cfg после отката: %x", got)
	}
}

func TestOnecBasesApply_UTF16BECfgRefused(t *testing.T) {
	f := newApplyFixture(t, false)
	cfg := []byte{0xFE, 0xFF, 0x00, 'K', 0x00, '=', 0x00, '1'}
	if err := os.WriteFile(filepath.Join(f.x64, "1cestart.cfg"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runBasesScript(t, OnecBasesApply.Script, f, applyParams(t, f, testCatalog())); res.Status != domain.BasesErrCfgUnsupported {
		t.Fatalf("%+v", res)
	}
	if !bytes.Equal(readFile(t, filepath.Join(f.x64, "1cestart.cfg")), cfg) {
		t.Error("cfg изменён")
	}
}

func TestOnecBasesApply_LegacyConfLineIsRemoved_ForeignKept(t *testing.T) {
	f := newApplyFixture(t, true)
	// x64: файл создан нами раньше (отметка) и содержит только нашу строку; x86: наш путь рядом с чужим.
	if err := os.WriteFile(filepath.Join(f.leg64, "1cestart.cfg"), []byte("CommonInfoBases="+f.list+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.backup, "1cestart.x64.created"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.leg86, "1cestart.cfg"), []byte("A=1\r\nCommonInfoBases=C:\\keep\\a.v8i;"+f.list+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := runBasesScript(t, OnecBasesApply.Script, f, applyParams(t, f, testCatalog()))
	if res.Status != "ok" || !res.Verified || res.Confs != 1 || res.CfgChanged != 3 {
		t.Fatalf("%+v", res)
	}
	if exists(filepath.Join(f.leg64, "1cestart.cfg")) || exists(filepath.Join(f.backup, "1cestart.x64.created")) {
		t.Error("созданный нами файл в conf должен быть удалён вместе с отметкой")
	}
	if got := string(readFile(t, filepath.Join(f.leg86, "1cestart.cfg"))); got != "A=1\r\nCommonInfoBases=C:\\keep\\a.v8i\r\n" {
		t.Errorf("чужое в conf должно остаться: %q", got)
	}
	if !bytes.Contains(readFile(t, filepath.Join(f.x64, "1cestart.cfg")), utf16le("CommonInfoBases=" + f.list)[2:]) {
		t.Error("в общей папке строки нет")
	}
	// Чужой путь в conf не трогается и не мешает.
	g := newApplyFixture(t, true)
	other := []byte("CommonInfoBases=\\\\srv\\share\\o.v8i\r\n")
	if err := os.WriteFile(filepath.Join(g.leg64, "1cestart.cfg"), other, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runBasesScript(t, OnecBasesApply.Script, g, applyParams(t, g, testCatalog())); res.Status != "ok" || res.CfgChanged != 1 {
		t.Fatalf("чужой путь в conf: %+v", res)
	}
	if !bytes.Equal(readFile(t, filepath.Join(g.leg64, "1cestart.cfg")), other) {
		t.Error("чужая строка в conf изменена")
	}
}

func TestOnecBasesRemove_OnlyOurPath(t *testing.T) {
	// Создан нами: cfg и список удаляются.
	f := newApplyFixture(t, false)
	p := applyParams(t, f, testCatalog())
	runBasesScript(t, OnecBasesApply.Script, f, p)
	res := runBasesScript(t, OnecBasesRemove.Script, f, map[string]any{"list_path": f.list})
	if res.Status != "ok" || !res.Verified || res.CfgChanged != 1 || !res.ListChanged {
		t.Fatalf("%+v", res)
	}
	if exists(f.list) || exists(filepath.Join(f.x64, "1cestart.cfg")) {
		t.Error("наши файлы должны быть удалены")
	}
	if !exists(filepath.Join(f.backup, "ibases.v8i.last")) {
		t.Error("нет копии удалённого списка")
	}
	if res := runBasesScript(t, OnecBasesRemove.Script, f, map[string]any{"list_path": f.list}); res.Status != domain.BasesErrNotApplied {
		t.Errorf("повторный откат: %+v", res)
	}

	// Свой cfg с чужим путём и нашим в одной строке и отдельной строкой: чужое остаётся.
	g := newApplyFixture(t, false)
	cfg := "Other=1\r\nCommonInfoBases=C:\\keep\\a.v8i;" + g.list + "\r\nTail=2\r\n"
	if err := os.WriteFile(filepath.Join(g.x64, "1cestart.cfg"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.list, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = runBasesScript(t, OnecBasesRemove.Script, g, map[string]any{"list_path": g.list})
	if res.Status != "ok" || res.CfgChanged != 1 {
		t.Fatalf("%+v", res)
	}
	want := "Other=1\r\nCommonInfoBases=C:\\keep\\a.v8i\r\nTail=2\r\n"
	if got := string(readFile(t, filepath.Join(g.x64, "1cestart.cfg"))); got != want {
		t.Errorf("cfg после отката: %q", got)
	}
	// Не наш cfg, в котором была только наша строка: строка убрана, файл остаётся.
	h := newApplyFixture(t, false)
	if err := os.WriteFile(filepath.Join(h.x64, "1cestart.cfg"), []byte("A=1\r\nCommonInfoBases="+h.list+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runBasesScript(t, OnecBasesRemove.Script, h, map[string]any{"list_path": h.list})
	if got := string(readFile(t, filepath.Join(h.x64, "1cestart.cfg"))); got != "A=1\r\n" {
		t.Errorf("cfg: %q", got)
	}
}

func TestOnecBasesScripts_Syntax(t *testing.T) {
	ps := powershell(t)
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "w.ps1")
	const parse = `param($f)
$e=$null;$t=$null
[void][System.Management.Automation.Language.Parser]::ParseInput([System.IO.File]::ReadAllText($f),[ref]$t,[ref]$e)
if($e.Count -gt 0){$e|%{$_.Message};exit 1}
`
	if err := os.WriteFile(wrapper, []byte(parse), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"verify": OnecBasesVerify.Script, "apply": OnecBasesApply.Script, "remove": OnecBasesRemove.Script} {
		path := filepath.Join(dir, name+".ps1")
		if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, s...), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", wrapper, path).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}

// Скрипты пишут только по путям из параметра списка, его backup и папкам conf; профили пользователей не упоминаются.
func TestOnecBasesScripts_NoProfileAccess(t *testing.T) {
	for name, s := range map[string]string{"verify": OnecBasesVerify.Script, "apply": OnecBasesApply.Script, "remove": OnecBasesRemove.Script} {
		for _, bad := range []string{`C:\Users`, "AppData", "Get-ChildItem", "Invoke-Expression", "iex ", "Start-Process", "Remove-Item"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: в скрипте есть %q", name, bad)
			}
		}
	}
}
