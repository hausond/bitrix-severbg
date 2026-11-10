package onecupdate_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// Установка платформы 1С с нуля (шаг 10.16c): та же задача, другой вид.

func newInstallEnv(t *testing.T) (*env, domain.Machine) {
	t.Helper()
	e := newEnv(t, envOpts{})
	e.ready()
	e.addMachine(m1, nil, false)
	e.setNoOneC(m1)
	e.setOS(m1, "Microsoft Windows 11 Pro")
	return e, e.mustMachine(m1)
}

func (e *env) mustMachine(id string) domain.Machine {
	e.t.Helper()
	m, err := e.st.GetMachine(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func TestInstall_KindByStatus(t *testing.T) {
	e, m := newInstallEnv(t)
	acc := e.request(m, true)
	if acc.Job.Kind != domain.KindInstall || acc.Job.Mode != domain.ModeStageOnly {
		t.Fatalf("none → install: %+v", acc.Job)
	}
	// outdated → update.
	e2 := newEnv(t, envOpts{})
	e2.ready()
	m2 := e2.addMachine(m2, nil, false)
	e2.setSoftware(m2.ID, "8.3.24.1667")
	if j := e2.request(m2, true).Job; j.Kind != domain.KindUpdate {
		t.Errorf("outdated → update: %+v", j)
	}
	// no_data (снимка ПО нет) и ahead не дают install.
	e3 := newEnv(t, envOpts{})
	e3.ready()
	nd := e3.addMachine(m1, nil, false)
	if j := e3.request(nd, true).Job; j.Kind != domain.KindUpdate {
		t.Errorf("no_data: %+v", j)
	}
	e4 := newEnv(t, envOpts{})
	e4.ready()
	ah := e4.addMachine(m1, nil, false)
	e4.setSoftware(ah.ID, "8.3.99.1")
	if j := e4.request(ah, true).Job; j.Kind != domain.KindUpdate {
		t.Errorf("ahead: %+v", j)
	}
}

// Эталон неизвестен — предпроверка всё равно сообщает вид по состоянию машины.
func TestInstall_PreflightKindWithoutReference(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.addMachine(m1, nil, false)
	e.setNoOneC(m1)
	p, err := e.svc.PreflightKind(context.Background(), e.mustMachine(m1), false, domain.KindInstall)
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != domain.KindInstall || p.Ready || p.Reason() != domain.UpdErrReferenceUnknown {
		t.Fatalf("kind=%q ready=%v reason=%q", p.Kind, p.Ready, p.Reason())
	}
}

func TestInstall_FullRunAndMetricsAudit(t *testing.T) {
	e, m := newInstallEnv(t)
	e.installedAfterRefresh()
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobSucceeded || got.Kind != domain.KindInstall || got.Verified == nil || !*got.Verified {
		t.Fatalf("итог: %+v", got)
	}
	// Предпроверка и повторная проверка перед установкой идут с kind=install.
	e.rem.mu.Lock()
	kinds := append([]domain.JobKind(nil), e.rem.kinds...)
	e.rem.mu.Unlock()
	if len(kinds) < 3 {
		t.Fatalf("вызовов preflight: %v", kinds)
	}
	for _, k := range kinds {
		if k != domain.KindInstall {
			t.Errorf("kind при чтении: %v", kinds)
		}
	}
	calls := strings.Join(e.rem.callList(), ",")
	if !strings.Contains(calls, "preflight,stage,preflight,install_start") {
		t.Errorf("порядок: %s", calls)
	}
	if e.reg.Total("pc_admin_onec_update_jobs_total", "kind", "install") != 1 || e.reg.Total("pc_admin_onec_update_jobs_total", "kind", "update") != 0 {
		t.Error("метрика с лейблом kind")
	}
	for _, a := range e.audit("onec.update") {
		if !strings.Contains(a.Detail, "вид install") {
			t.Errorf("аудит без вида: %q", a.Detail)
		}
	}
	e.assertNoSecret()
}

func TestInstall_RecheckBeforeInstallFindsOneC(t *testing.T) {
	e, m := newInstallEnv(t)
	n := 0
	e.rem.preflight = func() (domain.PreflightFacts, error) {
		n++
		f := goodFacts()
		f.OnecPresent = n >= 2 // после копирования на ПК появилась 1С
		return f, nil
	}
	job := e.request(m, false).Job
	// Первая проверка в запросе (n=1) проходит, в задаче (n=2) — уже нет.
	got := func() domain.Job { defer e.run()(); return e.waitFinal(job.ID) }()
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrAlreadyPresent || e.rem.count("install_start") != 0 {
		t.Fatalf("итог: %+v, вызовы %v", got, e.rem.callList())
	}
}

func TestInstall_PresentAtSecondCheckAfterStage(t *testing.T) {
	e, m := newInstallEnv(t)
	n := 0
	e.rem.preflight = func() (domain.PreflightFacts, error) {
		n++
		f := goodFacts()
		f.OnecPresent = n >= 3 // запрос, начало задачи — чисто; перед установкой — найдена
		return f, nil
	}
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrAlreadyPresent || e.rem.count("stage") != 1 || e.rem.count("install_start") != 0 {
		t.Fatalf("итог: %+v, вызовы %v", got, e.rem.callList())
	}
}

func TestInstall_AlreadyPresentRefusedAndNothingChanged(t *testing.T) {
	e, m := newInstallEnv(t)
	e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.OnecPresent = true; return f, nil }
	_, err := e.svc.Request(context.Background(), who(), m, false)
	if refusedCode(t, err) != domain.UpdErrAlreadyPresent {
		t.Fatalf("%v", err)
	}
	noJob(t, e, m1)
	for _, c := range e.rem.callList() {
		if c != "preflight" {
			t.Errorf("на ПК кроме чтения ничего не выполняется: %v", e.rem.callList())
		}
	}
}

func TestInstall_ServerAndUnknownOS(t *testing.T) {
	e, m := newInstallEnv(t)
	e.setOS(m1, "Microsoft Windows Server 2022 Datacenter")
	_, err := e.svc.Request(context.Background(), who(), m, false)
	if refusedCode(t, err) != domain.UpdErrServerOS {
		t.Fatalf("%v", err)
	}
	e.setOS(m1, "")
	if _, err := e.svc.Request(context.Background(), who(), m, false); refusedCode(t, err) != domain.UpdErrOSUnknown {
		t.Errorf("%v", err)
	}
	noJob(t, e, m1)
	// Переключатель разрешает серверную ОС, неизвестную — нет.
	e2 := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.AllowServerOS = true }})
	e2.ready()
	m2 := e2.addMachine(m1, nil, false)
	e2.setNoOneC(m1)
	e2.setOS(m1, "Microsoft Windows Server 2022 Datacenter")
	if j := e2.request(m2, true).Job; j.Kind != domain.KindInstall {
		t.Errorf("переключатель: %+v", j)
	}
	e3 := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.AllowServerOS = true }})
	e3.ready()
	m3 := e3.addMachine(m1, nil, false)
	e3.setNoOneC(m1)
	if _, err := e3.svc.Request(context.Background(), who(), m3, true); refusedCode(t, err) != domain.UpdErrOSUnknown {
		t.Errorf("ОС неизвестна даже с переключателем: %v", err)
	}
}

