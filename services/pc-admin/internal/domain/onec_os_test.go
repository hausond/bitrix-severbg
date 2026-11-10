package domain

import "testing"

func TestClassifyOS(t *testing.T) {
	cases := map[string]OSFamily{
		"Microsoft Windows 11 Pro":               OSClient,
		"Microsoft Windows 10 Корпоративная":     OSClient,
		"Microsoft Windows Server 2019 Standard": OSServer,
		"Майкрософт Windows Сервер 2016":         OSServer,
		"windows server 2022 datacenter":         OSServer,
		"":                                       OSUnknown,
		"   ":                                    OSUnknown,
		"Ubuntu 22.04":                           OSUnknown,
	}
	for in, want := range cases {
		if got := ClassifyOS(in); got != want {
			t.Errorf("%q: %s, ожидалось %s", in, got, want)
		}
	}
}

func TestOSCaption(t *testing.T) {
	cases := map[string]string{
		"Microsoft Windows 11 Pro":                     "Windows 11 Pro",
		"Microsoft Windows 10 Pro 10.0.19045":          "Windows 10 Pro",
		"Microsoft Windows Server 2019 Standard (x64)": "Windows Server 2019 Standard",
		"": "",
	}
	for in, want := range cases {
		if got := OSCaption(in); got != want {
			t.Errorf("%q: %q, ожидалось %q", in, got, want)
		}
	}
	long := OSCaption("Windows " + string(make([]rune, 0)) + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if len([]rune(long)) > maxOSCaption {
		t.Errorf("длина: %d", len([]rune(long)))
	}
}

func TestChecksFor_InstallAddsAlreadyPresent(t *testing.T) {
	f := PreflightFacts{OS64: true, SmbMapping: true, FreeBytes: 100 << 30}
	has := func(kind JobKind) (found, ok bool) {
		for _, c := range f.ChecksFor(kind, 1<<30) {
			if c.Code == UpdErrAlreadyPresent {
				return true, c.OK
			}
		}
		return false, false
	}
	if found, _ := has(KindUpdate); found {
		t.Error("для обновления проверки «1С уже есть» нет")
	}
	if found, ok := has(KindInstall); !found || !ok {
		t.Errorf("install, 1С нет: found=%v ok=%v", found, ok)
	}
	f.OnecPresent = true
	if _, ok := has(KindInstall); ok {
		t.Error("1С найдена — проверка не пройдена")
	}
	if c, bad := FirstFailed(f.ChecksFor(KindInstall, 1<<30)); !bad || c.Code != UpdErrAlreadyPresent {
		t.Errorf("первая непройденная: %+v", c)
	}
}

func TestJobCheckNew_Kind(t *testing.T) {
	j := Job{ID: "0123456789abcdef0123456789abcdef", MachineID: "0190a000-0000-7000-8000-000000000001", Version: "8.3.27.2342",
		Mode: ModeInstall, Actor: "admin.test", Kind: KindInstall}
	if err := j.CheckNew(); err != nil {
		t.Fatal(err)
	}
	j.Kind = ""
	if err := j.CheckNew(); err == nil {
		t.Error("пустой вид не допускается")
	}
	j.Kind = "other"
	if err := j.CheckNew(); err == nil {
		t.Error("неизвестный вид не допускается")
	}
}
