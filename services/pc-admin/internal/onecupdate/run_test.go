package onecupdate_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// updated — машина после установки показывает эталонную версию в списке ПО.
func (e *env) installedAfterRefresh() {
	e.rem.software = func(m domain.Machine) (domain.SoftwareState, error) {
		e.setSoftware(m.ID, version)
		return domain.SoftwareState{MachineID: m.ID}, nil
	}
}

func newReadyEnv(t *testing.T) (*env, domain.Machine) {
	e := newEnv(t, envOpts{})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.setSoftware(m1, "8.3.24.1667")
	return e, m
}

func TestRun_InstallSuccess(t *testing.T) {
	e, m := newReadyEnv(t)
	e.installedAfterRefresh()
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobSucceeded || got.Phase != domain.PhaseDone || got.ErrorCode != "" || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("итог: %+v", got)
	}
	if got.Verified == nil || !*got.Verified || got.Warning != "" || got.RebootRequired {
		t.Errorf("сверка и перезагрузка: %+v", got)
	}
	if got.RemoteJobID != job.ID || got.StartedAt == nil || got.FinishedAt == nil {
		t.Errorf("служебные поля: %+v", got)
	}
	// Порядок шагов: проверка → копирование → запуск → опрос → сверка → очистка.
	calls := strings.Join(e.rem.callList(), ",")
	for _, want := range []string{"preflight,stage,install_start,status", "refresh_software,cleanup"} {
		if !strings.Contains(calls, want) {
			t.Errorf("порядок вызовов %q не содержит %q", calls, want)
		}
	}
	// Параметры копирования: версия, каталог подготовки, файлы манифеста с хэшами; параметры установки — только фиксированное.
	p := e.rem.stageParams[0]
	if p["version"] != version || p["staging_dir"] != `C:\ProgramData\bitrix-auto\onec` || p["path"] != "Версии 1с/"+version {
		t.Errorf("параметры копирования: %v", p)
	}
	raw, _ := json.Marshal(p["files"])
	if !strings.Contains(string(raw), sum("msi-bytes")) {
		t.Error("в параметрах копирования нет хэшей манифеста")
	}
	ip := e.rem.installParams[0]
	if ip["transform"] != "1049.mst" || ip["msi_name"] != "1CEnterprise 8 (x86-64).msi" || ip["job_id"] != job.ID {
		t.Errorf("параметры установки: %v", ip)
	}
	// Аудит: «начато» и итог; учётных данных нет нигде.
	if n := len(e.audit("onec.update")); n != 2 {
		t.Errorf("записей аудита: %d (начато + итог)", n)
	}
	e.assertNoSecret()
	if e.reg.Total("pc_admin_onec_update_jobs_total", "result", "succeeded") != 1 {
		t.Error("метрика итога")
	}
}

func TestRun_RebootRequiredIsSuccess(t *testing.T) {
	for _, code := range []int{3010, 1641} {
		e, m := newReadyEnv(t)
		e.installedAfterRefresh()
		e.rem.status = func(n int) (domain.RemoteJobStatus, error) {
			return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobDone, ExitCode: exit(code)}, nil
		}
		job := e.request(m, false).Job
		stop := e.run()
		got := e.waitFinal(job.ID)
		stop()
		if got.State != domain.JobSucceeded || !got.RebootRequired || *got.ExitCode != code {
			t.Errorf("код %d: %+v", code, got)
		}
	}
}

func TestRun_StageOnly(t *testing.T) {
	e, m := newReadyEnv(t)
	job := e.request(m, true).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobSucceeded || got.Mode != domain.ModeStageOnly || got.Verified != nil {
		t.Fatalf("итог: %+v", got)
	}
	if e.rem.count("install_start") != 0 || e.rem.count("cleanup") != 0 || e.rem.count("refresh_software") != 0 {
		t.Errorf("при stage_only установки и очистки нет: %v", e.rem.callList())
	}
}

