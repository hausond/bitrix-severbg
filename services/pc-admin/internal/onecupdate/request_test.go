package onecupdate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

func refusedCode(t *testing.T, err error) string {
	t.Helper()
	var ru *onecupdate.RefusedError
	if !errors.As(err, &ru) {
		t.Fatalf("ожидался *RefusedError, получено %v", err)
	}
	return ru.Code
}

func noJob(t *testing.T, e *env, id string) {
	t.Helper()
	if _, ok, err := e.st.LatestJob(context.Background(), id); err != nil || ok {
		t.Errorf("задача не должна создаваться: ok=%v err=%v", ok, err)
	}
}

func TestRequest_WriteGuard(t *testing.T) {
	e := newEnv(t, envOpts{guard: domain.WriteOff})
	e.ready()
	m := e.addMachine(m1, nil, false)
	_, err := e.svc.Request(context.Background(), who(), m, false)
	var ge *domain.GuardError
	if !errors.As(err, &ge) {
		t.Fatalf("режим записи off: ожидался GuardError, получено %v", err)
	}
	noJob(t, e, m1)
	if len(e.rem.callList()) != 0 {
		t.Errorf("на машину не должно быть обращений: %v", e.rem.callList())
	}

	e2 := newEnv(t, envOpts{})
	e2.ready()
	ro := e2.addMachine(m1, nil, true)
	if _, err := e2.svc.Request(context.Background(), who(), ro, false); !errors.As(err, &ge) {
		t.Errorf("машина read_only: ожидался GuardError, получено %v", err)
	}
	noJob(t, e2, m1)
}

// Каждая причина отказа даёт свой код, на машине ничего не запускается и задача не создаётся.
func TestRequest_Refusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env) domain.Machine
		code  string
		ssh   bool // обращение к машине (чтение состояния) ожидается
	}{
		{"эталон неизвестен", func(e *env) domain.Machine { return e.addMachine(m1, nil, false) }, domain.UpdErrReferenceUnknown, false},
		{"манифеста нет", func(e *env) domain.Machine { e.setReference(domain.OneCSourceDir); return e.addMachine(m1, nil, false) },
			domain.UpdErrManifestNotReady, false},
		{"обменка остановлена", func(e *env) domain.Machine {
			e.ready()
			e.share.paused = domain.OneCErrAuthFailed
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrSMBAuthFailed, false},
		{"машина не в сети", func(e *env) domain.Machine { e.ready(); return e.addMachine(m1, boolp(false), false) },
			domain.UpdErrMachineOffline, false},
		{"клиент 1С запущен", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.ClientRunning = true; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrApplicationRunning, true},
		{"сервер 1С", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.ServerRunning = true; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrServerPresent, true},
		{"ожидается перезагрузка", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.RebootPending = true; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrRebootPending, true},
		{"другая установка MSI", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.MSIBusy = true; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrInstallerBusy, true},
		{"мало места", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.FreeBytes = 1 << 20; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrDiskSpace, true},
		{"32-разрядная ОС", func(e *env) domain.Machine {
			e.ready()
			e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.OS64 = false; return f, nil }
			return e.addMachine(m1, nil, false)
		}, domain.UpdErrUnsupportedOS, true},
		{"уже есть задача", func(e *env) domain.Machine {
			e.ready()
			m := e.addMachine(m1, nil, false)
			e.request(m, false)
			return m
		}, domain.UpdErrInProgress, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, envOpts{})
			m := c.setup(e)
			before := e.rem.count("preflight")
			_, err := e.svc.Request(context.Background(), who(), m, false)
			if got := refusedCode(t, err); got != c.code {
				t.Fatalf("код %q, ожидался %q", got, c.code)
			}
			if asked := e.rem.count("preflight") > before; asked != c.ssh {
				t.Errorf("чтение состояния машины: %v, ожидалось %v", asked, c.ssh)
			}
			if c.code != domain.UpdErrInProgress {
				noJob(t, e, m1)
			}
			if n := e.rem.count("stage") + e.rem.count("install_start") + e.rem.count("cleanup"); n != 0 {
				t.Errorf("записей на машине быть не должно: %d", n)
			}
		})
	}
}

func TestRequest_AlreadyCurrent(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.setSoftware(m1, version)
	acc, err := e.svc.Request(context.Background(), who(), m, false)
	if err != nil {
		t.Fatal(err)
	}
	if !acc.Current || acc.Version != version {
		t.Fatalf("ожидалось already_current: %+v", acc)
	}
	noJob(t, e, m1)
	if len(e.rem.callList()) != 0 {
		t.Errorf("при уже стоящей версии на машину не ходят: %v", e.rem.callList())
	}
}

