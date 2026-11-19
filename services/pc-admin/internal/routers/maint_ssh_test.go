package routers

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/sshx/sshxtest"
)

// Сквозная проверка обслуживания: настоящий routeros.Client, настоящий SSH (sshxtest), поддельный роутер с состоянием —
// версия, аптайм, файлы, права группы, перезагрузка с отрывом соединения и возвратом. Запись разрешает подмена Guard в тесте
// (на роли dev настоящий режим all не стартует).

type fakeROS struct {
	mu        sync.Mutex
	version   string
	latest    string
	pending   string // версия после следующей установки
	bootAt    time.Time
	upBase    time.Duration
	policy    string
	free      string
	fwCur     string
	fwUp      string
	files     map[string][]byte
	content   []byte
	down      atomic.Bool
	noReturn  bool // после перезагрузки не возвращается
	noReboot  bool // команда перезагрузки молча ничего не делает
	scpOff    bool
	commands  []string
	downFor   time.Duration
	jobsLeft  int
	firmware  bool // после перезагрузки применяет прошивку
	fwBroken  bool // команда записи прошивки ничего не делает
	installed int
}

func newFakeROS() *fakeROS {
	return &fakeROS{version: "7.14.3 (stable)", latest: "7.15.1", pending: "7.15.1 (stable)", bootAt: time.Now(), upBase: 3 * time.Hour,
		policy: "ssh,read,write", free: "100.0MiB", fwCur: "6.1", fwUp: "6.2", files: map[string][]byte{}, downFor: 150 * time.Millisecond,
		content: []byte(strings.Repeat("BINARY-BACKUP-EXAMPLE-", 150))}
}

func (r *fakeROS) uptime() int64 { return int64((r.upBase + time.Since(r.bootAt)) / time.Second) }

func (r *fakeROS) cmds() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.commands, "\n")
}

func (r *fakeROS) restart(newVersion string) {
	r.down.Store(true)
	time.AfterFunc(r.downFor, func() {
		r.mu.Lock()
		if newVersion != "" {
			r.version = newVersion
		}
		if r.firmware {
			r.fwCur = r.fwUp
		}
		r.bootAt, r.upBase = time.Now(), 0
		r.mu.Unlock()
		if !r.noReturn {
			r.down.Store(false)
		}
	})
}

func (r *fakeROS) handle(cmd string, _ []byte) sshxtest.Reply {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = append(r.commands, cmd)
	out := func(s string) sshxtest.Reply { return sshxtest.Reply{Stdout: []byte(s)} }
	switch {
	case cmd == routeros.CmdIdentity:
		return out("  name: router-example-1\n")
	case cmd == routeros.CmdResource:
		return out(fmt.Sprintf("uptime: %ds\nversion: %s\narchitecture-name: arm\nfree-hdd-space: %s\nboard-name: hEX\n", r.uptime(), r.version, r.free))
	case cmd == routeros.CmdRouterboard:
		return out("routerboard: yes\nmodel: RB750Gr3\ncurrent-firmware: " + r.fwCur + "\nupgrade-firmware: " + r.fwUp + "\n")
	case cmd == "/system package update check-for-updates once":
		return sshxtest.Reply{}
	case cmd == "/system package update print":
		return out("channel: stable\ninstalled-version: " + strings.Fields(r.version)[0] + "\nlatest-version: " + r.latest + "\nstatus: New version is available\n")
	case cmd == "/user group print terse without-paging proplist=name,policy where name=pcadmin":
		return out("0 name=pcadmin policy=" + r.policy + "\n")
	case strings.HasPrefix(cmd, "/user group set pcadmin policy="):
		r.policy = strings.TrimPrefix(cmd, "/user group set pcadmin policy=")
		return sshxtest.Reply{}
	case cmd == "/export hide-sensitive":
		return out("# by RouterOS " + r.version + "\n/ip address\nadd address=192.0.2.1/24\n")
	case strings.HasPrefix(cmd, "/system backup save name="):
		name := strings.TrimPrefix(strings.Fields(cmd)[3], "name=")
		r.files[name+".backup"] = r.content
		return sshxtest.Reply{}
	case strings.HasPrefix(cmd, "/file print terse without-paging proplist=name,size where name="):
		name := cmd[strings.LastIndex(cmd, "=")+1:]
		if b, ok := r.files[name]; ok {
			return out(fmt.Sprintf("0 name=%s size=%d\n", name, len(b)))
		}
		return sshxtest.Reply{}
	case strings.HasPrefix(cmd, "/file remove "):
		delete(r.files, strings.TrimPrefix(cmd, "/file remove "))
		return sshxtest.Reply{}
	case cmd == ":execute {/system reboot}":
		if !r.noReboot {
			r.restart("")
		}
		return sshxtest.Reply{Drop: !r.noReboot}
	case cmd == "/system package update install":
		r.installed++
		r.restart(r.pending)
		return sshxtest.Reply{Drop: true}
	case cmd == ":execute {/system routerboard upgrade}":
		r.firmware, r.jobsLeft = !r.fwBroken, 1
		return sshxtest.Reply{}
	case cmd == "/system script job print terse without-paging":
		if r.jobsLeft > 0 {
			r.jobsLeft--
			return out("0 type=execute command=\"/system routerboard upgrade\"\n")
		}
		return sshxtest.Reply{}
	}
	return sshxtest.Reply{Stderr: []byte("bad command name"), Exit: 1}
}