func TestRun_StageResults(t *testing.T) {
	cases := []struct {
		status string
		code   string
		fuse   bool
	}{
		{domain.CmdHashMismatch, domain.UpdErrHashMismatch, false},
		{domain.CmdSMBAuthFailed, domain.UpdErrSMBAuthFailed, true},
		{domain.CmdSMBCredConfl, domain.UpdErrSMBCredentialsConflict, false},
		{domain.CmdSMBUnreach, domain.UpdErrSMBUnreachable, false},
		{domain.CmdUnsupportedOS, domain.UpdErrUnsupportedOS, false},
		{domain.CmdDiskSpace, domain.UpdErrDiskSpace, false},
		{"что_то_ещё", domain.UpdErrStageFailed, false},
	}
	for _, c := range cases {
		t.Run(c.status, func(t *testing.T) {
			e, m := newReadyEnv(t)
			e.rem.stage = func(map[string]any) (domain.CommandResult, error) { return domain.CommandResult{Status: c.status}, nil }
			job := e.request(m, false).Job
			defer e.run()()
			got := e.waitFinal(job.ID)
			if got.State != domain.JobFailed || got.ErrorCode != c.code {
				t.Fatalf("итог: %+v", got)
			}
			if e.rem.count("install_start") != 0 {
				t.Error("после неудачного копирования установки нет")
			}
			if (e.share.reportCount() == 1) != c.fuse {
				t.Errorf("предохранитель: отчётов %d, ожидалось %v", e.share.reportCount(), c.fuse)
			}
			e.assertNoSecret()
		})
	}
}

// После отказа учётной записи обменки остальные задачи не обращаются к обменке: падают сразу, без копирования.
func TestRun_AuthFailureStopsOthers(t *testing.T) {
	e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.Concurrency = 1 }})
	e.ready()
	a, b := e.addMachine(m1, nil, false), e.addMachine(m2, nil, false)
	e.rem.stage = func(map[string]any) (domain.CommandResult, error) {
		return domain.CommandResult{Status: domain.CmdSMBAuthFailed}, nil
	}
	ja, jb := e.request(a, false).Job, e.request(b, false).Job
	defer e.run()()
	ga, gb := e.waitFinal(ja.ID), e.waitFinal(jb.ID)
	if ga.ErrorCode != domain.UpdErrSMBAuthFailed || gb.ErrorCode != domain.UpdErrSMBAuthFailed {
		t.Fatalf("коды: %q %q", ga.ErrorCode, gb.ErrorCode)
	}
	if e.rem.count("stage") != 1 {
		t.Errorf("копирование должно быть выполнено один раз, было %d", e.rem.count("stage"))
	}
	if e.share.reportCount() != 1 {
		t.Errorf("отказ сообщается один раз: %d", e.share.reportCount())
	}
}

func TestRun_PreflightAtExecutionFails(t *testing.T) {
	e, m := newReadyEnv(t)
	job := e.request(m, false).Job
	e.rem.preflight = func() (domain.PreflightFacts, error) { f := goodFacts(); f.ClientRunning = true; return f, nil }
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrApplicationRunning || got.Phase != domain.PhasePreflight {
		t.Fatalf("итог: %+v", got)
	}
	if e.rem.count("stage") != 0 {
		t.Error("копирования не было")
	}
}

func TestRun_MachineOfflineAtExecution(t *testing.T) {
	e, m := newReadyEnv(t)
	job := e.request(m, false).Job
	e.rem.preflight = func() (domain.PreflightFacts, error) {
		return domain.PreflightFacts{}, &remote.RunError{Code: "unreachable"}
	}
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrMachineOffline {
		t.Fatalf("итог: %+v", got)
	}
}

func TestRun_StageOutcomeUnknownIsStageFailed(t *testing.T) {
	e, m := newReadyEnv(t)
	e.rem.stage = func(map[string]any) (domain.CommandResult, error) {
		return domain.CommandResult{}, &remote.OutcomeUnknownError{Err: context.DeadlineExceeded}
	}
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrStageFailed {
		t.Fatalf("копирование идемпотентно: обрыв — обычная неудача, получено %+v", got)
	}
}

func TestRun_StageWriteDeniedAndScriptFailure(t *testing.T) {
	e, m := newReadyEnv(t)
	e.rem.stage = func(map[string]any) (domain.CommandResult, error) {
		return domain.CommandResult{}, &domain.GuardError{Reason: "режим записи off"}
	}
	job := e.request(m, false).Job
	stop := e.run()
	if got := e.waitFinal(job.ID); got.ErrorCode != domain.UpdErrWriteDenied {
		t.Errorf("защита на шаге записи: %+v", got)
	}
	stop()

	e2, m2 := newReadyEnv(t)
	e2.rem.stage = func(map[string]any) (domain.CommandResult, error) {
		return domain.CommandResult{}, &remote.RunError{Code: "script_failed", ScriptMsg: "bad version"}
	}
	job2 := e2.request(m2, false).Job
	defer e2.run()()
	if got := e2.waitFinal(job2.ID); got.ErrorCode != domain.UpdErrStageFailed {
		t.Errorf("скрипт отказал: %+v", got)
	}
}

