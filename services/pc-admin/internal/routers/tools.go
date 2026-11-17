package routers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
)

// ConfigOutcome — итог снятия конфигурации. Неудача самой команды экспорта (слишком большой вывод, отказ) — не ошибка
// вызова: роутер при этом отвечает, итог — в ErrorCode.
type ConfigOutcome struct {
	Router domain.Router
	// Snapshot — версия, ставшая последней (новая или прежняя, если конфигурация не изменилась); nil — не получена.
	Snapshot *domain.ConfigSnapshot
	// Changed — получена новая версия (конфигурация отличается от прежней).
	Changed   bool
	ErrorCode string
}

// LogOutcome — итог чтения журнала. Строки в базе, журнале сервиса и аудите не сохраняются.
type LogOutcome struct {
	Router    domain.Router
	Lines     []string
	ErrorCode string
}

// OwnedNATOutcome — правила dstnat с меткой сервиса (список для выбора действия в панели).
type OwnedNATOutcome struct {
	Router    domain.Router
	Rules     []domain.NATRule
	ErrorCode string
}

// OwnedNAT читает свои правила проброса по запросу. Правила нигде не сохраняются: в базе — только итог проверки роутера,
// в аудите — число правил. Отказ самой команды чтения — не ошибка вызова: код возвращается в ErrorCode.
func (s *Service) OwnedNAT(ctx context.Context, who Who, id string) (OwnedNATOutcome, error) {
	p, done, err := s.session(ctx, who, id, domain.ActionRouterNATList)
	if err != nil {
		return OwnedNATOutcome{}, err
	}
	res, cerr := s.o.Tools.OwnedNAT(ctx, p.target())
	done()

	var out OwnedNATOutcome
	code, cmdFail := commandFailure(res.Result, cerr)
	outc := outcome(res.Result, cerr)
	detail := fmt.Sprintf("ok; rules=%d", len(res.Rules))
	switch {
	case cmdFail:
		outc, out.ErrorCode = outcome(res.Result, nil), code
		detail = "failed; " + code
	case cerr != nil:
		detail = "failed; " + outc.ErrorCode
	default:
		out.Rules = res.Rules
	}
	router, _, err := s.saveWith(ctx, id, outc, nil, p.rec, detail)
	if err != nil {
		return OwnedNATOutcome{}, err
	}
	out.Router = router
	label := "ok"
	if out.ErrorCode != "" {
		label = out.ErrorCode
	} else if cerr != nil {
		label = outc.ErrorCode
	}
	s.o.Metrics.Inc(metricActions, "nat_list", label)
	s.o.Logger.InfoContext(ctx, "чтение своих правил NAT", "router_id", id, "rules", len(out.Rules))
	if cerr != nil && !cmdFail && outc.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}

// session — общая часть действий по запросу: замок роутера, защиты до подключения (prepare), параллельность. Отказ до
// подключения — как у Collect; роутер занят — ErrRefreshInProgress.
func (s *Service) session(ctx context.Context, who Who, id, action string) (prepared, func(), error) {
	if s.o.Tools == nil {
		return prepared{}, nil, ErrCollectDisabled
	}
	mu := s.lockFor(id)
	if !mu.TryLock() {
		return prepared{}, nil, ErrRefreshInProgress
	}
	p, err := s.prepare(ctx, who, id, action)
	if err != nil {
		mu.Unlock()
		return prepared{}, nil, err
	}
	if err := s.acquire(ctx); err != nil {
		mu.Unlock()
		return prepared{}, nil, err
	}
	return p, func() { s.release(); mu.Unlock() }, nil
}

// commandFailure отделяет отказ самой команды чтения (вход и сведения о роутере прошли) от отказа подключения: в
// первом случае роутер считается доступным, а код ошибки возвращается вызывающему отдельно.
func commandFailure(res routeros.Result, err error) (string, bool) {
	var re *routeros.Error
	if err == nil || !res.Authenticated || res.Info.Version == "" || !errors.As(err, &re) {
		return "", false
	}
	return string(re.Code), true
}

