package routeros

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

const (
	maintResource = "uptime: 3d4h\nversion: 7.14.3 (stable)\narchitecture-name: arm\nfree-hdd-space: 100.0MiB\nboard-name: hEX\n"
	maintUpdate   = "channel: stable\ninstalled-version: 7.14.3\nlatest-version: 7.15.1\nstatus: New version is available\n"
	maintRB       = "routerboard: yes\nmodel: RB750Gr3\ncurrent-firmware: 6.1\nupgrade-firmware: 6.2\n"
	backupBase    = "pcadmin-20261117-153045"
	backupFile    = backupBase + ".backup"
)

func TestMaintCommandsGolden(t *testing.T) {
	cases := map[string]string{
		rebootCmd:                 "{/system reboot}",
		firmwareCmd:               "{/system routerboard upgrade}",
		installCmd:                "/system package update install",
		updateCheckCmd:            "/system package update check-for-updates once",
		updateCheckCmdOld:         "/system package update check-for-updates",
		updatePrintCmd:            "/system package update print",
		backupSaveCmd(backupBase): "/system backup save name=pcadmin-20261117-153045 dont-encrypt=yes",
		fileRemoveCmd(backupFile): "/file remove pcadmin-20261117-153045.backup",
		fileInfoCmd(backupFile):   "/file print terse without-paging proplist=name,size where name=pcadmin-20261117-153045.backup",
		groupPolicyCmdName:        "/user group print terse without-paging proplist=name,policy where name=pcadmin",
	}
	for got, want := range cases {
		if !strings.Contains(got, want) {
			t.Errorf("команда %q не содержит %q", got, want)
		}
	}
	if rebootCmd != ":execute {/system reboot}" || firmwareCmd != ":execute {/system routerboard upgrade}" {
		t.Errorf("команды перезагрузки и прошивки: %q, %q", rebootCmd, firmwareCmd)
	}
	for _, bad := range []string{"policy", "sensitive", "password", "winbox", "api"} {
		for _, p := range strings.Split(MaintenancePolicy, ",") {
			if p == bad {
				t.Errorf("в правах обслуживания есть %q", bad)
			}
		}
	}
	if MaintenancePolicy != "ssh,read,write,reboot,test,ftp" || AccessPolicy != "ssh,read,write" {
		t.Errorf("политики: %s / %s", MaintenancePolicy, AccessPolicy)
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in      string
		n, tol  int64
		ok      bool
		comment string
	}{
		{"12567", 12567, 0, true, "точный"},
		{"0", 0, 0, true, ""},
		{"12.3KiB", 12595, 103, true, "с долей"},
		{"1.5MiB", 1572864, 104858, true, ""},
		{"100.0MiB", 104857600, 104858, true, ""},
		{"", 0, 0, false, ""},
		{"много", 0, 0, false, ""},
		{"-5", 0, 0, false, ""},
	}
	for _, tc := range cases {
		n, tol, ok := ParseSize(tc.in)
		if ok != tc.ok || (ok && (n != tc.n || tol != tc.tol)) {
			t.Errorf("ParseSize(%q) = %d, %d, %v; ожидалось %d, %d, %v", tc.in, n, tol, ok, tc.n, tc.tol, tc.ok)
		}
	}
}

func TestBackupSupportedVersions(t *testing.T) {
	for v, want := range map[string]bool{"6.42.12 (stable)": false, "6.43 (stable)": true, "6.49.10 (long-term)": true, "7.14.3 (stable)": true,
		"5.26": false, "": false, "6.9": false} {
		if got := backupSupported(v); got != want {
			t.Errorf("backupSupported(%q) = %v", v, got)
		}
	}
}

// ---- Бэкап по настоящему SSH и SCP ----

type scpMode int

const (
	scpOK scpMode = iota
	scpUnsupported
	scpHugeHeader
	scpTruncated
)

