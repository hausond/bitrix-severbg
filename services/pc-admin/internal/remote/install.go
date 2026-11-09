package remote

import (
	"context"
	"errors"
	"fmt"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

// AuditedError — отказ действия, запись о котором в аудит уже сделана сервисом
// (вызывающему повторно писать отказ в аудит не нужно).
type AuditedError struct{ Err error }

func (e *AuditedError) Error() string { return e.Err.Error() }

// Unwrap возвращает исходную ошибку.
func (e *AuditedError) Unwrap() error { return e.Err }

// OutcomeUnknownError — команда записи отправлена на машину, но ответа нет (обрыв,
// таймаут): исход неизвестен, повторять вслепую нельзя (стандарт §4.3).
type OutcomeUnknownError struct{ Err error }

func (e *OutcomeUnknownError) Error() string {
	return "исход записи на машине неизвестен"
}

// Unwrap возвращает причину обрыва.
func (e *OutcomeUnknownError) Unwrap() error { return e.Err }

// VerifyError — ключ записан на машину, но проверочный вход по ключу не удался:
// флаг ssh_key_installed не ставится, повтор безопасен (скрипт идемпотентен).
type VerifyError struct{ Err error }

func (e *VerifyError) Error() string {
	return "ключ записан, но проверочный вход по ключу не удался"
}

// Unwrap возвращает причину отказа входа.
func (e *VerifyError) Unwrap() error { return e.Err }

// ScriptError — скрипт установки ключа завершился ошибкой (исход известен: не выполнен).
type ScriptError struct{ Err error }

func (e *ScriptError) Error() string {
	return "скрипт установки ключа завершился с ошибкой"
}

// Unwrap возвращает исходную ошибку.
func (e *ScriptError) Unwrap() error { return e.Err }

// InstallKey кладёт публичный ключ сервиса на машину (команда записи
// install_service_key) и включает вход по ключу.
//
// Порядок: защита (режим all и машина без read_only) → запись «начато» в аудит →
// запуск скрипта (вход обычным способом машины) → проверочный вход уже по ключу →
// только после успеха ssh_key_installed = 1 → запись результата в аудит.
// Все ошибки возвращаются как *AuditedError: в аудите они уже есть.
func (s *Service) InstallKey(ctx context.Context, who Who, m domain.Machine) (domain.Machine, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		s.auditResult(ctx, who, m.ID, domain.ResultDenied, "запрещено защитой")
		return domain.Machine{}, &AuditedError{Err: err}
	}
	if s.o.PublicKey == "" {
		s.auditResult(ctx, who, m.ID, domain.ResultError, "служебный ключ сервиса не настроен")
		return domain.Machine{}, &AuditedError{Err: ErrKeyNotConfigured}
	}
	auth, pw, ok := s.authFor(m)
	if !ok {
		s.auditResult(ctx, who, m.ID, domain.ResultError, "SSH не настроен")
		return domain.Machine{}, &AuditedError{Err: ErrNotConfigured}
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.Machine{}, err
	}
	defer unlock()
	inv, err := catalog.InstallServiceKey.Invoke(map[string]string{catalog.ParamPublicKey: s.o.PublicKey})
	if err != nil {
		// Ключ сервиса проверен при старте: сюда попадает только поломка каталога.
		s.auditResult(ctx, who, m.ID, domain.ResultError, "параметры команды не прошли проверку")
		return domain.Machine{}, &AuditedError{Err: fmt.Errorf("установка ключа: %w", err)}
	}
	s.auditResult(ctx, who, m.ID, domain.ResultOK, "начато")

	start := s.o.Now()
	res, err := s.o.Transport.Run(ctx, target(m, auth, pw, m.SSHHostKeySHA256), inv.Command.Script, inv.Params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(inv.Command.Name, code, start)
		return domain.Machine{}, &AuditedError{Err: s.installFailure(ctx, who, m.ID, err, code)}
	}
	s.observe(inv.Command.Name, "", start)

	hostKey := m.SSHHostKeySHA256
	if hostKey == "" {
		hostKey = res.HostKeySHA256
	}
	if err := s.verifyAndMark(ctx, who, m, hostKey); err != nil {
		return domain.Machine{}, &AuditedError{Err: err}
	}
	updated, err := s.o.Store.GetMachine(ctx, m.ID)
	if err != nil {
		return domain.Machine{}, &AuditedError{Err: err}
	}
	return updated, nil
}

// installFailure выбирает ошибку по тому, что известно о записи. Команда отправлена,
// но ответа нет (обрыв, таймаут, чрезмерный вывод) — исход неизвестен. Скрипт
// вернул ошибку — известно, что запись не завершена. До отправки (нет соединения,
// отказ входа, чужой отпечаток) — запись точно не выполнена.
func (s *Service) installFailure(ctx context.Context, who Who, machineID string, err error, code string) error {
	var se *sshx.Error
	if errors.As(err, &se) && se.Sent && se.Code != sshx.CodeScriptFailed {
		s.auditResult(ctx, who, machineID, domain.ResultError, "исход неизвестен: "+code)
		return &OutcomeUnknownError{Err: err}
	}
	s.auditResult(ctx, who, machineID, domain.ResultError, code)
	if errors.As(err, &se) && se.Code == sshx.CodeScriptFailed {
		return &ScriptError{Err: err}
	}
	return err
}

