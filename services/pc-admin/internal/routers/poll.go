package routers

import (
	"context"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
)

const metricPolls = "pc_admin_router_polls_total"

// Опрос роутеров по расписанию (шаги 10.18c и 10.21). Расписание, профили, предохранитель и сетевая эвристика — в
// пакете routerpoll; здесь — исполнитель одного опроса. Он идёт через те же защиты, что Check и Collect: замок роутера
// (ручное действие и опрос не идут одновременно), пауза и «нет пароля», минимальный интервал, общий предел
// параллельности, один сеанс на роутер.

// PollDecision — решение планировщика по итогу сеанса: когда опрашивать дальше, сколько неудач подряд записать и
// создавать ли событие недоступности. Принимается после сеанса и до записи итога (сетевая эвристика планировщика
// должна учесть этот итог раньше, чем он попадёт в базу).
type PollDecision struct {
	NextDue             time.Time
	Failures            int
	SuppressUnreachable bool
}

// PollRequest — запрос опроса одного роутера.
type PollRequest struct {
	// CheckOnly — только проверка связи (как опрос шага 10.18c): ни устройств, ни разделов, ни конфигурации; Profiles
	// в этом случае пуст.
	CheckOnly bool
	// Profiles — какие профили выполнить в сеансе (лёгкий — сбор устройств — входит всегда, если не CheckOnly).
	Profiles domain.PollProfiles
	// Decide вызывается один раз после сеанса. Обязателен.
	Decide func(o domain.RouterCheckOutcome) PollDecision
}

// PollOutcome — итог опроса.
type PollOutcome struct {
	Router  domain.Router
	Outcome domain.RouterCheckOutcome
	Run     domain.CollectRun
	// Profiles — профили, выполненные в сеансе (конфигурация отключается, если её негде хранить).
	Profiles domain.PollProfiles
}

// Poll — опрос роутера планировщиком: один SSH-сеанс выполняет все профили, которым подошло время (лёгкий — сбор
// устройств; тяжёлый — плюс разделы данных; конфигурация — плюс экспорт; в режиме CheckOnly — только проверка связи).
// Отказ до подключения — ErrNoPassword, ErrPaused, *TooSoonError, ErrCollectInProgress, store.ErrRouterNotFound,
// *SecretsError; к роутеру тогда ничего не отправлялось и расписание не менялось. Неудача сеанса — не ошибка вызова:
// итог (расписание, события) записан одной транзакцией. Запись в аудит — только по Who.Quiet == false.
func (s *Service) Poll(ctx context.Context, who Who, id string, req PollRequest) (PollOutcome, error) {
	if req.Decide == nil || (!req.CheckOnly && s.o.Poller == nil) {
		return PollOutcome{}, ErrCollectDisabled
	}
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return PollOutcome{}, ErrCollectInProgress
	}
	defer mu.Unlock()

	action := domain.ActionRouterPoll
	p, err := s.prepare(ctx, who, id, action)
	if err != nil {
		return PollOutcome{}, err
	}
	if err := s.acquire(ctx); err != nil {
		return PollOutcome{}, err
	}
	prof := req.Profiles
	if req.CheckOnly || !s.o.StoreConfig {
		prof.Config = false
	}
	if req.CheckOnly {
		prof = domain.PollProfiles{}
	}
	started := s.o.Now()
	var (
		res  routeros.PollResult
		perr error
	)
	if req.CheckOnly {
		var cres routeros.Result
		cres, perr = s.o.Checker.Check(ctx, p.target())
		res.Result = cres
	} else {
		res, perr = s.o.Poller.Poll(ctx, p.target(), routeros.PollRequest{Sections: prof.Sections, Config: prof.Config})
	}
	s.release()
	finished := s.o.Now()

	if req.CheckOnly {
		return s.finishCheckOnly(ctx, p, id, res.Result, perr, req, finished)
	}
	save, _ := s.buildCollect(res.CollectResult, perr, started, finished)
	d := req.Decide(save.Outcome)
	ps := &domain.PollSave{Profiles: prof, NextDue: d.NextDue, Failures: d.Failures, SuppressUnreachable: d.SuppressUnreachable}
	if res.Config != nil && res.Config.ErrorCode == "" && save.Outcome.OK {
		ps.Config = &domain.ConfigSave{Reason: domain.ConfigReasonScheduled, Content: res.Config.Text,
			ROSVersion: res.Info.Version, Keep: s.keep()}
	}
	save.Poll = ps

	rec := p.rec
	rec.Result, rec.Detail = domain.ResultOK, auditDetail(save.Run, save.Snapshot)
	if save.Run.Result != domain.CollectOK {
		rec.Result = domain.ResultError
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	router, run, err := s.o.Store.SaveRouterCollect(sctx, id, save, finished, rec)
	if err != nil {
		return PollOutcome{}, err
	}
	label := run.Result
	if save.Outcome.ErrorCode != "" {
		label = save.Outcome.ErrorCode
	} else if run.Result == domain.CollectFailed && run.ErrorCode != "" {
		label = run.ErrorCode
	}
	s.o.Metrics.Inc(metricPolls, prof.Name(), label)
	s.o.Logger.InfoContext(ctx, "опрос роутера", "router_id", id, "profile", prof.Name(), "result", label,
		"clients", run.Clients, "failures", d.Failures)
	return PollOutcome{Router: router, Outcome: save.Outcome, Run: run, Profiles: prof}, nil
}

// finishCheckOnly записывает итог опроса «только проверка связи»: тот же итог, что у Check, плюс расписание и события
// роутера (недоступность, пауза, перезагрузка, версия) одной транзакцией.
func (s *Service) finishCheckOnly(ctx context.Context, p prepared, id string, res routeros.Result, cerr error,
	req PollRequest, finished time.Time) (PollOutcome, error) {
	out := outcome(res, cerr)
	d := req.Decide(out)
	rec := p.rec
	rec.Result, rec.Detail = domain.ResultOK, "ok"
	if !out.OK {
		rec.Result, rec.Detail = domain.ResultError, out.ErrorCode
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	router, err := s.o.Store.SaveRouterPollCheck(sctx, id, out, domain.PollSave{NextDue: d.NextDue, Failures: d.Failures,
		SuppressUnreachable: d.SuppressUnreachable}, finished, rec)
	if err != nil {
		return PollOutcome{}, err
	}
	s.o.Metrics.Inc(metricChecks, resultLabel(out))
	s.o.Metrics.Inc(metricPolls, "check", resultLabel(out))
	s.o.Logger.InfoContext(ctx, "опрос роутера", "router_id", id, "profile", "check", "result", resultLabel(out), "failures", d.Failures)
	return PollOutcome{Router: router, Outcome: out}, nil
}