func (s *Service) saveWith(ctx context.Context, id string, o domain.RouterCheckOutcome, cfg *domain.ConfigSave, rec domain.AuditRecord,
	detail string) (domain.Router, *domain.ConfigSnapshot, error) {
	rec.Result, rec.Detail = domain.ResultOK, detail
	if !o.OK {
		rec.Result = domain.ResultError
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return s.o.Store.SaveRouterConfig(sctx, id, o, cfg, s.o.Now(), rec)
}

// SnapshotConfig снимает конфигурацию роутера (`/export hide-sensitive`, вывод в stdout) и сохраняет версию с причиной
// reason. Тот же хеш нормализованного текста, что у последней версии, — новая версия не создаётся (Changed=false).
// Защиты те же, что у сбора. Без ключа шифрования — ErrSecretsDisabled до подключения.
func (s *Service) SnapshotConfig(ctx context.Context, who Who, id, reason string) (ConfigOutcome, error) {
	if !domain.ValidConfigReason(reason) {
		return ConfigOutcome{}, fmt.Errorf("причина снимка: %q не поддерживается", reason)
	}
	p, done, err := s.session(ctx, who, id, domain.ActionRouterConfigSnapshot)
	if err != nil {
		return ConfigOutcome{}, err
	}
	res, cerr := s.o.Tools.Export(ctx, p.target())
	done()

	var out ConfigOutcome
	code, cmdFail := commandFailure(res.Result, cerr)
	outc := outcome(res.Result, cerr)
	if cmdFail {
		outc = outcome(res.Result, nil)
		out.ErrorCode = code
	}
	var save *domain.ConfigSave
	detail := "failed"
	switch {
	case cerr == nil:
		save = &domain.ConfigSave{Reason: reason, Content: res.Text, ROSVersion: res.Info.Version, Keep: s.keep()}
		detail = "ok"
	case cmdFail:
		detail = "failed; " + code
	case outc.ErrorCode != "":
		detail = "failed; " + outc.ErrorCode
	}
	router, snap, err := s.saveWith(ctx, id, outc, save, p.rec, detail)
	if err != nil {
		return ConfigOutcome{}, err
	}
	if snap != nil {
		out.Snapshot, out.Changed = snap, !snap.PreviousSameHit
		if out.Changed {
			s.o.Metrics.Inc(metricActions, "config_snapshot", "changed")
		} else {
			s.o.Metrics.Inc(metricActions, "config_snapshot", "unchanged")
		}
	} else {
		label := out.ErrorCode
		if label == "" {
			label = outc.ErrorCode
		}
		s.o.Metrics.Inc(metricActions, "config_snapshot", label)
	}
	out.Router = router
	s.o.Logger.InfoContext(ctx, "снимок конфигурации роутера", "router_id", id, "changed", out.Changed, "error_code", out.ErrorCode)
	return s.sessionErr(out, outc, cerr, cmdFail)
}

// sessionErr: таймаут подключения — *TimeoutError (итог записан), остальное — результат без ошибки вызова.
func (s *Service) sessionErr(out ConfigOutcome, outc domain.RouterCheckOutcome, cerr error, cmdFail bool) (ConfigOutcome, error) {
	if cerr != nil && !cmdFail && outc.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}

func (s *Service) keep() int {
	if s.o.ConfigKeep > 0 {
		return s.o.ConfigKeep
	}
	return domain.DefaultConfigKeep
}

// ViewLog читает журнал роутера по запросу: `/log print` (с фильтром по теме). Строки возвращаются вызывающему и нигде
// не сохраняются: ни в базе, ни в журнале сервиса, ни в аудите (там — только число строк).
func (s *Service) ViewLog(ctx context.Context, who Who, id string, req domain.LogRequest) (LogOutcome, error) {
	p, done, err := s.session(ctx, who, id, domain.ActionRouterLogView)
	if err != nil {
		return LogOutcome{}, err
	}
	res, cerr := s.o.Tools.Log(ctx, p.target(), req)
	done()

	var out LogOutcome
	code, cmdFail := commandFailure(res.Result, cerr)
	outc := outcome(res.Result, cerr)
	detail := fmt.Sprintf("ok; lines=%d", len(res.Lines))
	switch {
	case cmdFail:
		outc, out.ErrorCode = outcome(res.Result, nil), code
		detail = "failed; " + code
	case cerr != nil:
		detail = "failed; " + outc.ErrorCode
	default:
		out.Lines = res.Lines
	}
	router, _, err := s.saveWith(ctx, id, outc, nil, p.rec, detail)
	if err != nil {
		return LogOutcome{}, err
	}
	out.Router = router
	label := "ok"
	if out.ErrorCode != "" {
		label = out.ErrorCode
	} else if cerr != nil {
		label = outc.ErrorCode
	}
	s.o.Metrics.Inc(metricActions, "log_view", label)
	s.o.Logger.InfoContext(ctx, "просмотр журнала роутера", "router_id", id, "lines", len(out.Lines))
	if cerr != nil && !cmdFail && outc.ErrorCode == domain.RouterErrTimeout {
		return out, &TimeoutError{Err: cerr}
	}
	return out, nil
}