func TestRun_InstallerFailed(t *testing.T) {
	e, m := newReadyEnv(t)
	e.rem.status = func(int) (domain.RemoteJobStatus, error) {
		return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobFailed, ExitCode: exit(1603)}, nil
	}
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobFailed || got.ErrorCode != domain.UpdErrInstallerFailed || got.ExitCode == nil || *got.ExitCode != 1603 {
		t.Fatalf("итог: %+v", got)
	}
	if e.rem.count("cleanup") != 0 {
		t.Error("после неудачи каталог подготовки остаётся для разбора")
	}
}

func TestRun_InstallBusyAndNotStarted(t *testing.T) {
	for status, code := range map[string]string{domain.CmdBusy: domain.UpdErrInstallerBusy, domain.CmdNotStaged: domain.UpdErrInstallNotStarted} {
		e, m := newReadyEnv(t)
		e.rem.install = func() (domain.CommandResult, error) { return domain.CommandResult{Status: status}, nil }
		job := e.request(m, false).Job
		stop := e.run()
		got := e.waitFinal(job.ID)
		stop()
		if got.State != domain.JobFailed || got.ErrorCode != code {
			t.Errorf("%s: %+v", status, got)
		}
	}
}

// Процесс установки пропал (машину перезагрузили) — исход неизвестен, слепого повтора нет.
func TestRun_InstallLostIsUnknown(t *testing.T) {
	e, m := newReadyEnv(t)
	e.rem.status = func(int) (domain.RemoteJobStatus, error) {
		return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobLost}, nil
	}
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobUnknown || got.ErrorCode != domain.UpdErrInstallInterrupt {
		t.Fatalf("итог: %+v", got)
	}
	if e.rem.count("install_start") != 1 {
		t.Errorf("установка не повторяется: %d запусков", e.rem.count("install_start"))
	}
}

func TestRun_InstallTimeoutIsUnknown(t *testing.T) {
	e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.InstallTimeout = 150 * time.Millisecond }})
	e.ready()
	m := e.addMachine(m1, nil, false)
	e.rem.status = func(int) (domain.RemoteJobStatus, error) {
		return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobRunning}, nil
	}
	job := e.request(m, false).Job
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobUnknown || got.ErrorCode != domain.UpdErrInstallTimeout {
		t.Fatalf("итог: %+v", got)
	}
}

// Машина недоступна во время установки (перезагрузка, обрыв сети) — это не провал: опрос продолжается.
func TestRun_UnreachableDuringInstallRecovers(t *testing.T) {
	e, m := newReadyEnv(t)
	e.installedAfterRefresh()
	e.rem.status = func(n int) (domain.RemoteJobStatus, error) {
		switch {
		case n < 3:
			return domain.RemoteJobStatus{}, &remote.RunError{Code: "unreachable"}
		case n < 5:
			return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobRunning}, nil
		}
		return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobDone, ExitCode: exit(0)}, nil
	}
	job := e.request(m, false).Job
	defer e.run()()
	if got := e.waitFinal(job.ID); got.State != domain.JobSucceeded {
		t.Fatalf("итог: %+v", got)
	}
}

// Обрыв при запуске установки: сначала читается фактическое состояние задачи на машине.
func TestRun_InstallStartOutcomeUnknown(t *testing.T) {
	unknown := func() (domain.CommandResult, error) {
		return domain.CommandResult{}, &remote.OutcomeUnknownError{Err: context.DeadlineExceeded}
	}
	t.Run("задача на машине есть", func(t *testing.T) {
		e, m := newReadyEnv(t)
		e.installedAfterRefresh()
		e.rem.install = unknown
		job := e.request(m, false).Job
		defer e.run()()
		if got := e.waitFinal(job.ID); got.State != domain.JobSucceeded {
			t.Fatalf("итог: %+v", got)
		}
		if e.rem.count("install_start") != 1 {
			t.Errorf("повторного запуска быть не должно: %d", e.rem.count("install_start"))
		}
	})
	t.Run("задачи на машине нет — одна повторная попытка", func(t *testing.T) {
		e, m := newReadyEnv(t)
		e.installedAfterRefresh()
		calls := 0
		e.rem.install = func() (domain.CommandResult, error) {
			calls++
			if calls == 1 {
				return unknown()
			}
			return domain.CommandResult{Status: "started"}, nil
		}
		started := false
		e.rem.status = func(n int) (domain.RemoteJobStatus, error) {
			if !started && e.rem.count("install_start") < 2 {
				return domain.RemoteJobStatus{}, nil // после первого обрыва задачи нет
			}
			started = true
			return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobDone, ExitCode: exit(0)}, nil
		}
		job := e.request(m, false).Job
		defer e.run()()
		if got := e.waitFinal(job.ID); got.State != domain.JobSucceeded {
			t.Fatalf("итог: %+v", got)
		}
		if e.rem.count("install_start") != 2 {
			t.Errorf("запусков: %d", e.rem.count("install_start"))
		}
	})
	t.Run("обе попытки оборвались — неизвестный исход", func(t *testing.T) {
		e, m := newReadyEnv(t)
		e.rem.install = unknown
		e.rem.status = func(int) (domain.RemoteJobStatus, error) { return domain.RemoteJobStatus{}, nil }
		job := e.request(m, false).Job
		defer e.run()()
		if got := e.waitFinal(job.ID); got.State != domain.JobUnknown {
			t.Fatalf("итог: %+v", got)
		}
	})
}