func TestInstall_GuardOfflineAndPausedShare(t *testing.T) {
	e := newEnv(t, envOpts{guard: domain.WriteOff})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.setNoOneC(m1)
	e.setOS(m1, "Microsoft Windows 11 Pro")
	var ge *domain.GuardError
	if _, err := e.svc.Request(context.Background(), who(), e.mustMachine(m.ID), false); !errors.As(err, &ge) {
		t.Errorf("защита записи: %v", err)
	}
	noJob(t, e, m1)

	e2, m2 := newInstallEnv(t)
	e2.share.paused = domain.OneCErrAuthFailed
	if _, err := e2.svc.Request(context.Background(), who(), m2, false); refusedCode(t, err) != domain.UpdErrSMBAuthFailed {
		t.Errorf("предохранитель: %v", err)
	}
	// Задача, поставленная до отказа, не стартует: предохранитель проверяется и при выполнении.
	e3, m3 := newInstallEnv(t)
	job := e3.request(m3, false).Job
	e3.share.paused = domain.OneCErrAuthFailed
	defer e3.run()()
	if got := e3.waitFinal(job.ID); got.ErrorCode != domain.UpdErrSMBAuthFailed || e3.rem.count("stage") != 0 {
		t.Errorf("%+v", got)
	}
}

func TestInstall_BlockerReasons(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	blocker, err := e.svc.InstallBlocker(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	cases := []struct {
		name string
		m    domain.Machine
		os   string
		want string
	}{
		{"доступна", domain.Machine{Online: &on}, "Microsoft Windows 10 Pro", ""},
		{"сервер", domain.Machine{Online: &on}, "Microsoft Windows Server 2019 Standard", "server_os"},
		{"ОС неизвестна", domain.Machine{Online: &on}, "", "os_unknown"},
		{"не в сети", domain.Machine{Online: &off}, "Microsoft Windows 10 Pro", "offline"},
		{"read_only", domain.Machine{Online: &on, ReadOnly: true}, "Microsoft Windows 10 Pro", "read_only"},
	}
	for _, c := range cases {
		if got := blocker(c.m, c.os); got != c.want {
			t.Errorf("%s: %q, ожидалось %q", c.name, got, c.want)
		}
	}
	// Режим записи off, эталон/манифест не готовы, обменка остановлена.
	eo := newEnv(t, envOpts{guard: domain.WriteOff})
	eo.ready()
	b, _ := eo.svc.InstallBlocker(context.Background())
	if got := b(domain.Machine{Online: &on}, "Microsoft Windows 10 Pro"); got != "write_mode_off" {
		t.Errorf("write_mode_off: %q", got)
	}
	en := newEnv(t, envOpts{})
	b, _ = en.svc.InstallBlocker(context.Background())
	if got := b(domain.Machine{Online: &on}, "Microsoft Windows 10 Pro"); got != "reference_unknown" {
		t.Errorf("reference_unknown: %q", got)
	}
	en.setReference(domain.OneCSourceDir)
	b, _ = en.svc.InstallBlocker(context.Background())
	if got := b(domain.Machine{Online: &on}, "Microsoft Windows 10 Pro"); got != "manifest_not_ready" {
		t.Errorf("manifest_not_ready: %q", got)
	}
	e.share.paused = domain.OneCErrAuthFailed
	b, _ = e.svc.InstallBlocker(context.Background())
	if got := b(domain.Machine{Online: &on}, "Microsoft Windows 10 Pro"); got != "smb_paused" {
		t.Errorf("smb_paused: %q", got)
	}
}

func TestInstall_ConcurrencyAndOneJobPerMachine(t *testing.T) {
	e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.Concurrency = 1 }})
	e.ready()
	ids := []string{m1, m2}
	var jobs []string
	for _, id := range ids {
		m := e.addMachine(id, nil, false)
		e.setNoOneC(id)
		e.setOS(id, "Microsoft Windows 11 Pro")
		jobs = append(jobs, e.request(e.mustMachine(m.ID), true).Job.ID)
	}
	// Вторая задача на ту же машину пока активна — update_in_progress.
	if _, err := e.svc.Request(context.Background(), who(), e.mustMachine(m1), true); refusedCode(t, err) != domain.UpdErrInProgress {
		t.Errorf("одна задача на машину: %v", err)
	}
	e.rem.stageHold = 30_000_000 // 30 мс
	defer e.run()()
	for _, id := range jobs {
		if got := e.waitFinal(id); got.State != domain.JobSucceeded || got.Kind != domain.KindInstall {
			t.Errorf("%+v", got)
		}
	}
	if e.rem.peak != 1 {
		t.Errorf("параллельность: %d", e.rem.peak)
	}
}