// backupRouter — поддельный роутер для бэкапа: команды чтения и записи, файл появляется после `backup save`, SCP по режиму.
func backupRouter(t *testing.T, rec *recorder, content []byte, remoteSize string, mode scpMode, version string) *sshxtest.Server {
	t.Helper()
	saved := false
	resource := strings.Replace(maintResource, "7.14.3 (stable)", version, 1)
	outputs := map[string]string{CmdIdentity: identityV7, CmdResource: resource, CmdRouterboard: routerboardV7,
		updatePrintCmd: maintUpdate}
	h := func(cmd string, _ []byte) sshxtest.Reply {
		rec.mu.Lock()
		rec.cmds = append(rec.cmds, cmd)
		rec.mu.Unlock()
		switch cmd {
		case backupSaveCmd(backupBase):
			saved = true
			return sshxtest.Reply{}
		case fileInfoCmd(backupFile):
			if saved {
				return sshxtest.Reply{Stdout: []byte("0 name=" + backupFile + " size=" + remoteSize + "\n")}
			}
			return sshxtest.Reply{}
		case fileRemoveCmd(backupFile):
			saved = false
			return sshxtest.Reply{}
		}
		if o, ok := outputs[cmd]; ok {
			return sshxtest.Reply{Stdout: []byte(o)}
		}
		return sshxtest.Reply{Stderr: []byte("bad command name"), Exit: 1}
	}
	inter := func(cmd string, ch ssh.Channel) (bool, int) {
		if cmd != "scp -f "+backupFile || mode == scpUnsupported {
			return false, 0
		}
		rd := bufio.NewReader(ch)
		_, _ = rd.ReadByte()
		size := len(content)
		if mode == scpHugeHeader {
			size = 1 << 30
		}
		_, _ = fmt.Fprintf(ch, "C0600 %d %s\n", size, backupFile)
		_, _ = rd.ReadByte()
		if mode == scpHugeHeader {
			return true, 1
		}
		if mode == scpTruncated {
			_, _ = ch.Write(content[:len(content)/2])
			_ = ch.Close()
			return true, 0
		}
		_, _ = ch.Write(content)
		_, _ = ch.Write([]byte{0})
		_, _ = io.ReadFull(rd, make([]byte, 1))
		return true, 0
	}
	return sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: h, Interactive: inter})
}

func backupSpec(max int64) BackupSpec { return BackupSpec{Base: backupBase, MaxBytes: max} }

func TestBackupOverSSHAndSCP(t *testing.T) {
	content := []byte("бинарный-бэкап-example-0123456789")
	rec := &recorder{}
	srv := backupRouter(t, rec, content, fmt.Sprint(len(content)), scpOK, "7.14.3 (stable)")
	var got BackupData
	hooks := WriteHooks{Backup: func(_ context.Context, b BackupData) error { got = b; return nil }}
	res, err := newClient(srv, nil).CreateBackup(context.Background(), target(srv), backupSpec(1<<20), hooks)
	if err != nil || res.Status != domain.WriteApplied || res.Size != int64(len(content)) {
		t.Fatalf("итог %+v, ошибка %v", res, err)
	}
	sum := sha256.Sum256(content)
	if string(got.Content) != string(content) || got.SHA256 != hex.EncodeToString(sum[:]) || res.SHA256 != got.SHA256 {
		t.Fatalf("содержимое или хеш не совпали")
	}
	cmds := rec.commands()
	if cmds[len(cmds)-1] != fileRemoveCmd(backupFile) {
		t.Fatalf("файл на роутере не удалён последней командой: %v", cmds)
	}
	for _, c := range cmds {
		if strings.Contains(c, "/export") {
			t.Fatalf("снимок конфигурации при бэкапе: %v", cmds)
		}
	}
}

