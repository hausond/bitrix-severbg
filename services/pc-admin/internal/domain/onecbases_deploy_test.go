package domain

import (
	"strings"
	"testing"
	"time"
)

func deployItem(id, name, srvr, ref string, order int, enabled bool) OneCBaseCatalogItem {
	return OneCBaseCatalogItem{ID: id, Name: name, Srvr: srvr, Ref: ref, OrderInList: order, GUID: StableBaseGUID(srvr, ref), Enabled: enabled}
}

func TestRenderBasesList_FormatOrderAndBoundaries(t *testing.T) {
	a := deployItem("1", "Бухгалтерия", "srv-1c:1541", "buh_main", 2, true)
	b := deployItem("2", "Зарплата", "srv-1c:1541", "zup", 1, true)
	b.Folder = "/Кадры"
	off := deployItem("3", "Отключена", "srv-1c:1541", "old", 0, false)
	got, err := RenderBasesList([]OneCBaseCatalogItem{a, off, b})
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.HasPrefix(text, "\xef\xbb\xbf[Зарплата]\r\n") {
		t.Errorf("нет BOM или порядок по OrderInList нарушен: %q", text[:40])
	}
	if strings.Contains(text, "Отключена") {
		t.Error("отключённая база попала в файл")
	}
	if strings.Contains(strings.ReplaceAll(text, "\r\n", ""), "\n") || strings.Contains(strings.ReplaceAll(text, "\r\n", ""), "\r") {
		t.Error("переводы строк должны быть только CRLF")
	}
	want := "\xef\xbb\xbf[Зарплата]\r\nConnect=Srvr=\"srv-1c:1541\";Ref=\"zup\";\r\nID=" + b.GUID + "\r\nOrderInList=1\r\nFolder=/Кадры\r\n\r\n" +
		"[Бухгалтерия]\r\nConnect=Srvr=\"srv-1c:1541\";Ref=\"buh_main\";\r\nID=" + a.GUID + "\r\nOrderInList=2\r\n"
	if text != want {
		t.Errorf("текст файла:\n%q\nждём:\n%q", text, want)
	}
	// Порядок исходного набора на результат не влияет; логинов и паролей в файле нет.
	again, _ := RenderBasesList([]OneCBaseCatalogItem{b, a})
	if string(again) != text {
		t.Error("порядок входного набора не должен менять файл")
	}
	for _, k := range []string{"Usr", "Pwd", "Login", "Pass"} {
		if strings.Contains(text, k) {
			t.Errorf("в файле ключ %q", k)
		}
	}
	// Пустой набор — только BOM.
	if empty, err := RenderBasesList(nil); err != nil || string(empty) != "\xef\xbb\xbf" {
		t.Errorf("пустой набор: %q %v", empty, err)
	}
}

func TestRenderBasesList_RejectsInjection(t *testing.T) {
	for name, mut := range map[string]func(*OneCBaseCatalogItem){
		"кавычка в ref":             func(c *OneCBaseCatalogItem) { c.Ref = `x";Usr="a` },
		"точка с запятой в srvr":    func(c *OneCBaseCatalogItem) { c.Srvr = "a;b" },
		"перевод строки в названии": func(c *OneCBaseCatalogItem) { c.Name = "A\r\n[Evil]" },
		"квадратная скобка в имени": func(c *OneCBaseCatalogItem) { c.Name = "A]\r\n" },
		"перевод строки в папке":    func(c *OneCBaseCatalogItem) { c.Folder = "/a\nPwd=1" },
		"плохой guid":               func(c *OneCBaseCatalogItem) { c.GUID = "{x}\r\nPwd=1" },
		"управляющий символ в ref":  func(c *OneCBaseCatalogItem) { c.Ref = "a\x07" },
		"отрицательный порядок":     func(c *OneCBaseCatalogItem) { c.OrderInList = -1000000 },
	} {
		c := deployItem("1", "Название", "srv:1541", "ref", 0, true)
		mut(&c)
		if _, err := RenderBasesList([]OneCBaseCatalogItem{c}); err == nil {
			t.Errorf("%s: значение принято", name)
		}
	}
}

func TestBasesSetHash_StableAndSensitive(t *testing.T) {
	a := deployItem("1", "А", "s:1541", "a", 0, true)
	b := deployItem("2", "Б", "s:1541", "b", 1, true)
	if h := BasesSetHash(nil); h != "" {
		t.Errorf("пустой набор: %q", h)
	}
	h := BasesSetHash([]OneCBaseCatalogItem{a, b})
	if len(h) != 64 || h != BasesSetHash([]OneCBaseCatalogItem{b, a}) {
		t.Errorf("хэш должен быть sha256 и не зависеть от порядка: %q", h)
	}
	renamed := a
	renamed.Name = "А (новая)"
	moved := a
	moved.OrderInList = 5
	foldered := a
	foldered.Folder = "/x"
	for name, set := range map[string][]OneCBaseCatalogItem{"название": {renamed, b}, "порядок": {moved, b}, "папка": {foldered, b}, "меньше": {a}} {
		if BasesSetHash(set) == h {
			t.Errorf("изменение (%s) не меняет хэш", name)
		}
	}
	// Отключённая база в желаемый набор не входит.
	off := b
	off.Enabled = false
	if BasesSetHash([]OneCBaseCatalogItem{a, off}) != BasesSetHash([]OneCBaseCatalogItem{a}) {
		t.Error("отключённая база не должна входить в хэш")
	}
}

func TestEffectiveDeployState(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		d    BasesDeploy
		hash string
		want string
	}{
		{BasesDeploy{}, "", DeployNever},
		{BasesDeploy{State: DeployApplied, AppliedSetHash: "h", AppliedAt: &now}, "h", DeployApplied},
		{BasesDeploy{State: DeployApplied, AppliedSetHash: "h"}, "h2", DeployPending},
		{BasesDeploy{State: DeployDrift, AppliedSetHash: "h"}, "h2", DeployDrift},
		{BasesDeploy{State: DeployFailed}, "h", DeployFailed},
		{BasesDeploy{State: DeployBlocked}, "h", DeployBlocked},
	} {
		if got := EffectiveDeployState(tc.d, tc.hash); got != tc.want {
			t.Errorf("%+v / %q: %s, ждём %s", tc.d, tc.hash, got, tc.want)
		}
	}
}

func TestValidCommonListPath(t *testing.T) {
	for _, ok := range []string{DefaultCommonListPath, `D:\1c\bases.v8i`} {
		if !ValidCommonListPath(ok) {
			t.Errorf("путь отклонён: %q", ok)
		}
	}
	for _, bad := range []string{"", "ibases.v8i", `\server\share\a.v8i`, `C:\a\..\b.v8i`, `C:\a;b\c.v8i`, `C:\a"b\c.v8i`, "C:\a\nb.v8i", `C:\a\*.v8i`, `C:\a?.v8i`,
		`C:\` + strings.Repeat("a", 250)} {
		if ValidCommonListPath(bad) {
			t.Errorf("путь принят: %q", bad)
		}
	}
}