func (r *fakeROS) scp(cmd string, ch ssh.Channel) (bool, int) {
	if !strings.HasPrefix(cmd, "scp -f ") || r.scpOff {
		return false, 0
	}
	r.mu.Lock()
	data, ok := r.files[strings.TrimPrefix(cmd, "scp -f ")]
	r.mu.Unlock()
	if !ok {
		return false, 0
	}
	rd := bufio.NewReader(ch)
	_, _ = rd.ReadByte()
	_, _ = fmt.Fprintf(ch, "C0600 %d f\n", len(data))
	_, _ = rd.ReadByte()
	_, _ = ch.Write(data)
	_, _ = ch.Write([]byte{0})
	_, _ = io.ReadFull(rd, make([]byte, 1))
	return true, 0
}

type sshEnv struct {
	*wenv
	ros *fakeROS
	srv *sshxtest.Server
}

func newSSHEnv(t *testing.T, mod func(*fakeROS)) *sshEnv {
	t.Helper()
	ros := newFakeROS()
	if mod != nil {
		mod(ros)
	}
	srv := sshxtest.NewServer(t, sshxtest.Options{Password: pwOne, Handler: ros.handle, Interactive: ros.scp})
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		if ros.down.Load() {
			return nil, errors.New("роутер перезагружается")
		}
		return srv.Dial(ctx, network, "")
	}
	client := routeros.New(routeros.Config{DialTimeout: 2 * time.Second, CmdTimeout: 2 * time.Second, SessionTimeout: 10 * time.Second,
		ScpHeaderTimeout: time.Second, Dial: dial})
	cfg := MaintConfig{PollReboot: 20 * time.Millisecond, PollUpdate: 20 * time.Millisecond, RebootWait: 3 * time.Second, UpdateWait: 3 * time.Second,
		NotStartedAfter: 400 * time.Millisecond, RebootCooldown: time.Minute, MinFree: 30 << 20, BackupKeep: 4}
	w := newWEnv(t, func(o *Options) {
		o.Checker, o.Writer, o.Maint, o.MaintCfg = client, client, client, cfg
	})
	return &sshEnv{wenv: w, ros: ros, srv: srv}
}

// router — роутер с ключом сервиса: вход по паролю администратора для проверки, затем доступ по ключу, права обслуживания выключены.
func (e *sshEnv) router() string {
	e.t.Helper()
	ctx := context.Background()
	id := e.add(pwOne)
	if _, err := e.svc.Check(ctx, who, id); err != nil {
		e.t.Fatal(err)
	}
	f := false
	if _, err := e.st.UpdateRouter(ctx, id, domain.RouterPatch{ReadOnly: &f}, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterUpdate, Result: domain.ResultOK}); err != nil {
		e.t.Fatal(err)
	}
	key, err := routerkeys.Generate(routerkeys.TypeFor("7.14.3"))
	if err != nil {
		e.t.Fatal(err)
	}
	_ = e.keys.Save(id, key.PrivatePEM)
	sg, _ := routerkeys.Signer(key.PrivatePEM)
	e.srv.AuthorizeKey(sg.PublicKey())
	now := e.clock()
	if _, err := e.st.SaveRouterAccess(ctx, id, domain.RouterAccess{Username: domain.AccessUser, KeyType: key.Type, Fingerprint: key.Fingerprint, InstalledAt: now},
		false, now, domain.AuditRecord{Actor: "t", Action: domain.ActionRouterInstallAccess, Result: domain.ResultOK}); err != nil {
		e.t.Fatal(err)
	}
	e.advance(2 * time.Minute)
	return id
}

