package routers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routerkeys"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// fakeMaint — поддельный исполнитель обслуживания: вызовы запоминает, ответы задаются тестом.
type fakeMaint struct {
	mu        sync.Mutex
	calls     []string
	targets   []routeros.Target
	launch    routeros.MaintLaunch
	launchErr error
	backup    routeros.BackupResult
	backupErr error
	content   []byte
	check     routeros.UpdateCheck
	checkErr  error
	setErr    error
	setRes    routeros.WriteResult
	// state — ответы опроса возврата по порядку; последний повторяется.
	state    []stateReply
	stateIdx int
	specs    []routeros.MaintSpec
}

type stateReply struct {
	snap routeros.MaintSnapshot
	res  routeros.Result
	err  error
}

func (f *fakeMaint) rec(name string, t routeros.Target) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.targets = append(f.targets, t)
	f.mu.Unlock()
}

func (f *fakeMaint) names() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func (f *fakeMaint) State(_ context.Context, t routeros.Target) (routeros.MaintSnapshot, routeros.Result, error) {
	f.rec("state", t)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.state) == 0 {
		return routeros.MaintSnapshot{}, routeros.Result{}, &routeros.Error{Code: routeros.CodeRefused}
	}
	r := f.state[f.stateIdx]
	if f.stateIdx < len(f.state)-1 {
		f.stateIdx++
	}
	return r.snap, r.res, r.err
}

func (f *fakeMaint) CheckUpdates(_ context.Context, t routeros.Target) (routeros.UpdateCheck, error) {
	f.rec("check", t)
	return f.check, f.checkErr
}

func (f *fakeMaint) CreateBackup(_ context.Context, t routeros.Target, spec routeros.BackupSpec, h routeros.WriteHooks) (routeros.BackupResult, error) {
	f.rec("backup", t)
	if f.backupErr == nil && !spec.DryRun && h.Backup != nil {
		if err := h.Backup(context.Background(), routeros.BackupData{Content: f.content, SHA256: "ab" + strings.Repeat("0", 62)}); err != nil {
			return routeros.BackupResult{}, &routeros.SnapshotError{Err: err}
		}
	}
	return f.backup, f.backupErr
}

func (f *fakeMaint) SetMaintenance(_ context.Context, t routeros.Target, _, _ bool, _ routeros.WriteHooks) (routeros.WriteResult, error) {
	f.rec("setmaint", t)
	return f.setRes, f.setErr
}

func (f *fakeMaint) Maintain(_ context.Context, t routeros.Target, spec routeros.MaintSpec, h routeros.WriteHooks) (routeros.MaintLaunch, error) {
	f.rec("maintain:"+spec.Kind, t)
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	if f.launchErr == nil && h.Snapshot != nil && !spec.DryRun {
		if err := h.Snapshot(context.Background(), "/ip address\nadd address=192.0.2.1/24\n", routeros.Info{Version: "7.14.3"}); err != nil {
			return routeros.MaintLaunch{}, &routeros.SnapshotError{Err: err}
		}
	}
	l := f.launch
	if spec.DryRun {
		l.Status = domain.WriteDryRun
	}
	return l, f.launchErr
}

type menv struct {
	*wenv
	m *fakeMaint
}

func newMEnv(t *testing.T, cfg MaintConfig) *menv {
	t.Helper()
	m := &fakeMaint{content: []byte("binary-backup-content"), backup: routeros.BackupResult{Status: domain.WriteApplied},
		launch: routeros.MaintLaunch{Result: okResult(), Status: "started", Before: routeros.MaintSnapshot{Version: "7.14.3 (stable)", Uptime: 90, HasUptime: true,
			Arch: "arm", FreeSpace: 100 << 20, Latest: "7.15.1", FWCurrent: "6.1", FWUpgrade: "6.2", Routerboard: true}}}
	e := newWEnv(t, func(o *Options) { o.Maint, o.MaintCfg = m, cfg })
	return &menv{wenv: e, m: m}
}

