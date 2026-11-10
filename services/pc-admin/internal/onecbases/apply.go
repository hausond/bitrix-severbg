package onecbases

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// codeOutcomeUnknown — в состоянии прописывания: команда отправлена, исход неизвестен; пока не выполнена проверка
// (Verify), повторное применение запрещено (стандарт §4.3).
const codeOutcomeUnknown = "outcome_unknown"

// FailedError — скрипт на машине вернул отказ после проверки: на ПК могли остаться частичные изменения, состояние
// failed. Code — код причины (content_mismatch, write_failed, invalid_params).
type FailedError struct{ Code string }

func (e *FailedError) Error() string {
	return "базы 1С: команда на машине не удалась: " + e.Code
}

// Outcome — итог применения или отката.
type Outcome struct {
	Verified        bool
	Bases           int
	ListChanged     bool
	CfgChanged      int
	RestartRequired bool
	Warnings        []Warning
	// Unchanged — на ПК уже было записано то же самое.
	Unchanged bool
}

// refused записывает отказ (условие не выполнено, на ПК ничего не менялось) в аудит и возвращает ошибку с кодом.
func (s *Service) refused(ctx context.Context, who remote.Who, machineID, action, code string) error {
	s.audit(ctx, who, machineID, action, domain.ResultError, "не начато: "+code)
	return &domain.BasesRefusedError{Code: code}
}

func (s *Service) save(ctx context.Context, d domain.BasesDeploy) {
	if err := s.o.Store.SaveBasesDeploy(context.WithoutCancel(ctx), d); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.o.Logger.ErrorContext(ctx, "состояние прописывания баз 1С не сохранено", "machine_id", d.MachineID, "err", err.Error())
	}
}

// preconditions проверяет условия применения; пусто — можно. Порядок: машина занята, неизвестный исход, офлайн,
// серверная ОС, платформа не актуальна, нечего применять.
func (s *Service) preconditions(info Info, m domain.Machine, fam domain.OSFamily) string {
	switch {
	case info.Deploy.ErrorCode == codeOutcomeUnknown:
		return domain.UpdErrUnknownUnresolved
	case m.Online != nil && !*m.Online:
		return domain.UpdErrMachineOffline
	case fam == domain.OSServer && !s.o.AllowServerOS:
		return domain.UpdErrServerOS
	case info.PlatformStatus != domain.OneCCurrent && info.PlatformStatus != domain.OneCAhead:
		return domain.BasesErrPlatformNotCurrent
	case len(domain.EnabledBases(info.Assigned)) == 0:
		return domain.BasesErrNoAssignments
	}
	return ""
}

func (s *Service) params(items []domain.OneCBaseCatalogItem) (map[string]any, error) {
	content, err := domain.RenderBasesList(items)
	if err != nil {
		return nil, err
	}
	return map[string]any{"list_path": s.o.ListPath, "bases": domain.BasesParams(items), "expected_sha256": domain.FileSHA256(content)}, nil
}

