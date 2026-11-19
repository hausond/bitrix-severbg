package routers

import (
	"context"
	"errors"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Тяжёлые операции обслуживания: перезагрузка, обновление RouterOS, обновление прошивки. После запуска (ответ 202) операция
// живёт в фоне: сервис переподключается к роутеру и по сбросу аптайма и версии определяет итог. Автоматических повторов
// и отката нет.

// MaintPreview — предпросмотр действия (dry_run) и данные для диалога панели.
type MaintPreview struct {
	Kind          string
	Version       string
	TargetVersion string
	Uptime        int64
	HasUptime     bool
	Wait          time.Duration
	Estimated     string
	WillBackup    bool
	NoRollback    bool
}

// MaintOutcome — итог запуска тяжёлой операции.
type MaintOutcome struct {
	Status  string
	Op      *domain.MaintenanceOp
	Preview MaintPreview
}

// MaintRequest — запрос тяжёлой операции. Confirm — название объекта, Fallback — подтверждение запасного доступа.
type MaintRequest struct {
	Kind     string
	Confirm  string
	Fallback bool
	DryRun   bool
}

// StartMaintenance проверяет условия и запускает перезагрузку, обновление или прошивку роутера. Условия (каждое — отказ
// до подключения, к роутеру ничего не уходит): защита записи, права обслуживания, состояние ok, нет событий
// «недоступен» и «ожидает осмотра», нет незавершённой операции, кулдаун, общий замок парка, подтверждения.
func (s *Service) StartMaintenance(ctx context.Context, who Who, id string, req MaintRequest) (MaintOutcome, error) {
	ms, err := s.maintStore()
	if err != nil {
		return MaintOutcome{}, err
	}
	cur, err := s.o.Store.GetRouter(ctx, id)
	if err != nil {
		return MaintOutcome{}, err
	}
	if err := checkHeavyInput(req, cur); err != nil {
		return MaintOutcome{}, err
	}
	approved, err := s.heavyConditions(ctx, ms, cur, req)
	if err != nil {
		return MaintOutcome{}, err
	}
	action := heavyAction(req.Kind)
	if !s.heavy.TryLock() {
		return MaintOutcome{}, &domain.MaintRefusal{Code: domain.RefuseMaintBusy, Detail: "идёт другая тяжёлая операция обслуживания: дождитесь её конца"}
	}
	heavyHeld := true
	defer func() {
		if heavyHeld {
			s.heavy.Unlock()
		}
	}()
	p, rel, unlock, err := s.beginSplit(ctx, who, id, action, false, true)
	if err != nil {
		return MaintOutcome{}, err
	}
	unlockHeld := true
	defer func() {
		if unlockHeld {
			unlock()
		}
	}()

	cfg := s.maintCfg()
	spec := routeros.MaintSpec{Kind: req.Kind, Approved: approved, MinFree: cfg.MinFree, DryRun: req.DryRun,
		Backup: routeros.BackupSpec{Base: domain.BackupFileBase(s.o.Now()), MaxBytes: cfg.BackupMaxBytes}}
	launch, cerr := s.o.Maint.Maintain(ctx, p.target(), spec, s.maintHooks(id, domain.BackupPreUpdate))
	rel()
	if cerr != nil {
		return s.heavyFailed(ctx, ms, p, id, action, req.Kind, launch, cerr)
	}
	preview := previewFor(req.Kind, launch.Before, approved, cfg)
	if _, _, ferr := s.finish(ctx, p, id, action, launch.Result, nil, launch.Status); ferr != nil {
		return MaintOutcome{}, ferr
	}
	if req.DryRun {
		return MaintOutcome{Status: domain.WriteDryRun, Preview: preview}, nil
	}
	op := domain.MaintenanceOp{RouterID: id, Kind: req.Kind, VersionBefore: launch.Before.Version, TargetVersion: approvedFor(req.Kind, approved), Actor: who.Actor}
	if launch.Before.HasUptime {
		u := launch.Before.Uptime
		op.UptimeBefore = &u
	}
	now := s.o.Now()
	// Аудит запуска уже записан общим итогом сеанса (finish); здесь — только строка операции.
	opID, err := ms.StartMaintenance(context.WithoutCancel(ctx), op, now, domain.AuditRecord{})
	if err != nil {
		return MaintOutcome{}, err
	}
	op.ID, op.State, op.StartedAt = opID, domain.MaintRunning, now
	// Фон владеет замками роутера и парка до итога.
	heavyHeld, unlockHeld = false, false
	s.wg.Add(1)
	go s.awaitReturn(p, op, launch.Before, unlock)
	return MaintOutcome{Status: "started", Op: &op, Preview: preview}, nil
}

func approvedFor(kind, approved string) string {
	if kind == domain.MaintUpdate {
		return approved
	}
	return ""
}

func heavyAction(kind string) string {
	switch kind {
	case domain.MaintUpdate:
		return domain.ActionRouterUpdateInstall
	case domain.MaintFirmware:
		return domain.ActionRouterFirmware
	}
	return domain.ActionRouterReboot
}

func checkHeavyInput(req MaintRequest, r domain.Router) error {
	switch req.Kind {
	case domain.MaintReboot, domain.MaintUpdate, domain.MaintFirmware:
	default:
		return &domain.FieldError{Field: "kind", Reason: "неизвестный вид операции"}
	}
	if err := domain.CheckConfirmName(req.Confirm, r.Name); err != nil {
		return err
	}
	if !req.Fallback {
		return &domain.FieldError{Field: "fallback_access", Reason: "подтвердите, что есть выезд на объект или доступ Winbox/MAC на случай сбоя"}
	}
	return nil
}

// heavyConditions — условия запуска, не требующие подключения к роутеру. Возвращает разрешённую версию линейки (обновление).
func (s *Service) heavyConditions(ctx context.Context, ms MaintStore, r domain.Router, req MaintRequest) (string, error) {
	if err := maintReady(r); err != nil {
		return "", err
	}
	if open, err := ms.HasOpenEvent(ctx, r.ID, domain.EventRouterUnreachable); err != nil {
		return "", err
	} else if open {
		return "", &domain.MaintRefusal{Code: domain.RefuseUnreachableOpen, Detail: "у роутера открыто событие «недоступен»: действие может отключить объект окончательно"}
	}
	if open, err := ms.HasOpenEvent(ctx, r.ID, domain.EventMaintAttention); err != nil {
		return "", err
	} else if open {
		return "", &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "роутер ожидает осмотра после прошлой операции: осмотрите его и подтвердите событие"}
	}
	if r.State != domain.RouterOK {
		return "", &domain.MaintRefusal{Code: domain.RefuseNotReady, Detail: "роутер не в состоянии ok: сначала проверьте связь"}
	}
	last, err := ms.LatestMaintenance(ctx, r.ID)
	if err != nil {
		return "", err
	}
	if last != nil && last.State == domain.MaintRunning {
		return "", &domain.MaintRefusal{Code: domain.RefuseMaintBusy, Detail: "у роутера уже идёт операция обслуживания"}
	}
	cfg := s.maintCfg()
	if req.Kind == domain.MaintReboot {
		if end, err := ms.LastMaintenanceEnd(ctx, r.ID); err != nil {
			return "", err
		} else if end != nil && s.o.Now().Before(end.Add(cfg.RebootCooldown)) {
			return "", &domain.MaintRefusal{Code: domain.RefuseRebootCooldown, Detail: "роутер недавно перезагружался или обновлялся: повтор возможен не раньше " + end.Add(cfg.RebootCooldown).UTC().Format(time.RFC3339)}
		}
	}
	if req.Kind != domain.MaintUpdate {
		return "", nil
	}
	approved, err := s.approvedFor(ctx, domain.RouterMajor(r.ROSVersion))
	if err != nil {
		return "", err
	}
	if approved == "" {
		return "", &domain.MaintRefusal{Code: domain.RefuseNotApproved, Detail: "для линейки роутера не утверждена разрешённая версия"}
	}
	return approved, nil
}