func TestBackupFailuresRemoveRouterFile(t *testing.T) {
	content := []byte("0123456789abcdef")
	ok := WriteHooks{Backup: func(context.Context, BackupData) error { return nil }}
	cases := []struct {
		name       string
		remoteSize string
		mode       scpMode
		max        int64
		hooks      WriteHooks
		check      func(error) bool
	}{
		{"размер на роутере не равен принятому", "999", scpOK, 1 << 20, ok, func(err error) bool { var v *VerifyError; return errors.As(err, &v) }},
		{"файл больше предела по сведениям роутера", "2000000", scpOK, 1 << 20, ok, func(err error) bool { var f *FetchError; return errors.As(err, &f) && f.TooLarge }},
		{"заголовок SCP больше предела", "16", scpHugeHeader, 1 << 20, ok, func(err error) bool { var f *FetchError; return errors.As(err, &f) && f.TooLarge }},
		{"SCP не поддерживается", "16", scpUnsupported, 1 << 20, ok, func(err error) bool { var f *FetchError; return errors.As(err, &f) && f.Unsupported }},
		{"обрыв передачи", "16", scpTruncated, 1 << 20, ok, func(err error) bool { var f *FetchError; return errors.As(err, &f) }},
		{"сохранитель отказал", "16", scpOK, 1 << 20, WriteHooks{Backup: func(context.Context, BackupData) error { return errors.New("база недоступна") }},
			func(err error) bool { var s *SnapshotError; return errors.As(err, &s) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			srv := backupRouter(t, rec, content, tc.remoteSize, tc.mode, "7.14.3 (stable)")
			_, err := newClient(srv, func(c *Config) { c.ScpHeaderTimeout = 300 * time.Millisecond }).CreateBackup(context.Background(), target(srv), backupSpec(tc.max), tc.hooks)
			if err == nil || !tc.check(err) {
				t.Fatalf("ошибка = %v", err)
			}
			cmds := rec.commands()
			if cmds[len(cmds)-1] != fileRemoveCmd(backupFile) {
				t.Fatalf("файл на роутере не удалён: %v", cmds)
			}
		})
	}
}

func TestBackupRefusedOnOldVersionAndDryRun(t *testing.T) {
	rec := &recorder{}
	srv := backupRouter(t, rec, []byte("x"), "1", scpOK, "6.42.12 (stable)")
	_, err := newClient(srv, nil).CreateBackup(context.Background(), target(srv), backupSpec(1<<20), WriteHooks{})
	var mr *domain.MaintRefusal
	if !errors.As(err, &mr) || mr.Code != domain.RefuseBackupUnavailable {
		t.Fatalf("ошибка = %v", err)
	}
	for _, c := range rec.commands() {
		if strings.Contains(c, "backup save") {
			t.Fatalf("бэкап создан на старой версии: %v", rec.commands())
		}
	}
	// dry_run: проверки без записи.
	rec2 := &recorder{}
	srv2 := backupRouter(t, rec2, []byte("x"), "1", scpOK, "7.14.3 (stable)")
	spec := backupSpec(1 << 20)
	spec.DryRun = true
	res, err := newClient(srv2, nil).CreateBackup(context.Background(), target(srv2), spec, WriteHooks{})
	if err != nil || res.Status != domain.WriteDryRun {
		t.Fatalf("итог %+v, ошибка %v", res, err)
	}
	for _, c := range rec2.commands() {
		if strings.Contains(c, "backup save") || strings.Contains(c, "scp") {
			t.Fatalf("запись при dry_run: %v", rec2.commands())
		}
	}
}

func TestScpRejectsForeignFileName(t *testing.T) {
	for _, name := range []string{"config.rsc", "../etc/passwd", "pcadmin-1.backup", `pcadmin-20261117-153045.backup; /system reset-configuration`, "pcadmin-20261117-153045.backup\n"} {
		if domain.OwnBackupFile(name) {
			t.Errorf("чужое имя принято как своё: %q", name)
		}
	}
	if !domain.OwnBackupFile(backupFile) {
		t.Error("своё имя не принято")
	}
}