// verifyAndMark входит на машину по ключу; при успехе обновляет снимок состояния,
// ставит ssh_key_installed и пишет результат в аудит (в одной транзакции с флагом).
func (s *Service) verifyAndMark(ctx context.Context, who Who, m domain.Machine, hostKey string) error {
	start := s.o.Now()
	if !s.o.Transport.CanAuth(sshx.AuthKey, "") {
		s.auditResult(ctx, who, m.ID, domain.ResultError, "проверочный вход невозможен: ключ не загружен")
		return &VerifyError{Err: &sshx.Error{Code: sshx.CodeNotConfigured}}
	}
	res, err := s.o.Transport.Run(ctx, target(m, sshx.AuthKey, "", hostKey), catalog.SystemStatus.Script, nil)
	if err != nil {
		code := codeOf(err)
		s.observe(catalog.SystemStatus.Name, code, start)
		reason := code
		if code == string(sshx.CodeScriptFailed) {
			if msg := sshx.ScriptMessage(res.Stderr); msg != "" {
				reason += " (" + msg + ")"
			}
		}
		s.auditResult(ctx, who, m.ID, domain.ResultError, "ключ записан, проверочный вход по ключу не удался: "+reason)
		return &VerifyError{Err: err}
	}
	s.observe(catalog.SystemStatus.Name, "", start)
	if sys, perr := domain.ParseSystemStatus(res.Stdout); perr == nil {
		// Проверочный вход заодно обновляет снимок; сбой сохранения установку не отменяет.
		st := domain.MachineStatus{MachineID: m.ID, CollectedAt: s.o.Now().UTC(), Online: true, System: &sys}
		if err := s.o.Store.SaveStatus(ctx, st); err != nil {
			s.o.Logger.WarnContext(ctx, "снимок после установки ключа не сохранён", "machine_id", m.ID, "err", err.Error())
		}
	}
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: domain.ActionInstallKey, MachineID: m.ID,
		Result: domain.ResultOK, Detail: "ключ установлен, вход по ключу проверен", RequestID: who.RequestID}
	if err := s.o.Store.MarkKeyInstalled(context.WithoutCancel(ctx), m.ID, s.o.Now(), rec); err != nil {
		return err
	}
	s.o.Logger.InfoContext(ctx, "служебный ключ установлен", "machine_id", m.ID, "actor", who.Actor,
		"request_id", who.RequestID)
	return nil
}

// auditResult пишет запись об установке ключа.
func (s *Service) auditResult(ctx context.Context, who Who, machineID, result, detail string) {
	rec := domain.AuditRecord{Actor: who.Actor, Caller: who.Caller, Action: domain.ActionInstallKey, MachineID: machineID,
		Result: result, Detail: detail, RequestID: who.RequestID}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, s.o.Now()); err != nil {
		s.o.Logger.ErrorContext(ctx, "запись об установке ключа не попала в аудит", "machine_id", machineID,
			"err", err.Error())
	}
}

// AutoInstall в фоне кладёт служебный ключ на только что добавленные машины (вручную или импортом).
// Выключено настройкой — ничего не делает. Машины с read_only пропускаются. Каждая установка идёт
// тем же путём, что и ручная (InstallKey): защита, аудит «начато» и результата, проверочный вход
// по ключу, флаг ssh_key_installed только после успеха. Неудача (нет связи, пароль не подошёл) не
// отменяет добавление машины: она остаётся входящей по паролю, причина — в аудите, повтор — вручную.
func (s *Service) AutoInstall(who Who, machines []domain.Machine) {
	if !s.o.AutoInstall {
		return
	}
	for _, m := range machines {
		if m.ReadOnly {
			s.o.Logger.InfoContext(s.bg, "автоустановка ключа пропущена: машина read_only", "machine_id", m.ID,
				"request_id", who.RequestID)
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.autoInstallOne(who, m)
		}()
	}
}

func (s *Service) autoInstallOne(who Who, m domain.Machine) {
	s.auditResult(s.bg, who, m.ID, domain.ResultOK, "автоматически при добавлении машины")
	_, err := s.InstallKey(s.bg, who, m)
	if err != nil {
		s.o.Logger.WarnContext(s.bg, "автоустановка ключа не удалась", "machine_id", m.ID, "error_code", installErrorCode(err),
			"request_id", who.RequestID)
		return
	}
	s.o.Logger.InfoContext(s.bg, "автоустановка ключа выполнена", "machine_id", m.ID, "request_id", who.RequestID)
}

// installErrorCode — короткий код причины отказа установки для журнала (без текстов ошибок).
func installErrorCode(err error) string {
	var (
		unknown *OutcomeUnknownError
		verify  *VerifyError
		script  *ScriptError
		guard   *domain.GuardError
	)
	switch {
	case errors.As(err, &unknown):
		return "outcome_unknown"
	case errors.As(err, &verify):
		return "verify_failed"
	case errors.As(err, &script):
		return "script_failed"
	case errors.As(err, &guard):
		return "forbidden_by_guard"
	}
	return codeOf(err)
}