// Apply прописывает на машине общий список назначенных баз. auto — вызов после установки платформы (в аудите пометка).
// Ошибки: *domain.GuardError (запись запрещена), *domain.BasesRefusedError (условие не выполнено, на ПК ничего не
// менялось), remote.ErrNotConfigured, *remote.RunError, *remote.OutcomeUnknownError (обрыв после отправки: слепой повтор
// запрещён, сначала Verify), *FailedError (скрипт отказал после проверки).
func (s *Service) Apply(ctx context.Context, who remote.Who, m domain.Machine, auto bool) (Outcome, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultDenied, "запрещено защитой")
		return Outcome{}, err
	}
	if !s.begin(m.ID) {
		return Outcome{}, s.refused(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.BasesErrBulkRunning)
	}
	defer s.end(m.ID)
	info, err := s.Info(ctx, m)
	if err != nil {
		return Outcome{}, err
	}
	fam, err := s.osFamily(ctx, m.ID)
	if err != nil {
		return Outcome{}, err
	}
	if code := s.preconditions(info, m, fam); code != "" {
		return Outcome{}, s.refused(ctx, who, m.ID, domain.ActionOneCBasesApply, code)
	}
	items := domain.EnabledBases(info.Assigned)
	params, err := s.params(items)
	if err != nil {
		return Outcome{}, err
	}
	warnings, err := s.warnings(ctx, m.ID, info.Assigned)
	if err != nil {
		return Outcome{}, err
	}
	mode := ""
	if auto {
		mode = " (автоматически после установки)"
	}
	s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultOK, "применение начато, баз "+strconv.Itoa(len(items))+mode)
	started := s.o.Now().UTC()
	res, err := s.o.Remote.OnecBasesApply(ctx, m, params)
	now := s.o.Now().UTC()
	d := domain.BasesDeploy{MachineID: m.ID, State: info.Deploy.State, AppliedAt: info.Deploy.AppliedAt,
		AppliedSetHash: info.Deploy.AppliedSetHash, LastAttemptAt: &started, Verified: info.Deploy.Verified}
	var unknown *remote.OutcomeUnknownError
	switch {
	case errors.As(err, &unknown):
		d.State, d.ErrorCode = domain.DeployFailed, codeOutcomeUnknown
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultError, "исход неизвестен: сначала проверьте машину"+mode)
		return Outcome{}, err
	case err != nil:
		var run *remote.RunError
		code := "unreachable"
		if errors.As(err, &run) && run.Code != "" {
			code = run.Code
		}
		d.State, d.ErrorCode = domain.DeployFailed, code
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultError, "команда не выполнена: "+code+mode)
		return Outcome{}, err
	}
	switch res.Status {
	case "ok":
		if !res.Verified {
			d.State, d.ErrorCode = domain.DeployFailed, domain.BasesErrWriteFailed
			s.save(ctx, d)
			s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultError, "самопроверка не прошла"+mode)
			return Outcome{}, &FailedError{Code: domain.BasesErrWriteFailed}
		}
		d.State, d.AppliedAt, d.AppliedSetHash, d.ErrorCode, d.Verified = domain.DeployApplied, &now, info.DesiredHash, "", true
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultOK, "применено, баз "+strconv.Itoa(len(items))+
			", список изменён "+strconv.FormatBool(res.ListChanged)+", cfg изменено "+strconv.Itoa(res.CfgChanged)+mode)
		warnings = append(warnings, Warning{Code: domain.WarnRestartRequired})
		return Outcome{Verified: true, Bases: len(items), ListChanged: res.ListChanged, CfgChanged: res.CfgChanged,
			RestartRequired: true, Warnings: warnings, Unchanged: !res.ListChanged && res.CfgChanged == 0}, nil
	case domain.BasesErrCommonConflict, domain.BasesErrNoPlatform, domain.BasesErrCfgUnsupported:
		d.State, d.ErrorCode = domain.DeployBlocked, res.Status
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultError, "применение невозможно: "+res.Status+mode)
		return Outcome{}, &domain.BasesRefusedError{Code: res.Status}
	}
	code := res.Status
	if code != domain.BasesErrContentMismatch && code != domain.BasesErrInvalidParams {
		code = domain.BasesErrWriteFailed
	}
	d.State, d.ErrorCode = domain.DeployFailed, code
	s.save(ctx, d)
	s.audit(ctx, who, m.ID, domain.ActionOneCBasesApply, domain.ResultError, "применение не удалось: "+code+mode)
	return Outcome{}, &FailedError{Code: code}
}