func TestRequest_Accepted(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.setSoftware(m1, "8.3.24.1667")
	acc := e.request(m, false)
	j := acc.Job
	if j.State != domain.JobQueued || j.Phase != domain.PhaseQueued || j.Mode != domain.ModeInstall || j.Version != version ||
		j.Actor != "admin.test" || !domain.ValidJobID(j.ID) || j.MachineID != m1 {
		t.Fatalf("задача: %+v", j)
	}
	started := e.audit(domain.ActionOneCUpdate)
	if len(started) != 1 || started[0].Actor != "admin.test" || started[0].Caller != "panel" {
		t.Fatalf("аудит «начато»: %+v", started)
	}
	if e.rem.count("preflight") != 1 {
		t.Error("перед постановкой в очередь состояние машины читается заново")
	}
	// Вторая задача этой машины не создаётся, пока первая активна.
	if _, err := e.svc.Request(context.Background(), who(), m, false); refusedCode(t, err) != domain.UpdErrInProgress {
		t.Error("вторая активная задача на машину")
	}
}

func TestRequest_SSHFailureCreatesNothing(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.rem.preflight = func() (domain.PreflightFacts, error) {
		return domain.PreflightFacts{}, &remote.RunError{Code: "unreachable"}
	}
	_, err := e.svc.Request(context.Background(), who(), m, false)
	var re *remote.RunError
	if !errors.As(err, &re) {
		t.Fatalf("ожидалась RunError: %v", err)
	}
	noJob(t, e, m1)
}

func TestRequest_StageOnlyIgnoresRunningClient(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.rem.preflight = func() (domain.PreflightFacts, error) {
		f := goodFacts()
		f.ClientRunning = true
		f.RebootPending = true
		return f, nil
	}
	acc := e.request(m, true)
	if acc.Job.Mode != domain.ModeStageOnly {
		t.Fatalf("режим: %s", acc.Job.Mode)
	}
}

// Исход неизвестен — новая задача не принимается, пока список ПО машины не прочитан после неё.
func TestRequest_UnknownOutcomeBlocksUntilSoftwareRead(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	acc := e.request(m, false)
	j := acc.Job
	fin := time.Now().UTC().Truncate(time.Second)
	j.State, j.Phase, j.FinishedAt, j.ErrorCode = domain.JobUnknown, domain.PhaseInstall, &fin, domain.UpdErrInstallTimeout
	if err := e.st.UpdateJob(context.Background(), j, nil, fin); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Request(context.Background(), who(), m, false)
	if got := refusedCode(t, err); got != domain.UpdErrUnknownUnresolved {
		t.Fatalf("код %q", got)
	}
	// Список ПО прочитан после окончания задачи — машина свободна.
	time.Sleep(1100 * time.Millisecond)
	e.setSoftware(m1, "8.3.24.1667")
	if _, err := e.svc.Request(context.Background(), who(), m, false); err != nil {
		t.Fatalf("после чтения списка ПО запрос должен приниматься: %v", err)
	}
}

func TestPreflight_ReportsSizesAndChecks(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	pf, err := e.svc.Preflight(context.Background(), m, false)
	if err != nil {
		t.Fatal(err)
	}
	if !pf.Ready || pf.Version != version || pf.Reason() != "" || pf.AlreadyCurrent {
		t.Fatalf("%+v", pf)
	}
	if pf.DistributionBytes != 9+9+19 || pf.RequiredFreeBytes != 2<<30 || pf.FreeBytes != 100<<30 {
		t.Errorf("размеры: %+v", pf)
	}
	codes := map[string]bool{}
	for _, c := range pf.Checks {
		codes[c.Code] = c.OK
	}
	for _, want := range []string{domain.UpdErrReferenceUnknown, domain.UpdErrManifestNotReady, domain.UpdErrSMBAuthFailed,
		domain.UpdErrMachineOffline, domain.UpdErrInProgress, domain.UpdErrUnknownUnresolved, domain.UpdErrUnsupportedOS,
		domain.UpdErrServerPresent, domain.UpdErrApplicationRunning, domain.UpdErrRebootPending, domain.UpdErrInstallerBusy,
		domain.UpdErrDiskSpace} {
		if ok, found := codes[want]; !found || !ok {
			t.Errorf("проверка %s: найдена=%v ok=%v", want, found, ok)
		}
	}
	// Просмотр ничего не пишет: ни задач, ни аудита.
	noJob(t, e, m1)
	if n := len(e.audit(domain.ActionOneCUpdate)); n != 0 {
		t.Errorf("предпроверка не пишет в аудит: %d", n)
	}
}

func TestList_Jobs(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ready()
	a, b := e.addMachine(m1, nil, false), e.addMachine(m2, nil, false)
	e.request(a, false)
	e.request(b, true)
	all, err := e.svc.Jobs(context.Background(), "", 10, 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
	queued, _ := e.svc.Jobs(context.Background(), domain.JobQueued, 10, 0)
	failed, _ := e.svc.Jobs(context.Background(), domain.JobFailed, 10, 0)
	if len(queued) != 2 || len(failed) != 0 {
		t.Errorf("фильтр по состоянию: %d queued, %d failed", len(queued), len(failed))
	}
	if n, _ := e.svc.ActiveCount(context.Background()); n != 2 {
		t.Errorf("активных: %d", n)
	}
	if _, err := e.svc.Job(context.Background(), "00000000000000000000000000000000"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("нет такой задачи: %v", err)
	}
}
