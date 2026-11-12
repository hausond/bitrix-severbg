package routers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
)

const (
	metricCollects = "pc_admin_router_collects_total"
	// defaultActiveWindow — как недавно DHCP-клиент должен быть виден, чтобы считаться активным по одной лишь аренде.
	defaultActiveWindow = 15 * time.Minute
)

// CollectOutcome — итог сбора устройств с роутера.
type CollectOutcome struct {
	Router  domain.Router
	Outcome domain.RouterCheckOutcome
	Run     domain.CollectRun
	// SnapshotReplaced — снимок роутера в базе заменён этим сбором.
	SnapshotReplaced bool
}

// Collect собирает устройства с роутера: один SSH-сеанс, команды только чтения. Защиты те же, что у Check
// (проверка связи и сбор делят замок роутера и минимальный интервал): отказ до подключения — ErrNoPassword,
// ErrPaused, *TooSoonError, ErrCollectInProgress, store.ErrRouterNotFound, *SecretsError; к роутеру тогда ничего
// не отправлялось. Неудача сбора (нет связи, неверный пароль, источник упал) — не ошибка вызова: итог в
// CollectOutcome.Run и в базе; таймаут подключения — *TimeoutError (итог тоже записан). Снимок заменяется, только
// если все источники отработали.
func (s *Service) Collect(ctx context.Context, who Who, id string) (CollectOutcome, error) {
	if s.o.Collector == nil {
		return CollectOutcome{}, ErrCollectDisabled
	}
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return CollectOutcome{}, ErrCollectInProgress
	}
	defer mu.Unlock()

	p, err := s.prepare(ctx, who, id, domain.ActionRouterCollect)
	if err != nil {
		return CollectOutcome{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return CollectOutcome{}, err
	}
	started := s.o.Now()
	res, cerr := s.o.Collector.Collect(ctx, p.target())
	s.release()
	finished := s.o.Now()

	save, snapshotted := s.buildCollect(res, cerr, started, finished)
	rec := p.rec
	rec.Result, rec.Detail = domain.ResultOK, auditDetail(save.Run, save.Snapshot)
	if save.Run.Result != domain.CollectOK {
		rec.Result = domain.ResultError
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, run, err := s.o.Store.SaveRouterCollect(sctx, id, save, finished, rec)
	if err != nil {
		return CollectOutcome{}, err
	}
	label := run.Result
	if run.Result == domain.CollectFailed && run.ErrorCode != "" {
		label = run.ErrorCode
	}
	s.o.Metrics.Inc(metricCollects, label)
	s.o.Logger.InfoContext(ctx, "сбор с роутера", "router_id", id, "result", run.Result, "clients", run.Clients,
		"neighbors", run.Neighbors, "parse_skipped", run.ParseSkipped)
	out := CollectOutcome{Router: router, Outcome: save.Outcome, Run: run, SnapshotReplaced: snapshotted}
	if cerr != nil && save.Outcome.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}

// buildCollect переводит итог исполнителя в запись для базы. Результат: ok — все источники отработали (снимок
// заменяется); partial — часть источников упала; failed — подключение или вход не удались либо не отработал ни один
// источник.
func (s *Service) buildCollect(res routeros.CollectResult, cerr error, started, finished time.Time) (domain.RouterCollectSave, bool) {
	save := domain.RouterCollectSave{Outcome: outcome(res.Result, cerr)}
	run := domain.CollectRun{StartedAt: started, FinishedAt: finished, Sources: res.Sources}
	for _, src := range res.Sources {
		run.ParseSkipped += src.ParseSkipped
	}
	if cerr != nil {
		run.Result, run.ErrorCode = domain.CollectFailed, save.Outcome.ErrorCode
		run.Sources = nil
		run.ParseSkipped = 0
		save.Run = run
		return save, false
	}
	okN, failedN, firstFail := 0, 0, ""
	for _, src := range res.Sources {
		switch src.Status {
		case domain.SourceOK:
			okN++
		case domain.SourceFailed:
			failedN++
			if firstFail == "" {
				firstFail = src.ErrorCode
			}
		}
	}
	switch {
	case failedN == 0 && okN > 0:
		run.Result = domain.CollectOK
		window := s.o.ActiveWindow
		if window <= 0 {
			window = defaultActiveWindow
		}
		snap := domain.MergeSnapshot(res.Raw, window, domain.MergeOptions{StoreHostnames: s.o.StoreHostnames,
			MaxClients: s.o.MaxClients, Now: finished})
		save.Snapshot = &snap
		save.Run = run
		return save, true
	case okN == 0:
		run.Result, run.ErrorCode = domain.CollectFailed, firstFail
		if run.ErrorCode == "" {
			run.ErrorCode = domain.RouterErrCommandFailed
		}
	default:
		run.Result = domain.CollectPartial
	}
	save.Run = run
	return save, false
}

// auditDetail — подробность записи аудита: итог и числа, без данных устройств и адресов.
func auditDetail(run domain.CollectRun, snap *domain.RouterSnapshot) string {
	switch run.Result {
	case domain.CollectOK:
		total, active := snap.CountClients()
		return fmt.Sprintf("ok; clients=%d; active=%d; neighbors=%d; parse_skipped=%d", total, active, len(snap.Neighbors), run.ParseSkipped)
	case domain.CollectPartial:
		var failed []string
		for _, src := range run.Sources {
			if src.Status == domain.SourceFailed {
				failed = append(failed, src.Source)
			}
		}
		return "partial; failed=" + strings.Join(failed, ",")
	}
	if run.ErrorCode != "" {
		return "failed; " + run.ErrorCode
	}
	return "failed"
}
