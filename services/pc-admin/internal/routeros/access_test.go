package routeros

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const (
	testPubKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKeyExampleKeyExampleKey123"
	testFP     = "SHA256:AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdefg"
	testPass   = "pwExample0123456789abcdefghijkl"
)

func accessSpec() AccessSpec {
	return AccessSpec{PublicKey: testPubKey, KeyType: "ed25519", Fingerprint: testFP, Password: domain.Secret(testPass), Sources: []string{"192.0.2.5"}}
}

func keyRow(fp string) string {
	return "0 user=pcadmin key-type=ed25519 fingerprint=" + fp + "\n"
}

func installFake(t *testing.T) *fakeRW {
	return newFake(t).on(userCmd("pcadmin"), "").on(groupCmd("pcadmin"), "").on(keysCmd("pcadmin"), keyRow(strings.TrimPrefix(testFP, "SHA256:")))
}

func TestInstallAccessV7(t *testing.T) {
	f := installFake(t)
	out, err := doInstallAccess(f, accessSpec())
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites(
		"/user group add name=pcadmin policy=ssh,read,write",
		userAddCmd(" address=192.0.2.5"),
		`/file add name=pcadmin_pub.txt contents="`+testPubKey+`"`,
		"/user ssh-keys import public-key-file=pcadmin_pub.txt user=pcadmin",
		"/file remove pcadmin_pub.txt",
	)
	if f.snaps != 1 {
		t.Fatalf("снимков %d", f.snaps)
	}
	// Снимок — до первой записи.
	if f.order[0] != "R:"+userCmd("pcadmin") || !(indexOf(f.order, "S") < indexOf(f.order, "W:/user group add name=pcadmin policy=ssh,read,write")) {
		t.Fatalf("порядок: %v", f.order)
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestInstallAccessV6AndExistingGroup(t *testing.T) {
	f := newFake(t).on(userCmd("pcadmin"), "").on(groupCmd("pcadmin"), "0 name=pcadmin\n").on(keysCmd("pcadmin"), keyRow(testFP))
	f.info.Version = "6.49.10 (long-term)"
	spec := accessSpec()
	spec.Sources = nil
	if _, err := doInstallAccess(f, spec); err != nil {
		t.Fatal(err)
	}
	f.wantWrites(
		"/user group set pcadmin policy=ssh,read,write",
		userAddCmd(""),
		"/file print file=pcadmin_pub",
		`/file set pcadmin_pub.txt contents="`+testPubKey+`"`,
		"/user ssh-keys import public-key-file=pcadmin_pub.txt user=pcadmin",
		"/file remove pcadmin_pub.txt",
	)
}

func TestInstallAccessRefusesExistingUser(t *testing.T) {
	f := newFake(t).on(userCmd("pcadmin"), "0 name=pcadmin\n")
	_, err := doInstallAccess(f, accessSpec())
	wantRefusal(t, err, domain.RefuseConflict)
	if len(f.writes) != 0 || f.snaps != 0 {
		t.Fatalf("записей %d, снимков %d", len(f.writes), f.snaps)
	}
}

func TestInstallAccessRollsBackOnVerifyFailure(t *testing.T) {
	f := newFake(t).on(userCmd("pcadmin"), "").on(groupCmd("pcadmin"), "").on(keysCmd("pcadmin"), "") // ключа нет
	_, err := doInstallAccess(f, accessSpec())
	var ve *VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("ошибка = %v", err)
	}
	last := f.writes[len(f.writes)-2:]
	if last[0] != "/user remove pcadmin" || last[1] != "/user group remove pcadmin" {
		t.Fatalf("откат: %v", f.writes)
	}
}

func TestInstallAccessNoRollbackOnUnknownOutcome(t *testing.T) {
	f := installFake(t)
	f.writeErr[userAddCmd(" address=192.0.2.5")] = &UnknownOutcomeError{Err: errors.New("обрыв")}
	_, err := doInstallAccess(f, accessSpec())
	var u *UnknownOutcomeError
	if !errors.As(err, &u) {
		t.Fatalf("ошибка = %v", err)
	}
	for _, w := range f.writes {
		if strings.Contains(w, " remove ") {
			t.Fatalf("откат при неизвестном исходе: %v", f.writes)
		}
	}
}

func TestInstallAccessFallbackToSSHKeysAdd(t *testing.T) {
	f := installFake(t)
	f.writeErr[`/file add name=pcadmin_pub.txt contents="`+testPubKey+`"`] = &Error{Code: CodeCommandFailed}
	if _, err := doInstallAccess(f, accessSpec()); err != nil {
		t.Fatal(err)
	}
	if got := f.writes[len(f.writes)-1]; got != `/user ssh-keys add user=pcadmin key="`+testPubKey+`"` {
		t.Fatalf("последняя запись: %s", got)
	}
}

func TestAccessSpecValidation(t *testing.T) {
	for _, s := range []AccessSpec{
		{PublicKey: testPubKey + "\n/user remove admin", Password: testPass},
		{PublicKey: `ssh-ed25519 AAAA"; /system reset-configuration`, Password: testPass},
		{PublicKey: testPubKey, Password: shortPw},
		{PublicKey: testPubKey, Password: injectPw},
	} {
		if s.validate() == nil {
			t.Errorf("спецификация принята: %+v", s)
		}
	}
	if err := accessSpec().validate(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyPresent(t *testing.T) {
	rs := recs(keyRow("SHA256:xyz") + keyRow(testFP))
	if !keyPresent(rs, testFP) || keyPresent(recs(keyRow("SHA256:другой")), testFP) {
		t.Fatal("сверка отпечатка")
	}
	// Роутер не печатает отпечаток — достаточно записи.
	if !keyPresent(recs("0 user=pcadmin key-type=ed25519\n"), testFP) {
		t.Fatal("запись без отпечатка")
	}
}

// ---- Ограничение SSH ----

func TestParseRouterClock(t *testing.T) {
	tm, name, ok := parseRouterClock("23:58:30", "nov/12/2026")
	if !ok || !name || tm.Format("2006-01-02 15:04:05") != "2026-11-12 23:58:30" {
		t.Fatalf("RouterOS 6: %v %v %v", tm, name, ok)
	}
	tm, name, ok = parseRouterClock("01:02:03", "2026-11-12")
	if !ok || name || tm.Day() != 12 {
		t.Fatalf("RouterOS 7: %v %v %v", tm, name, ok)
	}
	for _, c := range [][2]string{{"", "2026-11-12"}, {"12:00:00", ""}, {"12:00", "nov/12/2026"}, {"12:00:00", "xxx/12/2026"}, {"12:00:00", "2026-13-01"}} {
		if _, _, ok := parseRouterClock(c[0], c[1]); ok {
			t.Errorf("разобрано: %v", c)
		}
	}
	// Срок переходит через полночь: дата меняется.
	at := time.Date(2026, 11, 12, 23, 58, 30, 0, time.UTC).Add(5 * time.Minute)
	if formatRouterDate(at, true) != "nov/13/2026" || formatRouterDate(at, false) != "2026-11-13" || at.Format("15:04:05") != "00:03:30" {
		t.Fatalf("после полуночи: %s %s", formatRouterDate(at, true), at.Format("15:04:05"))
	}
}

func restrictFake(t *testing.T, prior string) *fakeRW {
	addr := ""
	if prior != "" {
		addr = " address=" + prior
	}
	return newFake(t).
		on(sshServiceCmd(), "0 name=ssh"+addr+" disabled=no\n", "0 name=ssh address=192.0.2.5 disabled=no\n").
		on(schedulerCmd(), "", "0 name=pcadmin-revert\n").
		on(activeCmd(), "0 name=pcadmin address=192.0.2.5 via=ssh\n").
		on(clockCmd, "time: 10:00:00\ndate: nov/12/2026\n")
}

func TestRestrictSSH(t *testing.T) {
	f := restrictFake(t, "10.0.0.0/8")
	fixed := time.Date(2026, 11, 12, 7, 0, 0, 0, time.UTC)
	out, err := doRestrict(f, RestrictSpec{Sources: []string{"192.0.2.5"}, Timeout: 5 * time.Minute}, func() time.Time { return fixed })
	if err != nil || out.Status != domain.WritePending || out.Prior != "10.0.0.0/8" || !out.Until.Equal(fixed.Add(5*time.Minute)) {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites(
		`/system scheduler add name=pcadmin-revert interval=0s start-date=nov/12/2026 start-time=10:05:00 policy=read,write on-event="/ip service set ssh address=10.0.0.0/8; /system scheduler remove pcadmin-revert"`,
		"/ip service set ssh address=192.0.2.5",
	)
	// Таймер ставится раньше смены адреса, снимок — до обоих.
	if !(indexOf(f.order, "S") < indexOf(f.order, "W:"+f.writes[0]) && indexOf(f.order, "W:"+f.writes[0]) < indexOf(f.order, "W:"+f.writes[1])) {
		t.Fatalf("порядок: %v", f.order)
	}
}

func TestRestrictSSHEmptyPriorAndISODate(t *testing.T) {
	f := restrictFake(t, "")
	f.on(clockCmd, "time: 23:58:30\ndate: 2026-11-12\n")
	if _, err := doRestrict(f, RestrictSpec{Sources: []string{"192.0.2.5"}, Timeout: 5 * time.Minute}, time.Now); err != nil {
		t.Fatal(err)
	}
	f.wantWrites(
		`/system scheduler add name=pcadmin-revert interval=0s start-date=2026-11-13 start-time=00:03:30 policy=read,write on-event="/ip service set ssh address=\"\"; /system scheduler remove pcadmin-revert"`,
		"/ip service set ssh address=192.0.2.5",
	)
}

func TestRestrictSSHRefusals(t *testing.T) {
	run := func(mod func(*fakeRW), spec RestrictSpec) (*fakeRW, error) {
		f := restrictFake(t, "")
		mod(f)
		_, err := doRestrict(f, spec, time.Now)
		return f, err
	}
	ok := RestrictSpec{Sources: []string{"192.0.2.5"}, Timeout: time.Minute}
	if _, err := run(func(*fakeRW) {}, RestrictSpec{Timeout: time.Minute}); true {
		wantRefusal(t, err, domain.RefuseNotConfigured)
	}
	f, err := run(func(f *fakeRW) { f.on(schedulerCmd(), "0 name=pcadmin-revert\n") }, ok)
	wantRefusal(t, err, domain.RefusePending)
	if len(f.writes) != 0 {
		t.Fatal("запись при отказе")
	}
	_, err = run(func(f *fakeRW) { f.on(activeCmd(), "0 name=pcadmin address=198.51.100.7 via=ssh\n") }, ok)
	wantRefusal(t, err, domain.RefuseSourceNotIn)
	_, err = run(func(f *fakeRW) { f.on(activeCmd(), "") }, ok)
	wantRefusal(t, err, domain.RefuseSourceUnk)
	_, err = run(func(f *fakeRW) { f.on(clockCmd, "time: ??\n") }, ok)
	wantRefusal(t, err, domain.RefuseConflict)
	_, err = run(func(f *fakeRW) { f.on(sshServiceCmd(), "0 name=ssh address=2001:db8::/32 disabled=no\n") }, ok)
	wantRefusal(t, err, domain.RefuseConflict)
	// Сухой прогон ничего не пишет.
	f = restrictFake(t, "")
	out, err := doRestrict(f, RestrictSpec{Sources: ok.Sources, Timeout: time.Minute, DryRun: true}, time.Now)
	if err != nil || out.Status != domain.WriteDryRun || len(f.writes) != 0 || f.snaps != 0 {
		t.Fatalf("сухой прогон: %+v %v", out, err)
	}
}

func TestConfirmRestrict(t *testing.T) {
	f := newFake(t).on(schedulerCmd(), "0 name=pcadmin-revert\n", "")
	out, err := doConfirm(f, []string{"192.0.2.5"})
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites("/system scheduler remove pcadmin-revert")
	// Таймера нет, адрес уже ограничен: подтверждено раньше.
	f = newFake(t).on(schedulerCmd(), "").on(sshServiceCmd(), "0 name=ssh address=192.0.2.5 disabled=no\n")
	if out, err = doConfirm(f, []string{"192.0.2.5"}); err != nil || out.Status != domain.WriteAlreadyApplied || len(f.writes) != 0 {
		t.Fatalf("повтор: %+v %v", out, err)
	}
	// Таймера нет и адрес прежний: откат уже сработал.
	f = newFake(t).on(schedulerCmd(), "").on(sshServiceCmd(), "0 name=ssh disabled=no\n")
	_, err = doConfirm(f, []string{"192.0.2.5"})
	wantRefusal(t, err, domain.RefuseReverted)
}

const (
	shortPw  = "short"
	injectPw = "pw$(x)pw$(x)pw$(x)pw$(x)"
)

// userAddCmd — ожидаемая команда создания пользователя со случайным значением входа.
func userAddCmd(tail string) string {
	return fmt.Sprintf("/user add name=pcadmin group=pcadmin password=%s%s", testPass, tail)
}