func TestCheckUpdatesAndStateOverSSH(t *testing.T) {
	rec := &recorder{}
	outs := okOutputs()
	outs[CmdResource] = sshxtest.Reply{Stdout: []byte(maintResource)}
	outs[CmdRouterboard] = sshxtest.Reply{Stdout: []byte(maintRB)}
	outs[updateCheckCmd] = sshxtest.Reply{}
	outs[updatePrintCmd] = sshxtest.Reply{Stdout: []byte(maintUpdate)}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec, outs)})
	c := newClient(srv, func(c *Config) { c.CmdTimeout = time.Second })
	chk, err := c.CheckUpdates(context.Background(), target(srv))
	if err != nil {
		t.Fatal(err)
	}
	s := chk.Snapshot
	if s.Latest != "7.15.1" || s.Channel != "stable" || s.Installed != "7.14.3" || s.Arch != "arm" || s.FreeSpace != 104857600 ||
		s.FWCurrent != "6.1" || s.FWUpgrade != "6.2" || s.UpdateError() {
		t.Fatalf("снимок: %+v", s)
	}
	for _, c := range rec.commands() {
		if strings.Contains(c, "install") || strings.Contains(c, "reboot") {
			t.Fatalf("лишняя команда: %s", c)
		}
	}
	// Запасной вариант проверки без `once` на старом роутере.
	rec2 := &recorder{}
	outs2 := okOutputs()
	outs2[CmdResource] = sshxtest.Reply{Stdout: []byte(maintResource)}
	outs2[updateCheckCmd] = sshxtest.Reply{Stderr: []byte("expected end of command"), Exit: 1}
	outs2[updateCheckCmdOld] = sshxtest.Reply{}
	outs2[updatePrintCmd] = sshxtest.Reply{Stdout: []byte(maintUpdate)}
	srv2 := sshxtest.NewServer(t, sshxtest.Options{Password: secretValue, Handler: routerOS(rec2, outs2)})
	if _, err := newClient(srv2, nil).CheckUpdates(context.Background(), target(srv2)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rec2.commands(), "|"), updateCheckCmdOld) {
		t.Fatalf("запасная команда не использована: %v", rec2.commands())
	}
	// State только читает.
	snap, _, err := c.State(context.Background(), target(srv))
	if err != nil || snap.Version == "" || !snap.HasUptime {
		t.Fatalf("State: %+v %v", snap, err)
	}
}

// ---- Логика действий на заглушке сеанса ----

type fakeM struct {
	*fakeRW
	runs      []string
	launches  []string
	launchErr map[string]error
	runErr    map[string]error
	fetchData []byte
	fetchErr  error
	saved     [][]byte
	saveErr   error
	waits     int
}

func newFakeM(t *testing.T) *fakeM {
	f := newFake(t)
	f.info = Info{Version: "7.14.3 (stable)", Uptime: 100, HasUptime: true, Routerboard: true}
	return &fakeM{fakeRW: f, launchErr: map[string]error{}, runErr: map[string]error{}}
}

func (f *fakeM) snapshotReads() *fakeM {
	f.on(CmdResource, maintResource).on(updatePrintCmd, maintUpdate).on(CmdRouterboard, maintRB)
	return f
}

func (f *fakeM) Run(cmd string, _ func(string) bool) (string, error) {
	f.order = append(f.order, "X:"+cmd)
	f.runs = append(f.runs, cmd)
	return "", f.runErr[cmd]
}

func (f *fakeM) Launch(cmd string) error {
	f.order = append(f.order, "L:"+cmd)
	f.launches = append(f.launches, cmd)
	return f.launchErr[cmd]
}

func (f *fakeM) Wait(time.Duration) error { f.waits++; return nil }

func (f *fakeM) Fetch(string, int64) ([]byte, error) { return f.fetchData, f.fetchErr }

func (f *fakeM) SaveBackup(c []byte, _ string) error {
	f.order = append(f.order, "B")
	f.saved = append(f.saved, c)
	return f.saveErr
}

func TestRebootSnapshotThenLaunch(t *testing.T) {
	f := newFakeM(t).snapshotReads()
	out, err := doReboot(f, MaintSpec{Kind: domain.MaintReboot})
	if err != nil || out.Status != "started" || out.Before.Uptime != 100 || out.Before.Arch != "arm" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if f.snaps != 1 || len(f.launches) != 1 || f.launches[0] != rebootCmd {
		t.Fatalf("снимков %d, запуски %v", f.snaps, f.launches)
	}
	// Снимок «до» — раньше команды.
	si, li := -1, -1
	for i, o := range f.order {
		if o == "S" {
			si = i
		}
		if strings.HasPrefix(o, "L:") {
			li = i
		}
	}
	if si < 0 || li < si {
		t.Fatalf("порядок: %v", f.order)
	}
	// Снимок не получился — команды нет.
	g := newFakeM(t).snapshotReads()
	g.snapErr = &SnapshotError{Err: errors.New("x")}
	if _, err := doReboot(g, MaintSpec{Kind: domain.MaintReboot}); err == nil || len(g.launches) != 0 {
		t.Fatalf("после неудачного снимка: %v, запуски %v", err, g.launches)
	}
	// dry_run: ничего не меняется.
	d := newFakeM(t).snapshotReads()
	out, err = doReboot(d, MaintSpec{Kind: domain.MaintReboot, DryRun: true})
	if err != nil || out.Status != domain.WriteDryRun || d.snaps != 0 || len(d.launches) != 0 {
		t.Fatalf("dry_run: %+v %v снимков %d", out, err, d.snaps)
	}
	// Команда не ушла — ошибка без итога «started».
	e := newFakeM(t).snapshotReads()
	e.launchErr[rebootCmd] = &Error{Code: CodeCommandFailed}
	if _, err := doReboot(e, MaintSpec{Kind: domain.MaintReboot}); err == nil {
		t.Fatal("ожидалась ошибка")
	}
}