// afterInstallEnv — окружение, где сервис обновления вызывает хук прописывания баз; calls — машины, для которых он вызван.
func afterInstallEnv(t *testing.T) (*env, domain.Machine, func() []string) {
	t.Helper()
	e, m := newInstallEnv(t)
	var mu sync.Mutex
	var calls []string
	svc, err := onecupdate.New(onecupdate.Options{Store: e.st, Remote: e.rem, Share: e.share, Guard: e.guard,
		Update: config.OneCUpdate{Concurrency: 2, StageTimeout: 15 * time.Minute, InstallTimeout: 30 * time.Second,
			StagingDir: `C:\ProgramData\bitrix-auto\onec`, ManifestMaxFiles: 50, ManifestMaxBytes: 1 << 20, StaleDays: 7},
		Metrics: e.reg, Logger: slog.New(slog.NewJSONHandler(e.logs, nil)), Now: e.now, TickEvery: 5 * time.Millisecond, PollEvery: 5 * time.Millisecond,
		AfterInstall: func(_ context.Context, _ remote.Who, machineID string) {
			mu.Lock()
			calls = append(calls, machineID)
			mu.Unlock()
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	return e, m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func TestInstall_AfterInstallHookNotCalledForStageOnly(t *testing.T) {
	// Только подготовка (stage_only): хук не вызывается.
	e, m, calls := afterInstallEnv(t)
	job := e.request(m, true).Job
	stop := e.run()
	if got := e.waitFinal(job.ID); got.State != domain.JobSucceeded {
		t.Fatalf("stage_only: %+v", got)
	}
	stop()
	if c := calls(); len(c) != 0 {
		t.Errorf("хук после подготовки: %v", c)
	}
}

func TestInstall_AfterInstallHookCalledAfterVerifiedInstall(t *testing.T) {
	// Полная установка с проверенной версией: хук вызывается один раз для этой машины.
	e, m, calls := afterInstallEnv(t)
	e.installedAfterRefresh()
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobSucceeded || got.Verified == nil || !*got.Verified {
		t.Fatalf("установка: %+v", got)
	}
	// Хук вызывается сразу после перехода задачи в итоговое состояние — дожидаемся его.
	for i := 0; i < 400 && len(calls()) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if c := calls(); len(c) != 1 || c[0] != m.ID {
		t.Errorf("хук после установки: %v", c)
	}
}