func TestRun_VerifyWarnings(t *testing.T) {
	t.Run("версии нет в списке", func(t *testing.T) {
		e, m := newReadyEnv(t)
		job := e.request(m, false).Job // RefreshSoftware ничего не меняет: в списке прежняя версия
		defer e.run()()
		got := e.waitFinal(job.ID)
		if got.State != domain.JobSucceeded || got.Warning != domain.UpdWarnVersionNotListed || got.Verified == nil || *got.Verified {
			t.Fatalf("итог: %+v", got)
		}
	})
	t.Run("список ПО не прочитан", func(t *testing.T) {
		e, m := newReadyEnv(t)
		e.rem.software = func(domain.Machine) (domain.SoftwareState, error) {
			return domain.SoftwareState{}, &remote.RunError{Code: "unreachable"}
		}
		job := e.request(m, false).Job
		defer e.run()()
		got := e.waitFinal(job.ID)
		if got.State != domain.JobSucceeded || got.Warning != domain.UpdWarnVerifyFailed || got.Verified != nil {
			t.Fatalf("итог: %+v", got)
		}
	})
}

func TestRun_CleanupFailureIsNotFatal(t *testing.T) {
	e, m := newReadyEnv(t)
	e.installedAfterRefresh()
	e.rem.cleanup = func() (domain.CommandResult, error) {
		return domain.CommandResult{}, &remote.RunError{Code: "script_failed"}
	}
	job := e.request(m, false).Job
	defer e.run()()
	if got := e.waitFinal(job.ID); got.State != domain.JobSucceeded {
		t.Fatalf("итог: %+v", got)
	}
}

// Одновременно выполняется не больше Concurrency задач.
func TestRun_ConcurrencyLimit(t *testing.T) {
	e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.Concurrency = 1 }})
	e.ready()
	e.rem.stageHold = 60 * time.Millisecond
	a, b := e.addMachine(m1, nil, false), e.addMachine(m2, nil, false)
	ja, jb := e.request(a, true).Job, e.request(b, true).Job
	defer e.run()()
	e.waitFinal(ja.ID)
	e.waitFinal(jb.ID)
	if e.rem.peak != 1 {
		t.Errorf("одновременных копирований было %d, ожидалось 1", e.rem.peak)
	}
}

// Перезапуск сервиса: задача на стадии установки продолжается с чтения состояния на машине (без повторного копирования и
// запуска); ранние фазы завершаются кодом service_restarted.
func TestRun_ResumeAfterRestart(t *testing.T) {
	e, m := newReadyEnv(t)
	e.installedAfterRefresh()
	job := e.request(m, false).Job
	started := time.Now().UTC()
	job.State, job.Phase, job.StartedAt, job.RemoteJobID = domain.JobRunning, domain.PhaseInstall, &started, job.ID
	if err := e.st.UpdateJob(context.Background(), job, nil, started); err != nil {
		t.Fatal(err)
	}
	defer e.run()()
	got := e.waitFinal(job.ID)
	if got.State != domain.JobSucceeded {
		t.Fatalf("итог: %+v", got)
	}
	if e.rem.count("stage") != 0 || e.rem.count("install_start") != 0 {
		t.Errorf("после перезапуска не копируют и не запускают заново: %v", e.rem.callList())
	}
}

// Ранняя фаза (копирование) после перезапуска не продолжается: задача завершается кодом service_restarted.
func TestRun_ResumeEarlyPhaseFails(t *testing.T) {
	started := time.Now().UTC()
	e2, m2 := newReadyEnv(t)
	j2 := e2.request(m2, false).Job
	j2.State, j2.Phase, j2.StartedAt = domain.JobRunning, domain.PhaseStage, &started
	if err := e2.st.UpdateJob(context.Background(), j2, nil, started); err != nil {
		t.Fatal(err)
	}
	defer e2.run()()
	g2 := e2.waitFinal(j2.ID)
	if g2.State != domain.JobFailed || g2.ErrorCode != domain.UpdErrServiceRestarted {
		t.Fatalf("итог ранней фазы: %+v", g2)
	}
}