func updFake(t *testing.T, mod func(*fakeM)) *fakeM {
	f := newFakeM(t)
	f.on(updateCheckCmd, "") // не используется Read, но Run пишет в runs
	f.on(CmdResource, maintResource).on(updatePrintCmd, maintUpdate).on(CmdRouterboard, maintRB)
	f.on(fileInfoCmd(backupFile), "", "0 name="+backupFile+" size=16\n")
	f.fetchData = []byte("0123456789abcdef")
	if mod != nil {
		mod(f)
	}
	return f
}

func installSpec() MaintSpec {
	return MaintSpec{Kind: domain.MaintUpdate, Approved: "7.15.1", MinFree: 30 << 20, Backup: backupSpec(1 << 20)}
}

func TestInstallOrderSnapshotBackupThenInstall(t *testing.T) {
	f := updFake(t, nil)
	out, err := doInstall(f, installSpec())
	if err != nil || out.Status != "started" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if len(f.launches) != 1 || f.launches[0] != installCmd || f.snaps != 1 || len(f.saved) != 1 {
		t.Fatalf("запуски %v, снимков %d, бэкапов %d", f.launches, f.snaps, len(f.saved))
	}
	idx := func(prefix string) int {
		for i, o := range f.order {
			if strings.HasPrefix(o, prefix) {
				return i
			}
		}
		return -1
	}
	if !(idx("S") < idx("B") && idx("B") < idx("L:")) {
		t.Fatalf("порядок: %v", f.order)
	}
	// Бэкап «до» не получился — обновления нет.
	g := updFake(t, func(g *fakeM) { g.fetchErr = &FetchError{Unsupported: true} })
	if _, err := doInstall(g, installSpec()); err == nil || len(g.launches) != 0 {
		t.Fatalf("после неудачного бэкапа: %v, запуски %v", err, g.launches)
	}
	// Снимок не получился — нет ни бэкапа, ни обновления.
	h := updFake(t, func(h *fakeM) { h.snapErr = &SnapshotError{Err: errors.New("x")} })
	if _, err := doInstall(h, installSpec()); err == nil || len(h.launches) != 0 || len(h.saved) != 0 {
		t.Fatalf("после неудачного снимка: %v", err)
	}
	// dry_run.
	d := updFake(t, nil)
	spec := installSpec()
	spec.DryRun = true
	if out, err := doInstall(d, spec); err != nil || out.Status != domain.WriteDryRun || len(d.launches) != 0 || d.snaps != 0 || len(d.saved) != 0 {
		t.Fatalf("dry_run: %+v %v", out, err)
	}
}