func previewFor(kind string, before routeros.MaintSnapshot, approved string, cfg MaintConfig) MaintPreview {
	pv := MaintPreview{Kind: kind, Version: before.Version, Uptime: before.Uptime, HasUptime: before.HasUptime, Wait: cfg.RebootWait,
		Estimated: domain.EstimatedRebootDowntime}
	if kind != domain.MaintReboot {
		pv.Wait, pv.Estimated = cfg.UpdateWait, domain.EstimatedUpdateDowntime
		pv.NoRollback = true
	}
	if kind == domain.MaintUpdate {
		pv.TargetVersion, pv.WillBackup = approved, true
	}
	return pv
}

// heavyFailed — запуск не удался: отказ или ошибка до отправки команды (запись в аудит — общим итогом). Исключение —
// прошивка, у которой команда записи уже ушла, но конец её подтвердить нельзя: перезагрузки не было, роутер ждёт осмотра.
func (s *Service) heavyFailed(ctx context.Context, ms MaintStore, p prepared, id, action, kind string, launch routeros.MaintLaunch, cerr error) (MaintOutcome, error) {
	_, timedOut, ferr := s.finish(ctx, p, id, action, launch.Result, cerr, "")
	if ferr != nil {
		return MaintOutcome{}, ferr
	}
	var fu *routeros.FirmwareUnconfirmedError
	if errors.As(cerr, &fu) {
		s.recordInstantFailure(ctx, ms, p, id, kind, launch.Before, domain.MaintCodeFirmwareUnconfirmed)
	}
	if timedOut {
		return MaintOutcome{}, &TimeoutError{Err: cerr}
	}
	return MaintOutcome{}, cerr
}