// maintRouter — роутер с разрешённой записью, доступом по ключу и включёнными правами обслуживания.
func (e *menv) maintRouter() string {
	e.t.Helper()
	id := e.ready(pwOne)
	key, err := routerkeys.Generate(routerkeys.TypeFor("7.14.3"))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.keys.Save(id, key.PrivatePEM); err != nil {
		e.t.Fatal(err)
	}
	rec := domain.AuditRecord{Actor: "t", Action: domain.ActionRouterInstallAccess, Result: domain.ResultOK}
	now := e.clock()
	if _, err := e.st.SaveRouterAccess(context.Background(), id, domain.RouterAccess{Username: domain.AccessUser, KeyType: key.Type,
		Fingerprint: key.Fingerprint, InstalledAt: now}, false, now, rec); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.SetMaintenanceAccess(context.Background(), id, true, now, domain.AuditRecord{}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

var fastCfg = MaintConfig{PollReboot: 5 * time.Millisecond, PollUpdate: 5 * time.Millisecond, RebootWait: 2 * time.Second, UpdateWait: 2 * time.Second,
	NotStartedAfter: 150 * time.Millisecond, RebootCooldown: 10 * time.Minute}

func rebootReq() MaintRequest {
	return MaintRequest{Kind: domain.MaintReboot, Confirm: nameValue, Fallback: true}
}

func wantMaintRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var mr *domain.MaintRefusal
	if !errors.As(err, &mr) || mr.Code != code {
		t.Fatalf("ошибка = %v; ожидался отказ %s", err, code)
	}
}

// waitOp ждёт итога операции роутера.
func (e *menv) waitOp(id string) domain.MaintenanceOp {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		op, err := e.st.LatestMaintenance(context.Background(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if op != nil && op.State != domain.MaintRunning {
			return *op
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("операция не завершилась")
	return domain.MaintenanceOp{}
}

func returned(uptime int64, version string) stateReply {
	r := okResult()
	r.Info.Uptime, r.Info.Version = uptime, version
	return stateReply{snap: routeros.MaintSnapshot{Version: version, Uptime: uptime, HasUptime: true, FWCurrent: "6.2", FWUpgrade: "6.2"}, res: r}
}

func down() stateReply { return stateReply{err: &routeros.Error{Code: routeros.CodeRefused}} }

func TestMaintGuardsAndConditionsRefuseBeforeAnyConnection(t *testing.T) {
	ctx := context.Background()
	// Режим off: отказ защиты, ни одного вызова.
	off, _ := domain.NewGuard(domain.WriteOff)
	e := newMEnv(t, fastCfg)
	e.svc.o.Guard = off
	id := e.maintRouter()
	_, err := e.svc.StartMaintenance(ctx, who, id, rebootReq())
	var g *domain.GuardError
	if !errors.As(err, &g) || e.m.names() != "" {
		t.Fatalf("режим off: %v, вызовы %q", err, e.m.names())
	}

	e = newMEnv(t, fastCfg)
	id = e.maintRouter()
	cases := []struct {
		name string
		req  MaintRequest
	}{
		{"неверное слово подтверждения", MaintRequest{Kind: domain.MaintReboot, Confirm: "другое", Fallback: true}},
		{"нет запасного доступа", MaintRequest{Kind: domain.MaintReboot, Confirm: nameValue}},
		{"неизвестный вид", MaintRequest{Kind: "format", Confirm: nameValue, Fallback: true}},
	}
	for _, tc := range cases {
		_, err := e.svc.StartMaintenance(ctx, who, id, tc.req)
		var fe *domain.FieldError
		if !errors.As(err, &fe) {
			t.Fatalf("%s: ошибка = %v", tc.name, err)
		}
	}
	if e.m.names() != "" {
		t.Fatalf("к роутеру обращались: %q", e.m.names())
	}

	// Права обслуживания не включены.
	id2 := e.ready(pwOne)
	_, err = e.svc.StartMaintenance(ctx, who, id2, rebootReq())
	wantMaintRefusal(t, err, domain.RefuseNotReady)

	// Открытое событие «недоступен»: роутер недоступен дольше порога, действие запрещено.
	id3 := e.maintRouter()
	if _, err := e.st.SetRoutersPoll(ctx, []string{id3}, true, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterPollEnable, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	fail := domain.RouterCheckOutcome{ErrorCode: domain.RouterErrTimeout}
	for i := 0; i < 2; i++ {
		if _, err := e.st.SaveRouterPollCheck(ctx, id3, fail, domain.PollSave{NextDue: e.clock().Add(time.Hour), Failures: i + 1}, e.clock(), domain.AuditRecord{}); err != nil {
			t.Fatal(err)
		}
		e.advance(time.Hour)
	}
	_, err = e.svc.StartMaintenance(ctx, who, id3, rebootReq())
	wantMaintRefusal(t, err, domain.RefuseUnreachableOpen)
	if e.m.names() != "" {
		t.Fatalf("к роутеру обращались: %q", e.m.names())
	}
}

func TestMaintRebootReturnedAndEventsExpected(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	if _, err := e.st.SetRoutersPoll(ctx, []string{id}, true, e.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterPollEnable, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	e.m.state = []stateReply{down(), down(), returned(5, "7.14.3 (stable)")}
	out, err := e.svc.StartMaintenance(ctx, who, id, rebootReq())
	if err != nil || out.Status != "started" || out.Op == nil || out.Op.State != domain.MaintRunning {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if !strings.HasPrefix(e.m.names(), "maintain:reboot") {
		t.Fatalf("вызовы %q", e.m.names())
	}
	// Снимок «до» сохранён сеансом запуска.
	snaps, _ := e.st.ListConfigSnapshots(ctx, id)
	if len(snaps) != 1 || snaps[0].Reason != domain.ConfigReasonPreChange {
		t.Fatalf("снимки: %+v", snaps)
	}
	op := e.waitOp(id)
	if op.State != domain.MaintReturned || op.DowntimeSeconds == nil {
		t.Fatalf("итог операции: %+v", op)
	}
	// События: перезагрузка ожидаемая (info), недоступности нет, «ожидает осмотра» нет.
	evs, err := e.st.ListEvents(ctx, store.EventFilter{RouterID: id, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == domain.EventRouterUnreachable || ev.Kind == domain.EventMaintAttention {
			t.Fatalf("лишнее событие: %+v", ev)
		}
		if ev.Kind == domain.EventRouterRebooted && (ev.Severity != domain.SeverityInfo || ev.Details["expected"] != "yes") {
			t.Fatalf("перезагрузка не помечена ожидаемой: %+v", ev)
		}
	}
	// Кулдаун: повтор сразу — отказ.
	_, err = e.svc.StartMaintenance(ctx, who, id, rebootReq())
	wantMaintRefusal(t, err, domain.RefuseRebootCooldown)
}

func TestMaintRebootNotStartedAndNotReturned(t *testing.T) {
	ctx := context.Background()
	// Роутер вернулся без сброса аптайма и без обрыва: перезагрузка не началась.
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	e.m.state = []stateReply{returned(4000, "7.14.3 (stable)")}
	if _, err := e.svc.StartMaintenance(ctx, who, id, rebootReq()); err != nil {
		t.Fatal(err)
	}
	op := e.waitOp(id)
	if op.State != domain.MaintFailed || op.Code != domain.MaintCodeRebootNotStarted {
		t.Fatalf("итог: %+v", op)
	}

	// Роутер не вернулся: critical «ожидает осмотра», новые операции запрещены, пока событие открыто.
	cfg := fastCfg
	cfg.RebootWait = 120 * time.Millisecond
	e2 := newMEnv(t, cfg)
	id2 := e2.maintRouter()
	if _, err := e2.st.SetRoutersPoll(ctx, []string{id2}, true, e2.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterPollEnable, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	e2.m.state = []stateReply{down()}
	if _, err := e2.svc.StartMaintenance(ctx, who, id2, rebootReq()); err != nil {
		t.Fatal(err)
	}
	if op := e2.waitOp(id2); op.State != domain.MaintNotReturned {
		t.Fatalf("итог: %+v", op)
	}
	open, err := e2.st.HasOpenEvent(ctx, id2, domain.EventMaintAttention)
	if err != nil || !open {
		t.Fatalf("событие «ожидает осмотра»: %v %v", open, err)
	}
	e2.advance(time.Hour)
	_, err = e2.svc.StartMaintenance(ctx, who, id2, rebootReq())
	wantMaintRefusal(t, err, domain.RefuseNotReady)
}

func TestMaintAuthFailureWhileWaitingPausesAndStops(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	e.m.state = []stateReply{{res: routeros.Result{Fingerprint: fpOld}, err: &routeros.Error{Code: routeros.CodeAuthFailed}}}
	if _, err := e.svc.StartMaintenance(ctx, who, id, rebootReq()); err != nil {
		t.Fatal(err)
	}
	op := e.waitOp(id)
	if op.State != domain.MaintFailed || op.Code != domain.MaintCodeAuthFailed {
		t.Fatalf("итог: %+v", op)
	}
	if r := e.get(id); r.State != domain.RouterPaused {
		t.Fatalf("состояние роутера: %s", r.State)
	}
	// Не стучались повторно после отказа входа.
	n := strings.Count(e.m.names(), "state")
	if n != 1 {
		t.Fatalf("опросов после отказа входа: %d", n)
	}
}

func TestMaintFleetLockAndOneAtATime(t *testing.T) {
	ctx := context.Background()
	cfg := fastCfg
	cfg.RebootWait = time.Second
	e := newMEnv(t, cfg)
	a, b := e.maintRouter(), e.maintRouter()
	e.m.state = []stateReply{down()} // не возвращается: операция держит замок до срока
	if _, err := e.svc.StartMaintenance(ctx, who, a, rebootReq()); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.StartMaintenance(ctx, who, b, rebootReq())
	wantMaintRefusal(t, err, domain.RefuseMaintBusy)
	if !e.svc.FleetBusy() {
		t.Fatal("общий замок свободен")
	}
	if strings.Count(e.m.names(), "maintain") != 1 {
		t.Fatalf("вызовы %q", e.m.names())
	}
	// Тот же роутер ручным действием — занят сеансом.
	if _, err := e.svc.DHCPLease(ctx, who, a, leaseReq); !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("ручное действие на занятом роутере: %v", err)
	}
	e.waitOp(a)
	deadline := time.Now().Add(2 * time.Second)
	for e.svc.FleetBusy() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if e.svc.FleetBusy() {
		t.Fatal("замок не освобождён")
	}
}

func TestMaintDryRunWritesNothing(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	req := rebootReq()
	req.DryRun = true
	out, err := e.svc.StartMaintenance(ctx, who, id, req)
	if err != nil || out.Status != domain.WriteDryRun || out.Op != nil || out.Preview.Version == "" || !out.Preview.HasUptime {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if op, _ := e.st.LatestMaintenance(ctx, id); op != nil {
		t.Fatalf("операция записана при dry_run: %+v", op)
	}
	if e.svc.FleetBusy() {
		t.Fatal("замок не освобождён после dry_run")
	}
}

func TestMaintUpdateNeedsApprovedVersionAndJudgesResult(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	req := MaintRequest{Kind: domain.MaintUpdate, Confirm: nameValue, Fallback: true}
	// Разрешённая версия не утверждена.
	_, err := e.svc.StartMaintenance(ctx, who, id, req)
	wantMaintRefusal(t, err, domain.RefuseNotApproved)
	if e.m.names() != "" {
		t.Fatalf("к роутеру обращались: %q", e.m.names())
	}
	if _, err := e.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
		t.Fatal(err)
	}
	// Роутер вернулся с разрешённой версией — updated.
	e.m.state = []stateReply{down(), returned(10, "7.15.1 (stable)")}
	out, err := e.svc.StartMaintenance(ctx, who, id, req)
	if err != nil || out.Op.TargetVersion != "7.15.1" || !out.Preview.WillBackup || !out.Preview.NoRollback {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	if e.m.specs[0].Approved != "7.15.1" || e.m.specs[0].MinFree <= 0 {
		t.Fatalf("параметры запуска: %+v", e.m.specs[0])
	}
	if op := e.waitOp(id); op.State != domain.MaintUpdated || op.VersionAfter != "7.15.1 (stable)" {
		t.Fatalf("итог: %+v", op)
	}

	// Вернулся с другой версией — version_mismatch и «ожидает осмотра».
	e2 := newMEnv(t, fastCfg)
	id2 := e2.maintRouter()
	if _, err := e2.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
		t.Fatal(err)
	}
	e2.m.state = []stateReply{down(), returned(10, "7.14.3 (stable)")}
	if _, err := e2.svc.StartMaintenance(ctx, who, id2, req); err != nil {
		t.Fatal(err)
	}
	if op := e2.waitOp(id2); op.State != domain.MaintVersionMismatch {
		t.Fatalf("итог: %+v", op)
	}
	if open, _ := e2.st.HasOpenEvent(ctx, id2, domain.EventMaintAttention); !open {
		t.Fatal("нет события «ожидает осмотра»")
	}
}

func TestMaintUpdateRefusalsFromSessionAreAudited(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	if _, err := e.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
		t.Fatal(err)
	}
	e.m.launchErr = &domain.MaintRefusal{Code: domain.RefuseInsufficientSpace, Detail: "мало места"}
	_, err := e.svc.StartMaintenance(ctx, who, id, MaintRequest{Kind: domain.MaintUpdate, Confirm: nameValue, Fallback: true})
	wantMaintRefusal(t, err, domain.RefuseInsufficientSpace)
	var mr *domain.MaintRefusal
	errors.As(err, &mr)
	if !mr.Audited {
		t.Fatal("отказ в сеансе не записан в аудит")
	}
	if op, _ := e.st.LatestMaintenance(ctx, id); op != nil {
		t.Fatalf("операция записана при отказе: %+v", op)
	}
	if acts := strings.Join(e.auditActions(id), ","); !strings.Contains(acts, "router_update_install:error") {
		t.Fatalf("аудит: %s", acts)
	}
	if e.svc.FleetBusy() {
		t.Fatal("замок не освобождён")
	}
}

func TestMaintFirmwareJudgesCurrentFirmware(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	req := MaintRequest{Kind: domain.MaintFirmware, Confirm: nameValue, Fallback: true}
	// После возврата current-firmware стала прежней upgrade-firmware («6.2») — returned.
	e.m.state = []stateReply{down(), returned(10, "7.14.3 (stable)")}
	if _, err := e.svc.StartMaintenance(ctx, who, id, req); err != nil {
		t.Fatal(err)
	}
	if op := e.waitOp(id); op.State != domain.MaintReturned || op.Code != "" {
		t.Fatalf("итог: %+v", op)
	}
	// Прошивка не применилась — failed/firmware_not_applied и «ожидает осмотра».
	e2 := newMEnv(t, fastCfg)
	id2 := e2.maintRouter()
	bad := returned(10, "7.14.3 (stable)")
	bad.snap.FWCurrent = "6.1"
	e2.m.state = []stateReply{down(), bad}
	if _, err := e2.svc.StartMaintenance(ctx, who, id2, req); err != nil {
		t.Fatal(err)
	}
	op := e2.waitOp(id2)
	if op.State != domain.MaintFailed || op.Code != domain.MaintCodeFirmwareNotApplied {
		t.Fatalf("итог: %+v", op)
	}
	// Конец записи прошивки не подтверждён: операция записана как failed без перезагрузки.
	e3 := newMEnv(t, fastCfg)
	id3 := e3.maintRouter()
	e3.m.launchErr = &routeros.FirmwareUnconfirmedError{}
	_, err := e3.svc.StartMaintenance(ctx, who, id3, req)
	var fu *routeros.FirmwareUnconfirmedError
	if !errors.As(err, &fu) {
		t.Fatalf("ошибка = %v", err)
	}
	if op, _ := e3.st.LatestMaintenance(ctx, id3); op == nil || op.Code != domain.MaintCodeFirmwareUnconfirmed {
		t.Fatalf("операция: %+v", op)
	}
}

func TestMaintBackupFlowStoresEncryptedAndKeepsLimits(t *testing.T) {
	ctx := context.Background()
	cfg := fastCfg
	cfg.BackupKeep = 2
	e := newMEnv(t, cfg)
	id := e.maintRouter()
	for i := 0; i < 3; i++ {
		e.advance(time.Minute)
		out, err := e.svc.CreateBackup(ctx, who, id, domain.BackupManual, false)
		if err != nil || out.Status != domain.WriteApplied || out.Backup == nil || out.Backup.Size != int64(len(e.m.content)) {
			t.Fatalf("итог %+v, ошибка %v", out, err)
		}
	}
	list, err := e.st.ListBackups(ctx, id)
	if err != nil || len(list) != 2 {
		t.Fatalf("после лимита хранится %d: %v", len(list), err)
	}
	got, err := e.st.GetBackup(ctx, id, list[0].ID)
	if err != nil || string(got.Content) != string(e.m.content) {
		t.Fatalf("содержимое: %q %v", got.Content, err)
	}
	// Права обслуживания обязательны; режим записи и read_only — тоже.
	id2 := e.ready(pwOne)
	_, err = e.svc.CreateBackup(ctx, who, id2, domain.BackupManual, false)
	wantMaintRefusal(t, err, domain.RefuseNotReady)
	// Неудача скачивания пробрасывается как есть.
	e.m.backupErr = &routeros.FetchError{Unsupported: true}
	e.advance(time.Minute)
	_, err = e.svc.CreateBackup(ctx, who, id, domain.BackupManual, false)
	var fe *routeros.FetchError
	if !errors.As(err, &fe) {
		t.Fatalf("ошибка = %v", err)
	}
}

func TestMaintScheduledBackupDueRules(t *testing.T) {
	ctx := context.Background()
	cfg := fastCfg
	cfg.BackupInterval = 24 * time.Hour
	e := newMEnv(t, cfg)
	id := e.maintRouter()
	due, err := e.svc.BackupDue(ctx)
	if err != nil || len(due) != 1 || due[0] != id {
		t.Fatalf("пора: %v %v", due, err)
	}
	if err := e.svc.ScheduledBackup(ctx, id); err != nil {
		t.Fatal(err)
	}
	if due, _ := e.svc.BackupDue(ctx); len(due) != 0 {
		t.Fatalf("после бэкапа ещё пора: %v", due)
	}
	// Интервал 0 — выключено.
	off := newMEnv(t, fastCfg)
	off.maintRouter()
	if due, err := off.svc.BackupDue(ctx); err != nil || len(due) != 0 {
		t.Fatalf("интервал 0: %v %v", due, err)
	}
	// read_only=true — не пора.
	ro := newMEnv(t, cfg)
	rid := ro.maintRouter()
	tr := true
	if _, err := ro.st.UpdateRouter(ctx, rid, domain.RouterPatch{ReadOnly: &tr}, ro.clock(), domain.AuditRecord{Actor: "t", Action: domain.ActionRouterUpdate, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	if due, _ := ro.svc.BackupDue(ctx); len(due) != 0 {
		t.Fatalf("read_only: %v", due)
	}
	// Ошибка планового бэкапа не ставит на паузу, повтор — не раньше часа.
	bad := newMEnv(t, cfg)
	bid := bad.maintRouter()
	bad.m.backupErr = &routeros.FetchError{Unsupported: true}
	if err := bad.svc.ScheduledBackup(ctx, bid); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if bad.get(bid).State != domain.RouterOK {
		t.Fatalf("состояние: %s", bad.get(bid).State)
	}
	bad.advance(30 * time.Minute)
	if due, _ := bad.svc.BackupDue(ctx); len(due) != 0 {
		t.Fatalf("повтор раньше часа: %v", due)
	}
}

func TestMaintCheckUpdatesStoresAndClassifies(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	e.m.check = routeros.UpdateCheck{Result: okResult(), Snapshot: routeros.MaintSnapshot{Version: "7.14.3 (stable)", Channel: "stable",
		Installed: "7.14.3", Latest: "7.15.1", StatusText: "New version is available", FWCurrent: "6.1", FWUpgrade: "6.2", FreeSpace: 50 << 20, Arch: "arm"}}
	if _, err := e.svc.ApproveVersion(ctx, who, 7, "7.15.1"); err != nil {
		t.Fatal(err)
	}
	out, err := e.svc.CheckUpdates(ctx, who, id)
	if err != nil || out.State != domain.UpdateOutdated || out.Info.Latest != "7.15.1" || out.Info.ErrorCode != "" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	fl, err := e.svc.UpdatesStatus(ctx)
	if err != nil || fl.Counts[domain.UpdateOutdated] != 1 || len(fl.Rows) < 1 || len(fl.Approved) != 1 {
		t.Fatalf("сводка %+v, ошибка %v", fl, err)
	}
	// Роутер не достучался до серверов MikroTik — понятный код в результате.
	e.m.check.Snapshot.StatusText, e.m.check.Snapshot.Latest = "ERROR: could not resolve", ""
	e.advance(2 * time.Minute)
	out, err = e.svc.CheckUpdates(ctx, who, id)
	if err != nil || out.Info.ErrorCode != "unreachable_updates" {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	// Права обслуживания нужны и для проверки.
	id2 := e.ready(pwOne)
	_, err = e.svc.CheckUpdates(ctx, who, id2)
	wantMaintRefusal(t, err, domain.RefuseNotReady)
}

func TestMaintAccessUsesAdminPasswordAndRequiresIt(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.ready(pwOne)
	// Без доступа по ключу — отказ.
	_, err := e.svc.SetMaintenanceAccess(ctx, who, id, true, MaintAccessConfirm, false)
	var wr *domain.WriteRefusal
	if !errors.As(err, &wr) {
		t.Fatalf("ошибка = %v", err)
	}
	id = e.maintRouter()
	if _, err := e.svc.SetMaintenanceAccess(ctx, who, id, true, "yes", false); err == nil {
		t.Fatal("неверное слово подтверждения принято")
	}
	e.m.setRes = routeros.WriteResult{Result: okResult(), WriteOutcome: routeros.WriteOutcome{Status: domain.WriteApplied}}
	out, err := e.svc.SetMaintenanceAccess(ctx, who, id, false, MaintAccessConfirm, false)
	if err != nil || out.Status != domain.WriteApplied || out.Router.Access == nil || out.Router.Access.Maintenance {
		t.Fatalf("итог %+v, ошибка %v", out, err)
	}
	last := e.m.targets[len(e.m.targets)-1]
	if last.Password != pwOne || last.Signer != nil {
		t.Fatal("вход не администратором по паролю")
	}
}

func TestMaintNothingSensitiveInLogsAuditMetrics(t *testing.T) {
	ctx := context.Background()
	e := newMEnv(t, fastCfg)
	id := e.maintRouter()
	e.m.state = []stateReply{down(), returned(5, "7.14.3 (stable)")}
	if _, err := e.svc.CreateBackup(ctx, who, id, domain.BackupManual, false); err != nil {
		t.Fatal(err)
	}
	e.advance(20 * time.Minute)
	if _, err := e.svc.StartMaintenance(ctx, who, id, rebootReq()); err != nil {
		t.Fatal(err)
	}
	e.waitOp(id)
	var all strings.Builder
	all.WriteString(e.logs.String())
	for _, a := range e.auditActions(id) {
		all.WriteString(a)
	}
	items, _ := e.st.ListAudit(ctx, store.AuditFilter{MachineID: id, Limit: 100})
	for _, it := range items {
		all.WriteString(it.Detail + it.Action)
	}
	text := all.String()
	for _, bad := range []string{pwOne, nameValue, "198.51.100", "binary-backup", userValue} {
		if strings.Contains(text, bad) {
			t.Fatalf("в журнале или аудите есть %q", bad)
		}
	}
}
