package onecupdate

import (
	"context"
	"errors"
	"strconv"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Run — цикл сервиса: расчёт манифеста эталонной версии и выполнение очереди задач. Возвращается, когда ctx отменён и
// запущенные задачи остановились. Задача, прерванная остановкой сервиса, остаётся в состоянии running: если она уже
// дошла до установки, после запуска её ход читается с машины дальше; ранние фазы (проверка, копирование) завершаются
// кодом service_restarted — копирование безопасно повторить новой задачей.
func (s *Service) Run(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.manifestLoop(ctx)
	}()
	s.resume(ctx)
	t := time.NewTicker(s.o.TickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return
		case <-t.C:
			s.dispatch(ctx)
		}
	}
}

func (s *Service) manifestLoop(ctx context.Context) {
	for {
		if err := s.EnsureManifest(ctx); err != nil && ctx.Err() == nil {
			s.o.Logger.Error("расчёт манифеста дистрибутива 1С не удался", "err", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(manifestEvery):
		}
	}
}

// resume подхватывает задачи, оставшиеся в работе после остановки сервиса.
func (s *Service) resume(ctx context.Context) {
	jobs, err := s.o.Store.JobsInStates(ctx, domain.JobRunning)
	if err != nil {
		s.o.Logger.Error("задачи обновления 1С не прочитаны при запуске", "err", err.Error())
		return
	}
	for _, j := range jobs {
		if j.Phase == domain.PhaseInstall {
			s.start(ctx, j, true)
			continue
		}
		r := s.newRun(j)
		r.fail(ctx, domain.UpdErrServiceRestarted)
	}
	s.setActiveGauge(ctx)
}

// dispatch берёт из очереди задачи в пределах параллелизма.
func (s *Service) dispatch(ctx context.Context) {
	free := s.o.Update.Concurrency - int(s.active.Load())
	if free <= 0 {
		return
	}
	jobs, err := s.o.Store.ClaimQueuedJobs(ctx, free, s.o.Now())
	if err != nil {
		if ctx.Err() == nil {
			s.o.Logger.Error("очередь обновлений 1С не прочитана", "err", err.Error())
		}
		return
	}
	for _, j := range jobs {
		s.start(ctx, j, false)
	}
}

func (s *Service) start(ctx context.Context, j domain.Job, resumed bool) {
	s.active.Add(1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.active.Add(-1)
		s.newRun(j).execute(ctx, resumed)
	}()
}

// jobRun — выполнение одной задачи.
type jobRun struct {
	s   *Service
	job domain.Job
	m   domain.Machine
	who remote.Who
}

func (s *Service) newRun(j domain.Job) *jobRun {
	return &jobRun{s: s, job: j, who: remote.Who{Actor: j.Actor, Caller: "onec-update", RequestID: j.ID}}
}

// execute проводит задачу по фазам. Отмена ctx (остановка сервиса) состояние не меняет.
func (r *jobRun) execute(ctx context.Context, resumed bool) {
	m, err := r.s.o.Store.GetMachine(ctx, r.job.MachineID)
	if err != nil {
		if ctx.Err() == nil {
			r.fail(ctx, domain.UpdErrMachineOffline)
		}
		return
	}
	r.m = m
	if resumed {
		if r.install(ctx, true) {
			r.finishInstall(ctx)
		}
		return
	}
	if r.s.o.Share.PausedReason() != "" {
		r.fail(ctx, domain.UpdErrSMBAuthFailed)
		return
	}
	if !r.preflight(ctx) || !r.stage(ctx) {
		return
	}
	if r.job.Mode == domain.ModeStageOnly {
		r.succeed(ctx)
		return
	}
	if r.install(ctx, false) {
		r.finishInstall(ctx)
	}
}

// finishInstall — после успешной установки: сверка по списку ПО, очистка, итог.
func (r *jobRun) finishInstall(ctx context.Context) {
	r.verify(ctx)
	if ctx.Err() != nil {
		return
	}
	r.cleanup(ctx)
	if ctx.Err() != nil {
		return
	}
	r.succeed(ctx)
}

// setPhase сохраняет фазу задачи.
func (r *jobRun) setPhase(ctx context.Context, p domain.JobPhase) {
	r.job.Phase = p
	r.save(ctx, nil)
}

// save записывает изменения задачи; ошибка — только в журнал (задача на этом шаге уже выполняется). Запись идёт
// и при остановке сервиса, чтобы фаза не терялась.
func (r *jobRun) save(ctx context.Context, audit *domain.AuditRecord) {
	err := r.s.o.Store.UpdateJob(context.WithoutCancel(ctx), r.job, audit, r.s.o.Now())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		r.s.o.Logger.ErrorContext(ctx, "задача обновления 1С не сохранена", "job_id", r.job.ID, "err", err.Error())
	}
}

// fail завершает задачу ошибкой с кодом причины.
func (r *jobRun) fail(ctx context.Context, code string) { r.finish(ctx, domain.JobFailed, code) }

// unknown завершает задачу с неизвестным исходом: слепой повтор запрещён, сначала читается состояние машины.
func (r *jobRun) unknown(ctx context.Context, code string) { r.finish(ctx, domain.JobUnknown, code) }

func (r *jobRun) succeed(ctx context.Context) {
	r.job.Phase = domain.PhaseDone
	r.finish(ctx, domain.JobSucceeded, "")
	if hook := r.s.o.AfterInstall; hook != nil && r.job.Mode == domain.ModeInstall && r.job.Verified != nil && *r.job.Verified {
		hook(context.WithoutCancel(ctx), r.who, r.job.MachineID)
	}
}

// finish пишет итог задачи и запись аудита (без имён машин, путей, учётных данных и вывода скриптов).
func (r *jobRun) finish(ctx context.Context, state domain.JobState, code string) {
	now := r.s.o.Now().UTC()
	r.job.State, r.job.ErrorCode, r.job.FinishedAt = state, code, &now
	result := domain.ResultOK
	detail := "обновление 1С завершено: вид " + string(r.job.Kind) + ", " + string(r.job.Mode) + " " + r.job.Version + " задача " + r.job.ID
	if state != domain.JobSucceeded {
		result = domain.ResultError
		detail = "обновление 1С: вид " + string(r.job.Kind) + ", " + string(state) + " " + code + ", фаза " + string(r.job.Phase) + ", " + r.job.Version + " задача " + r.job.ID
	}
	if r.job.ExitCode != nil {
		detail += " код " + strconv.Itoa(*r.job.ExitCode)
	}
	if r.job.Warning != "" {
		detail += " предупреждение " + r.job.Warning
	}
	r.save(ctx, &domain.AuditRecord{Actor: r.job.Actor, Caller: r.who.Caller, Action: domain.ActionOneCUpdate, MachineID: r.job.MachineID,
		Result: result, Detail: detail, RequestID: r.job.ID})
	res := string(state)
	if code != "" {
		res += "_" + code
	}
	r.s.o.Metrics.Inc(metricJobs, string(r.job.Kind), string(r.job.Mode), res)
	r.s.setActiveGauge(context.WithoutCancel(ctx))
	r.s.o.Logger.InfoContext(ctx, "задача обновления 1С завершена", "job_id", r.job.ID, "state", state, "code", code,
		"phase", r.job.Phase, "mode", r.job.Mode, "version", r.job.Version)
}