// recordInstantFailure записывает операцию, закончившуюся сразу неудачей, после которой роутер требует осмотра.
func (s *Service) recordInstantFailure(ctx context.Context, ms MaintStore, p prepared, id, kind string, before routeros.MaintSnapshot, code string) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now := s.o.Now()
	opID, err := ms.StartMaintenance(sctx, domain.MaintenanceOp{RouterID: id, Kind: kind, VersionBefore: before.Version, Actor: p.rec.Actor}, now, domain.AuditRecord{})
	if err != nil {
		s.o.Logger.ErrorContext(ctx, "операция обслуживания не записана", "router_id", id, "err", err.Error())
		return
	}
	// Отказ записан в аудит общим итогом сеанса; здесь — событие «ожидает осмотра» и строка операции.
	if _, err := ms.FinishMaintenance(sctx, opID, store.MaintFinish{State: domain.MaintFailed, Code: code}, now, domain.AuditRecord{}); err != nil {
		s.o.Logger.ErrorContext(ctx, "итог операции обслуживания не записан", "router_id", id, "err", err.Error())
	}
}

// ---- Ожидание возврата ----

// awaitReturn ждёт возврата роутера и записывает итог. Владеет замком роутера (unlock) и общим замком парка.
func (s *Service) awaitReturn(p prepared, op domain.MaintenanceOp, before routeros.MaintSnapshot, unlock func()) {
	defer s.wg.Done()
	defer s.heavy.Unlock()
	defer unlock()
	cfg := s.maintCfg()
	wait, poll := cfg.RebootWait, cfg.PollReboot
	if op.Kind != domain.MaintReboot {
		wait, poll = cfg.UpdateWait, cfg.PollUpdate
	}
	// Ожидание меряется настоящими часами: это реальное время работы роутера, а не время в записях.
	start := time.Now()
	w := &returnWatch{s: s, p: p, op: op, before: before, start: start, deadline: start.Add(wait), cfg: cfg}
	fin := w.run(poll)
	s.recordFinish(p, op, fin)
}

type returnWatch struct {
	s        *Service
	p        prepared
	op       domain.MaintenanceOp
	before   routeros.MaintSnapshot
	start    time.Time
	deadline time.Time
	cfg      MaintConfig
	sawDown  bool
}