func (e *sshEnv) waitOp(id string) domain.MaintenanceOp {
	e.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		op, err := e.st.LatestMaintenance(context.Background(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if op != nil && op.State != domain.MaintRunning {
			return *op
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatal("операция не завершилась")
	return domain.MaintenanceOp{}
}

func (e *sshEnv) idle() {
	e.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for e.svc.FleetBusy() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	e.advance(11 * time.Minute)
}

func TestMaintEndToEndOverSSH(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, nil)
	id := e.router()

	// 1. Права обслуживания: вход администратором по паролю, права группы меняются и проверяются чтением.
	if _, err := e.svc.CreateBackup(ctx, who, id, domain.BackupManual, false); err == nil {
		t.Fatal("бэкап без прав обслуживания выполнен")
	}
	out, err := e.svc.SetMaintenanceAccess(ctx, who, id, true, MaintAccessConfirm, false)
	if err != nil || out.Status != domain.WriteApplied || !out.Router.Access.Maintenance || e.ros.policy != routeros.MaintenancePolicy {
		t.Fatalf("права: %+v %v (%s)", out, err, e.ros.policy)
	}
	e.advance(2 * time.Minute)

	// 2. Проверка обновлений и статус относительно разрешённой версии.
	if _, err := e.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
		t.Fatal(err)
	}
	up, err := e.svc.CheckUpdates(ctx, who, id)
	if err != nil || up.Info.Latest != "7.15.1" || up.State != domain.UpdateOutdated || up.Info.Architecture != "arm" || up.Info.FirmwareUpgrade != "6.2" {
		t.Fatalf("проверка: %+v %v", up, err)
	}
	e.advance(2 * time.Minute)

	// 3. Бэкап: файл появился на роутере, забран по SCP, хранится шифрованным, с роутера удалён.
	bk, err := e.svc.CreateBackup(ctx, who, id, domain.BackupManual, false)
	if err != nil || bk.Backup == nil || bk.Backup.Size != int64(len(e.ros.content)) {
		t.Fatalf("бэкап: %+v %v", bk, err)
	}
	if len(e.ros.files) != 0 {
		t.Fatalf("файл остался на роутере: %v", e.ros.files)
	}
	got, err := e.st.GetBackup(ctx, id, bk.Backup.ID)
	if err != nil || string(got.Content) != string(e.ros.content) {
		t.Fatalf("содержимое бэкапа: %v", err)
	}
	e.advance(2 * time.Minute)

	// 4. Перезагрузка: подтверждение, отрыв соединения, возврат со сброшенным аптаймом.
	if _, err := e.svc.StartMaintenance(ctx, who, id, MaintRequest{Kind: domain.MaintReboot, Confirm: "неверно", Fallback: true}); err == nil {
		t.Fatal("неверное название принято")
	}
	if _, err := e.svc.StartMaintenance(ctx, who, id, MaintRequest{Kind: domain.MaintReboot, Confirm: nameValue, Fallback: true}); err != nil {
		t.Fatal(err)
	}
	op := e.waitOp(id)
	if op.State != domain.MaintReturned || op.DowntimeSeconds == nil {
		t.Fatalf("перезагрузка: %+v", op)
	}
	if !strings.Contains(e.ros.cmds(), "/export hide-sensitive") {
		t.Fatal("снимок «до» не снят")
	}
	e.idle()

	// 5. Обновление RouterOS: бэкап «до», установка, возврат с версией 7.15.1.
	req := MaintRequest{Kind: domain.MaintUpdate, Confirm: nameValue, Fallback: true}
	if _, err := e.svc.StartMaintenance(ctx, who, id, req); err != nil {
		t.Fatal(err)
	}
	op = e.waitOp(id)
	if op.State != domain.MaintUpdated || !strings.HasPrefix(op.VersionAfter, "7.15.1") {
		t.Fatalf("обновление: %+v", op)
	}
	bks, _ := e.st.ListBackups(ctx, id)
	pre := 0
	for _, b := range bks {
		if b.Reason == domain.BackupPreUpdate {
			pre++
		}
	}
	if pre != 1 || e.ros.installed != 1 {
		t.Fatalf("бэкапов pre-update %d, установок %d", pre, e.ros.installed)
	}
	e.idle()
	// Повторное обновление: уже на разрешённой версии.
	e.ros.mu.Lock()
	e.ros.latest = "7.15.1"
	e.ros.mu.Unlock()
	_, err = e.svc.StartMaintenance(ctx, who, id, req)
	wantMaintRefusal(t, err, domain.RefuseNotReady)

	e.advance(2 * time.Minute)
	// 6. Прошивка: запись, ожидание конца задания, перезагрузка, current-firmware стала прежней upgrade-firmware.
	if _, err := e.svc.StartMaintenance(ctx, who, id, MaintRequest{Kind: domain.MaintFirmware, Confirm: nameValue, Fallback: true}); err != nil {
		t.Fatal(err)
	}
	if op = e.waitOp(id); op.State != domain.MaintReturned || op.Code != "" {
		t.Fatalf("прошивка: %+v", op)
	}
	if e.ros.fwCur != "6.2" {
		t.Fatalf("прошивка на роутере: %s", e.ros.fwCur)
	}
	// Секретов, адресов и содержимого в журналах нет.
	for _, bad := range []string{pwOne, "198.51.100", "BINARY-BACKUP"} {
		if strings.Contains(e.logs.String(), bad) {
			t.Fatalf("в журнале есть %q", bad)
		}
	}
}

func TestMaintEndToEndFailures(t *testing.T) {
	ctx := context.Background()
	type tc struct {
		name  string
		mod   func(*fakeROS)
		kind  string
		state string
		code  string
	}
	for _, c := range []tc{
		{"роутер не вернулся", func(r *fakeROS) { r.noReturn = true }, domain.MaintReboot, domain.MaintNotReturned, ""},
		{"перезагрузка не началась", func(r *fakeROS) { r.noReboot = true }, domain.MaintReboot, domain.MaintFailed, domain.MaintCodeRebootNotStarted},
		{"обновление вернулось с другой версией", func(r *fakeROS) { r.pending = "7.14.9 (stable)" }, domain.MaintUpdate, domain.MaintVersionMismatch, ""},
		{"нехватка места", func(r *fakeROS) { r.free = "5.0MiB" }, domain.MaintUpdate, "", ""},
		{"SCP недоступен: обновления нет", func(r *fakeROS) { r.scpOff = true }, domain.MaintUpdate, "", ""},
		{"прошивка не применилась", func(r *fakeROS) { r.fwBroken = true }, domain.MaintFirmware, domain.MaintFailed, domain.MaintCodeFirmwareNotApplied},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSSHEnv(t, c.mod)
			id := e.router()
			if _, err := e.svc.SetMaintenanceAccess(ctx, who, id, true, MaintAccessConfirm, false); err != nil {
				t.Fatal(err)
			}
			e.advance(2 * time.Minute)
			if _, err := e.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
				t.Fatal(err)
			}
			if c.kind == domain.MaintFirmware {
				// Роутер не применяет прошивку при перезагрузке (firmware=false), но задание записи есть.
				e.ros.mu.Lock()
				e.ros.fwUp = "6.2"
				e.ros.mu.Unlock()
			}
			_, err := e.svc.StartMaintenance(ctx, who, id, MaintRequest{Kind: c.kind, Confirm: nameValue, Fallback: true})
			if c.state == "" {
				if err == nil {
					t.Fatal("ожидался отказ")
				}
				if op, _ := e.st.LatestMaintenance(ctx, id); op != nil {
					t.Fatalf("операция записана: %+v", op)
				}
				if e.ros.installed != 0 || strings.Contains(e.ros.cmds(), "package update install") {
					t.Fatal("установка запущена при отказе")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			op := e.waitOp(id)
			if op.State != c.state || op.Code != c.code {
				t.Fatalf("итог: %+v", op)
			}
			open, _ := e.st.HasOpenEvent(ctx, id, domain.EventMaintAttention)
			if want := domain.MaintAttentionState(c.state) || c.code == domain.MaintCodeFirmwareNotApplied; open != want {
				t.Fatalf("событие «ожидает осмотра»: %v, ожидалось %v", open, want)
			}
		})
	}
}