// Remove — откат на машине: убирает наш общий список и наш путь из CommonInfoBases (чужое и личные списки не трогает).
// Назначения в базе сервиса не меняются. Условия: защита записи; платформы нет — no_platform.
func (s *Service) Remove(ctx context.Context, who remote.Who, m domain.Machine) (Outcome, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultDenied, "запрещено защитой")
		return Outcome{}, err
	}
	if !s.begin(m.ID) {
		return Outcome{}, s.refused(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.BasesErrBulkRunning)
	}
	defer s.end(m.ID)
	if m.Online != nil && !*m.Online {
		return Outcome{}, s.refused(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.UpdErrMachineOffline)
	}
	deploy, err := s.o.Store.GetBasesDeploy(ctx, m.ID)
	if err != nil {
		return Outcome{}, err
	}
	s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultOK, "откат начат")
	started := s.o.Now().UTC()
	res, err := s.o.Remote.OnecBasesRemove(ctx, m, map[string]any{"list_path": s.o.ListPath})
	d := deploy
	d.LastAttemptAt = &started
	var unknown *remote.OutcomeUnknownError
	switch {
	case errors.As(err, &unknown):
		d.State, d.ErrorCode = domain.DeployFailed, codeOutcomeUnknown
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultError, "исход неизвестен: сначала проверьте машину")
		return Outcome{}, err
	case err != nil:
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultError, "команда не выполнена")
		return Outcome{}, err
	}
	switch res.Status {
	case "ok", domain.BasesErrNotApplied:
		if !res.Verified {
			d.State, d.ErrorCode = domain.DeployFailed, domain.BasesErrWriteFailed
			s.save(ctx, d)
			s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultError, "самопроверка не прошла")
			return Outcome{}, &FailedError{Code: domain.BasesErrWriteFailed}
		}
		d.State, d.AppliedAt, d.AppliedSetHash, d.ErrorCode, d.Verified = domain.DeployNever, nil, "", "", false
		s.save(ctx, d)
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultOK, "откат выполнен, cfg изменено "+strconv.Itoa(res.CfgChanged))
		return Outcome{Verified: true, ListChanged: res.ListChanged, CfgChanged: res.CfgChanged, RestartRequired: res.ListChanged || res.CfgChanged > 0,
			Unchanged: res.Status == domain.BasesErrNotApplied}, nil
	case domain.BasesErrNoPlatform, domain.BasesErrCfgUnsupported:
		s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultError, "откат невозможен: "+res.Status)
		return Outcome{}, &domain.BasesRefusedError{Code: res.Status}
	}
	d.State, d.ErrorCode = domain.DeployFailed, domain.BasesErrWriteFailed
	s.save(ctx, d)
	s.audit(ctx, who, m.ID, domain.ActionOneCBasesRemove, domain.ResultError, "откат не удался")
	return Outcome{}, &FailedError{Code: domain.BasesErrWriteFailed}
}

// VerifyOutcome — итог проверки на ПК.
type VerifyOutcome struct {
	Result remote.VerifyResult
	// Match — файл списка и параметр на ПК совпадают с применённым набором; nil — сравнить нельзя (набор менялся после
	// применения, применения не было или машина не ответила).
	Match *bool
	State string
}

func containsPath(values []string, path string) bool {
	for _, v := range values {
		for _, p := range strings.Split(v, ";") {
			if strings.EqualFold(strings.Trim(strings.TrimSpace(p), `"`), path) {
				return true
			}
		}
	}
	return false
}

// Verify читает факты с ПК (чтение) и сверяет их с последним применённым набором; расхождение переводит состояние в
// drift, а проверка после неизвестного исхода снимает запрет на повторное применение.
func (s *Service) Verify(ctx context.Context, who remote.Who, m domain.Machine) (VerifyOutcome, error) {
	res, err := s.o.Remote.VerifyOneCBases(ctx, who, m)
	if err != nil {
		return VerifyOutcome{}, err
	}
	out := VerifyOutcome{Result: res}
	info, err := s.Info(ctx, m)
	if err != nil {
		return out, err
	}
	out.State = info.State
	if res.Code != "" {
		return out, nil
	}
	items := domain.EnabledBases(info.Assigned)
	listOK, cfgOK, anyOurs := false, false, res.Facts.List.Exists
	if len(items) > 0 {
		if content, rerr := domain.RenderBasesList(items); rerr == nil {
			listOK = res.Facts.List.Exists && res.Facts.List.SHA256 == domain.FileSHA256(content)
		}
	}
	confs, ok := 0, 0
	for _, c := range res.Facts.Confs {
		// Окно запуска читает общий файл из C:\ProgramData\1C\1CEStart (arch=common); conf платформы — прежнее место.
		if c.Arch != "common" || !c.ConfExists {
			continue
		}
		confs++
		if containsPath(c.CommonInfoBases, s.o.ListPath) {
			ok++
			anyOurs = true
		}
	}
	cfgOK = confs > 0 && ok == confs
	match := listOK && cfgOK
	d := info.Deploy
	now := s.o.Now().UTC()
	switch {
	case d.ErrorCode == codeOutcomeUnknown:
		// Проверка после неизвестного исхода: решается по фактам на ПК.
		switch {
		case match:
			d.State, d.AppliedAt, d.AppliedSetHash, d.ErrorCode, d.Verified = domain.DeployApplied, &now, info.DesiredHash, "", true
		case !anyOurs:
			d.State, d.AppliedAt, d.AppliedSetHash, d.ErrorCode, d.Verified = domain.DeployNever, nil, "", "", false
		default:
			d.State, d.ErrorCode = domain.DeployFailed, "partial"
		}
		s.save(ctx, d)
		out.State = domain.EffectiveDeployState(d, info.DesiredHash)
		out.Match = &match
	case d.State == domain.DeployApplied || d.State == domain.DeployDrift:
		if d.AppliedSetHash == info.DesiredHash && info.DesiredHash != "" {
			out.Match = &match
			if match {
				d.State, d.Verified, d.ErrorCode = domain.DeployApplied, true, ""
			} else {
				d.State, d.Verified = domain.DeployDrift, false
			}
			s.save(ctx, d)
			out.State = domain.EffectiveDeployState(d, info.DesiredHash)
		}
	}
	return out, nil
}