func TestCheckInstallableConditions(t *testing.T) {
	base := MaintSnapshot{Version: "7.14.3 (stable)", Latest: "7.15.1", Installed: "7.14.3", Channel: "stable", StatusText: "New version is available",
		Arch: "arm", FreeSpace: 100 << 20}
	spec := MaintSpec{Approved: "7.15.1", MinFree: 30 << 20}
	cases := []struct {
		name string
		mod  func(*MaintSnapshot, *MaintSpec)
		code string
	}{
		{"всё хорошо", func(*MaintSnapshot, *MaintSpec) {}, ""},
		{"последняя версия не равна разрешённой", func(s *MaintSnapshot, _ *MaintSpec) { s.Latest = "7.16" }, domain.RefuseNotApproved},
		{"разрешённая раньше последней", func(_ *MaintSnapshot, sp *MaintSpec) { sp.Approved = "7.14.5" }, domain.RefuseNotApproved},
		{"смена мажора 6→7", func(s *MaintSnapshot, _ *MaintSpec) { s.Version = "6.49.10 (long-term)" }, domain.RefuseMajorUpgrade},
		{"понижение", func(s *MaintSnapshot, _ *MaintSpec) { s.Version = "7.16 (stable)" }, domain.RefuseMajorUpgrade},
		{"уже разрешённая", func(s *MaintSnapshot, _ *MaintSpec) { s.Version = "7.15.1 (stable)" }, domain.RefuseNotReady},
		{"нехватка места", func(s *MaintSnapshot, _ *MaintSpec) { s.FreeSpace = 5 << 20 }, domain.RefuseInsufficientSpace},
		{"место не определено", func(s *MaintSnapshot, _ *MaintSpec) { s.FreeSpace = -1 }, domain.RefuseInsufficientSpace},
		{"архитектура не определена", func(s *MaintSnapshot, _ *MaintSpec) { s.Arch = "" }, domain.RefuseNotReady},
		{"роутер не получил сведения", func(s *MaintSnapshot, _ *MaintSpec) { s.StatusText, s.Latest = "ERROR: could not resolve host", "" }, domain.RefuseNotReady},
		{"rc не поддерживается", func(s *MaintSnapshot, _ *MaintSpec) { s.Latest = "7.15rc1" }, domain.RefuseNotReady},
		{"версия роутера не разобрана", func(s *MaintSnapshot, _ *MaintSpec) { s.Version = "" }, domain.RefuseNotReady},
	}
	for _, tc := range cases {
		s, sp := base, spec
		tc.mod(&s, &sp)
		err := checkInstallable(s, sp)
		if tc.code == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		var mr *domain.MaintRefusal
		if !errors.As(err, &mr) || mr.Code != tc.code {
			t.Errorf("%s: ошибка = %v; ожидался %s", tc.name, err, tc.code)
		}
	}
}

func TestInstallRefusalsSendNoCommands(t *testing.T) {
	f := updFake(t, func(f *fakeM) {
		f.reads[updatePrintCmd] = []string{"channel: stable\ninstalled-version: 7.14.3\nlatest-version: 7.16.0\nstatus: New version is available\n"}
	})
	_, err := doInstall(f, installSpec())
	var mr *domain.MaintRefusal
	if !errors.As(err, &mr) || mr.Code != domain.RefuseNotApproved {
		t.Fatalf("ошибка = %v", err)
	}
	if len(f.launches) != 0 || f.snaps != 0 || len(f.writes) != 0 {
		t.Fatalf("команды при отказе: запуски %v, снимков %d", f.launches, f.snaps)
	}
	// Не разрешённой версии нет вообще.
	g := updFake(t, nil)
	spec := installSpec()
	spec.Approved = ""
	if _, err := doInstall(g, spec); !errors.As(err, &mr) || mr.Code != domain.RefuseNotApproved {
		t.Fatalf("без разрешённой версии: %v", err)
	}
}