// run опрашивает роутер, пока итог не станет известен.
func (w *returnWatch) run(poll time.Duration) store.MaintFinish {
	for {
		timer := time.NewTimer(poll)
		select {
		case <-w.s.ctx.Done():
			timer.Stop()
			return store.MaintFinish{State: domain.MaintInterrupted, Code: domain.MaintCodeServiceRestarted}
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(w.s.ctx, 60*time.Second)
		snap, res, err := w.s.o.Maint.State(ctx, w.p.target())
		cancel()
		if fin, done := w.step(snap, res, err); done {
			return fin
		}
		if !time.Now().Before(w.deadline) {
			return w.expired()
		}
	}
}

// step разбирает один опрос. done — итог известен.
func (w *returnWatch) step(snap routeros.MaintSnapshot, res routeros.Result, err error) (store.MaintFinish, bool) {
	if err != nil {
		var re *routeros.Error
		if errors.As(err, &re) {
			switch re.Code {
			case routeros.CodeAuthFailed, routeros.CodeHostKeyMismatch:
				// Вход не принят: пауза роутера, дальше не стучимся (блокировка адреса недопустима).
				o := outcome(res, err)
				return store.MaintFinish{State: domain.MaintFailed, Code: domain.MaintCodeAuthFailed, Outcome: &o}, true
			case routeros.CodeCommandFailed, routeros.CodeOutputTooLarge:
				if !res.Authenticated {
					w.sawDown = true
				}
				return store.MaintFinish{}, false
			}
		}
		w.sawDown = true
		return store.MaintFinish{}, false
	}
	elapsed := time.Since(w.start)
	reset := snap.HasUptime && ((w.before.HasUptime && snap.Uptime < w.before.Uptime) || (w.sawDown && time.Duration(snap.Uptime)*time.Second <= elapsed+30*time.Second))
	o := outcome(res, nil)
	if !reset {
		return w.noReset(snap, &o, elapsed)
	}
	return w.judge(snap, &o, elapsed), true
}

// noReset — роутер отвечает, но аптайм не сброшен. Перезагрузка, не начавшаяся за NotStartedAfter, — итог; установка
// пакетов может идти долго (скачивание), пока роутер сообщает об этом.
func (w *returnWatch) noReset(snap routeros.MaintSnapshot, o *domain.RouterCheckOutcome, elapsed time.Duration) (store.MaintFinish, bool) {
	if w.op.Kind == domain.MaintUpdate {
		if elapsed >= w.cfg.NotStartedAfter && !snap.Downloading() {
			code := domain.MaintCodeInstallNotStarted
			if snap.UpdateError() {
				code = domain.MaintCodeDownloadFailed
			}
			return store.MaintFinish{State: domain.MaintFailed, Code: code, VersionAfter: snap.Version, Outcome: o}, true
		}
		return store.MaintFinish{}, false
	}
	if !w.sawDown && elapsed >= w.cfg.NotStartedAfter {
		return store.MaintFinish{State: domain.MaintFailed, Code: domain.MaintCodeRebootNotStarted, VersionAfter: snap.Version, Outcome: o}, true
	}
	return store.MaintFinish{}, false
}

// judge — роутер вернулся со сброшенным аптаймом: итог по виду операции.
func (w *returnWatch) judge(snap routeros.MaintSnapshot, o *domain.RouterCheckOutcome, elapsed time.Duration) store.MaintFinish {
	down := int64(elapsed / time.Second)
	fin := store.MaintFinish{State: domain.MaintReturned, VersionAfter: snap.Version, Downtime: &down, Outcome: o}
	switch w.op.Kind {
	case domain.MaintUpdate:
		v, ok := domain.ParseROSVersion(snap.Version)
		t, tok := domain.ParseStableVersion(w.op.TargetVersion)
		if ok && tok && v.Compare(t) == 0 {
			fin.State = domain.MaintUpdated
		} else {
			fin.State = domain.MaintVersionMismatch
		}
	case domain.MaintFirmware:
		if snap.FWCurrent == "" || snap.FWCurrent != w.before.FWUpgrade {
			fin.State, fin.Code = domain.MaintFailed, domain.MaintCodeFirmwareNotApplied
		}
	}
	fin.Expected = true
	return fin
}

// expired — срок ожидания вышел.
func (w *returnWatch) expired() store.MaintFinish {
	return store.MaintFinish{State: domain.MaintNotReturned}
}

// recordFinish записывает итог операции (независимо от отмены запроса) и аудит.
func (s *Service) recordFinish(p prepared, op domain.MaintenanceOp, fin store.MaintFinish) {
	ms, err := s.maintStore()
	if err != nil {
		return
	}
	rec := p.rec
	rec.Action, rec.Result, rec.Detail = heavyAction(op.Kind), domain.ResultOK, fin.State
	if fin.State == domain.MaintFailed || domain.MaintAttentionState(fin.State) {
		rec.Result = domain.ResultError
	}
	if fin.Code != "" {
		rec.Detail += "; " + fin.Code
	}
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := ms.FinishMaintenance(sctx, op.ID, fin, s.o.Now(), rec); err != nil {
		s.o.Logger.ErrorContext(sctx, "итог операции обслуживания не записан", "router_id", op.RouterID, "err", err.Error())
		return
	}
	s.o.Metrics.Inc(metricActions, rec.Action, fin.State)
	s.o.Logger.InfoContext(sctx, "операция обслуживания завершена", "router_id", op.RouterID, "kind", op.Kind, "state", fin.State, "code", fin.Code)
}
