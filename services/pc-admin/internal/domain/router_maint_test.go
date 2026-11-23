package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseStableVersionStrict(t *testing.T) {
	good := []string{"7.14.3", "6.49", "7.15.1", "6.43.16", "7.0", "10.20.30"}
	for _, s := range good {
		if _, ok := ParseStableVersion(s); !ok {
			t.Errorf("%q не принята", s)
		}
	}
	bad := []string{"", "7", "7.", ".7", "7.14.3.1", "7.15rc1", "7.16beta2", "7.14.3 (stable)", " 7.14.3", "7.14.3 ", "v7.14", "7,14", "7.14.3\n",
		"７.１４", "7.14.-3", "1e3.2", "7.14.3;", "$(7.1)", "7.14'", `7."14`, strings.Repeat("9", 20) + ".1", "99999.1"}
	for _, s := range bad {
		if _, ok := ParseStableVersion(s); ok {
			t.Errorf("%q принята, а не должна", s)
		}
	}
}

func TestVersionCompareAndState(t *testing.T) {
	cases := []struct{ installed, approved, want string }{
		{"7.14.3 (stable)", "7.14.3", UpdateCurrent},
		{"7.14 (stable)", "7.14.0", UpdateCurrent},
		{"7.14.3 (stable)", "7.15.1", UpdateOutdated},
		{"7.15.1", "7.14.9", UpdateAhead},
		{"6.49.10 (long-term)", "6.49.10", UpdateCurrent},
		{"6.48.6", "6.49.10", UpdateOutdated},
		{"6.49.10", "7.15.1", UpdateUnknown},
		{"7.15rc1 (testing)", "7.15", UpdateUnknown},
		{"7.14.3", "", UpdateUnknown},
		{"", "7.14.3", UpdateUnknown},
		{"7.9.1", "7.10", UpdateOutdated},
	}
	for _, tc := range cases {
		if got := UpdateState(tc.installed, tc.approved); got != tc.want {
			t.Errorf("UpdateState(%q, %q) = %s; ожидалось %s", tc.installed, tc.approved, got, tc.want)
		}
	}
	if RouterMajor("7.14.3 (stable)") != 7 || RouterMajor("6.49") != 6 || RouterMajor("") != 0 || RouterMajor("abc") != 0 {
		t.Error("RouterMajor")
	}
}

func TestCheckApprovedVersion(t *testing.T) {
	if v, err := CheckApprovedVersion(7, "7.15.1"); err != nil || v != "7.15.1" {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := CheckApprovedVersion(6, "6.49"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		major int
		v     string
	}{{7, "6.49"}, {6, "7.1"}, {5, "5.26"}, {8, "8.1"}, {7, "7.15rc1"}, {7, "7.15.1 (stable)"}, {7, "7.15; /system reset"}, {7, "7.15\n7.16"}, {7, ""}} {
		_, err := CheckApprovedVersion(c.major, c.v)
		var fe *FieldError
		if !errors.As(err, &fe) {
			t.Errorf("(%d, %q): ошибка = %v", c.major, c.v, err)
		}
	}
}

func TestCheckConfirmNameIsExactAndFuzzSafe(t *testing.T) {
	name := "Объект «Северный», дом 7"
	if err := CheckConfirmName(name, name); err != nil {
		t.Fatal(err)
	}
	bad := []string{"", name + " ", " " + name, strings.ToLower(name), name + "\n", "\t" + name, `"` + name + `"`, name + ";", "$(" + name + ")",
		"[" + name + "]", strings.Repeat("я", 400), name + "\x00", "Объект ‮«Северный», дом 7", "\xff\xfe", "{/system reboot}"}
	for _, s := range bad {
		var fe *FieldError
		if err := CheckConfirmName(s, name); !errors.As(err, &fe) {
			t.Errorf("%q принято", s)
		}
	}
	// Пустое название роутера — подтверждение невозможно, даже пустым словом.
	if err := CheckConfirmName("", ""); err == nil {
		t.Error("пустое название принято")
	}
}

func TestBackupFileNames(t *testing.T) {
	at := time.Date(2026, 11, 17, 15, 30, 45, 0, time.FixedZone("x", 5*3600))
	base := BackupFileBase(at)
	if base != "pcadmin-20261117-103045" {
		t.Fatalf("base = %s", base)
	}
	if !OwnBackupFile(base + ".backup") {
		t.Fatal("своё имя не принято")
	}
	for _, n := range []string{"", "pcadmin.backup", "other-20261117-103045.backup", base, base + ".backup ", base + ".rsc", "../" + base + ".backup",
		base + ".backup\n/system reset-configuration", "x" + base + ".backup"} {
		if OwnBackupFile(n) {
			t.Errorf("%q принято как своё", n)
		}
	}
	name := BackupDownloadName(RouterBackup{ID: 12, TakenAt: at})
	if name != "pcadmin-20261117-103045-12.backup" || strings.ContainsAny(name, " /\\") {
		t.Fatalf("имя вложения: %s", name)
	}
}

func TestMaintStateHelpers(t *testing.T) {
	for _, s := range []string{MaintNotReturned, MaintVersionMismatch, MaintInterrupted} {
		if !MaintAttentionState(s) {
			t.Errorf("%s не требует осмотра", s)
		}
	}
	for _, s := range []string{MaintRunning, MaintReturned, MaintUpdated, MaintFailed} {
		if MaintAttentionState(s) {
			t.Errorf("%s требует осмотра", s)
		}
	}
	if MaintDone(MaintRunning) || !MaintDone(MaintFailed) {
		t.Error("MaintDone")
	}
	u := UpdateInfo{FirmwareCurrent: "6.1", FirmwareUpgrade: "6.2"}
	if !u.FirmwareOutdated() || (UpdateInfo{FirmwareCurrent: "6.2", FirmwareUpgrade: "6.2"}).FirmwareOutdated() || (UpdateInfo{}).FirmwareOutdated() {
		t.Error("FirmwareOutdated")
	}
	if EventSeverityOf(EventMaintAttention) != SeverityCritical || IsStateEvent(EventMaintAttention) || !ValidEventKind(EventMaintAttention) {
		t.Error("вид события router_maintenance_attention")
	}
}