func TestFirmwareConditionsAndFlow(t *testing.T) {
	jobs := func(f *fakeM, outs ...string) { f.on(jobsCmd, outs...) }
	// Нормальный ход: задание с routerboard ещё идёт, затем исчезает; только потом перезагрузка.
	f := newFakeM(t).snapshotReads()
	jobs(f, "0 type=execute command=\"/system routerboard upgrade\"\n", "")
	out, err := doFirmware(f, MaintSpec{Kind: domain.MaintFirmware})
	if err != nil || out.Status != "started" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if strings.Join(f.launches, "|") != firmwareCmd+"|"+rebootCmd || f.snaps != 1 {
		t.Fatalf("запуски %v, снимков %d", f.launches, f.snaps)
	}
	// Список заданий недоступен — перезагрузки нет, исход firmware_unconfirmed.
	g := newFakeM(t).snapshotReads()
	g.readErr[jobsCmd] = &Error{Code: CodeCommandFailed}
	g.on(jobsCmd, "")
	_, err = doFirmware(g, MaintSpec{Kind: domain.MaintFirmware})
	var fu *FirmwareUnconfirmedError
	if !errors.As(err, &fu) {
		t.Fatalf("ошибка = %v", err)
	}
	for _, l := range g.launches {
		if l == rebootCmd {
			t.Fatal("перезагрузка без подтверждения конца записи")
		}
	}
	// Задание не заканчивается — тоже без перезагрузки.
	h := newFakeM(t).snapshotReads()
	jobs(h, "0 type=execute command=\"/system routerboard upgrade\"\n")
	if _, err := doFirmware(h, MaintSpec{Kind: domain.MaintFirmware}); !errors.As(err, &fu) {
		t.Fatalf("бесконечное задание: %v", err)
	}
	for _, l := range h.launches {
		if l == rebootCmd {
			t.Fatal("перезагрузка при незавершённой записи")
		}
	}
	// Прошивка уже актуальна, нет routerboard, версии не прочитаны — отказ без команд.
	for name, mod := range map[string]func(*fakeM){
		"актуальна": func(f *fakeM) {
			f.reads[CmdRouterboard] = []string{"routerboard: yes\nmodel: X\ncurrent-firmware: 6.2\nupgrade-firmware: 6.2\n"}
		},
		"нет платы":    func(f *fakeM) { f.info.Routerboard = false },
		"не прочитана": func(f *fakeM) { f.reads[CmdRouterboard] = []string{"routerboard: yes\n"} },
	} {
		x := newFakeM(t).snapshotReads()
		mod(x)
		_, err := doFirmware(x, MaintSpec{Kind: domain.MaintFirmware})
		var mr *domain.MaintRefusal
		if !errors.As(err, &mr) || mr.Code != domain.RefuseNotReady || len(x.launches) != 0 || x.snaps != 0 {
			t.Errorf("%s: ошибка = %v, запуски %v", name, err, x.launches)
		}
	}
}

func TestSetMaintenancePolicyReadBack(t *testing.T) {
	cmdSet := "/user group set pcadmin policy=" + MaintenancePolicy
	f := newFake(t).on(groupPolicyCmdName, "0 name=pcadmin policy=ssh,read,write\n", "0 name=pcadmin policy=write,read,ssh,reboot,test,ftp\n")
	out, err := doSetMaintenance(f, true, false)
	if err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	f.wantWrites(cmdSet)
	if f.snaps != 1 {
		t.Fatalf("снимков %d", f.snaps)
	}
	// Уже включено.
	g := newFake(t).on(groupPolicyCmdName, "0 name=pcadmin policy=ssh,read,write,reboot,test,ftp\n")
	if out, err := doSetMaintenance(g, true, false); err != nil || out.Status != domain.WriteAlreadyApplied {
		t.Fatalf("уже включено: %+v %v", out, err)
	}
	g.wantWrites()
	// Проверка не подтвердила (роутер оставил прежние права).
	h := newFake(t).on(groupPolicyCmdName, "0 name=pcadmin policy=ssh,read,write\n")
	if _, err := doSetMaintenance(h, true, false); err == nil {
		t.Fatal("ожидалась ошибка проверки")
	} else if _, ok := err.(*VerifyError); !ok {
		t.Fatalf("ошибка = %v", err)
	}
	// Выключение возвращает ssh,read,write; dry_run ничего не пишет; группы нет — отказ.
	d := newFake(t).on(groupPolicyCmdName, "0 name=pcadmin policy=ssh,read,write,reboot,test,ftp\n", "0 name=pcadmin policy=ssh,read,write\n")
	if out, err := doSetMaintenance(d, false, false); err != nil || out.Status != domain.WriteApplied {
		t.Fatalf("выключение: %+v %v", out, err)
	}
	d.wantWrites("/user group set pcadmin policy=ssh,read,write")
	dr := newFake(t).on(groupPolicyCmdName, "0 name=pcadmin policy=ssh,read,write\n")
	if out, err := doSetMaintenance(dr, true, true); err != nil || out.Status != domain.WriteDryRun {
		t.Fatalf("dry_run: %+v %v", out, err)
	}
	dr.wantWrites()
	n := newFake(t).on(groupPolicyCmdName, "")
	wantRefusal(t, func() error { _, err := doSetMaintenance(n, true, false); return err }(), domain.RefuseNotConfigured)
}