// ApplyBulk применяет базы на нескольких машинах в фоне и возвращает, сколько машин принято. Пока предыдущее массовое
// применение идёт — domain.ErrBasesBulkRunning. Параллельность — Options.Concurrency, на машину — один сеанс. Условия,
// не выполненные на машине, записываются в её состояние (blocked с кодом); итоги — в состояниях и аудите машин.
func (s *Service) ApplyBulk(who remote.Who, machines []domain.Machine) (int, error) {
	if len(machines) == 0 {
		return 0, nil
	}
	if !s.bulk.CompareAndSwap(false, true) {
		return 0, domain.ErrBasesBulkRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.bulk.Store(false)
		s.applyAll(who, machines)
	}()
	return len(machines), nil
}

func (s *Service) applyAll(who remote.Who, machines []domain.Machine) {
	started := s.o.Now()
	sem := make(chan struct{}, s.o.Concurrency)
	var (
		wg         sync.WaitGroup
		okN, failN atomic.Int64
	)
	for _, m := range machines {
		select {
		case sem <- struct{}{}:
		case <-s.bg.Done():
			return
		}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			_, err := s.Apply(s.bg, who, m, false)
			if err != nil {
				failN.Add(1)
				var refused *domain.BasesRefusedError
				if errors.As(err, &refused) && refused.Code != domain.BasesErrBulkRunning {
					s.markBlocked(m, refused.Code)
				}
				return
			}
			okN.Add(1)
		}()
	}
	wg.Wait()
	s.o.Logger.InfoContext(s.bg, "массовое применение баз 1С завершено", "machines", len(machines), "ok", okN.Load(), "failed", failN.Load(),
		"duration_ms", s.o.Now().Sub(started).Milliseconds(), "request_id", who.RequestID)
}

// markBlocked записывает в состояние машины причину, по которой применение не начато (на ПК ничего не менялось).
func (s *Service) markBlocked(m domain.Machine, code string) {
	d, err := s.o.Store.GetBasesDeploy(s.bg, m.ID)
	if err != nil {
		return
	}
	now := s.o.Now().UTC()
	d.State, d.ErrorCode, d.LastAttemptAt = domain.DeployBlocked, code, &now
	s.save(s.bg, d)
}

// AfterInstall вызывается после успешной установки или обновления платформы (с проверенной версией): если у машины есть
// назначенные базы, они прописываются автоматически тем же применением. Ошибка применения результат установки не
// меняет: она видна в состоянии прописывания и в аудите. Без назначенных баз ничего не делается.
func (s *Service) AfterInstall(ctx context.Context, who remote.Who, machineID string) {
	assigned, err := s.o.Store.ListMachineAssignedBases(ctx, machineID)
	if err != nil || len(domain.EnabledBases(assigned)) == 0 {
		return
	}
	m, err := s.o.Store.GetMachine(ctx, machineID)
	if err != nil {
		return
	}
	if _, err := s.Apply(ctx, who, m, true); err != nil {
		var refused *domain.BasesRefusedError
		if errors.As(err, &refused) && refused.Code != domain.BasesErrBulkRunning {
			s.markBlocked(m, refused.Code)
		}
		s.o.Logger.WarnContext(ctx, "базы 1С после установки не прописаны", "machine_id", machineID, "request_id", who.RequestID)
	}
}
