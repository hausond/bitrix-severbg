package remote

import (
	"context"
	"errors"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

// Обновление платформы 1С на машине (шаг 10.16b): SSH-вызовы команд onec_*. Порядок задач, аудит начала и итога,
// ожидание установки и сверка живут в пакете onecupdate; здесь — защита, вход, запуск скрипта и разбор ответа.

// RunError — команда не дала ответа: причина — код SSH-запуска (недоступна, вход не принят, срок вышел) или
// script_failed (скрипт на машине завершился ошибкой). Для команд записи — только когда команда не отправлена или
// скрипт сам отказал; обрыв после отправки — OutcomeUnknownError.
type RunError struct {
	// Code — короткий код причины.
	Code string
	// ScriptMsg — сообщение исключения скрипта (для диагностики; не вывод и не значения параметров).
	ScriptMsg string
}

func (e *RunError) Error() string { return "команда не выполнена: " + e.Code }

// OnecPreflight читает факты о машине перед обновлением платформы 1С (команда onec_preflight, чтение). Режимом записи
// и read_only не ограничена, в аудит не пишется (это просмотр). Для установки с нуля (kind=install) скрипт дополнительно
// ищет платформу 1С на самом ПК (только наличие каталогов 1cv8 и записей реестра).
func (s *Service) OnecPreflight(ctx context.Context, m domain.Machine, kind domain.JobKind) (domain.PreflightFacts, error) {
	var params any
	if kind == domain.KindInstall {
		params = map[string]any{"kind": string(domain.KindInstall)}
	}
	res, err := s.runOnecRead(ctx, m, catalog.OnecPreflight, params)
	if err != nil {
		return domain.PreflightFacts{}, err
	}
	facts, perr := domain.ParsePreflightFacts(res.Stdout)
	if perr != nil {
		return domain.PreflightFacts{}, &RunError{Code: domain.StatusErrBadOutput}
	}
	return facts, nil
}

// OnecJobStatus читает состояние задачи установки на машине (команда onec_job_status, чтение).
func (s *Service) OnecJobStatus(ctx context.Context, m domain.Machine, jobID, stagingDir string) (domain.RemoteJobStatus, error) {
	params, err := catalog.JobStatusParams(jobID, stagingDir)
	if err != nil {
		return domain.RemoteJobStatus{}, err
	}
	res, err := s.runOnecRead(ctx, m, catalog.OnecJobStatus, params)
	if err != nil {
		return domain.RemoteJobStatus{}, err
	}
	st, perr := domain.ParseRemoteJobStatus(res.Stdout)
	if perr != nil {
		return domain.RemoteJobStatus{}, &RunError{Code: domain.StatusErrBadOutput}
	}
	return st, nil
}

func (s *Service) runOnecRead(ctx context.Context, m domain.Machine, cmd catalog.Command, params any) (sshx.Result, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return sshx.Result{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return sshx.Result{}, err
	}
	defer unlock()
	start := s.o.Now()
	res, err := s.o.Transport.Run(cmd.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), cmd.Script, params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(cmd.Name, code, start)
		if code == string(sshx.CodeCanceled) {
			return sshx.Result{}, context.Cause(ctx)
		}
		return sshx.Result{}, &RunError{Code: code, ScriptMsg: scriptMessage(code, res)}
	}
	s.observe(cmd.Name, "", start)
	return res, nil
}

// OnecStage копирует дистрибутив на машину и сверяет хэши (команда onec_stage, запись). Срок — timeout. Ошибки:
// *domain.GuardError (запись запрещена), ErrNotConfigured, *RunError (команда не отправлена или скрипт отказал),
// *OutcomeUnknownError (обрыв после отправки; повтор безопасен — скрипт пропускает уже скопированные файлы).
func (s *Service) OnecStage(ctx context.Context, m domain.Machine, params map[string]any, timeout time.Duration) (domain.CommandResult, error) {
	return s.runOnecWrite(ctx, m, catalog.OnecStage, params, timeout, secretsOf(params))
}

// OnecInstallStart записывает каталог задачи и запускает установку отдельным процессом (команда onec_install_start,
// запись). Скрипт идемпотентен по идентификатору задачи (already_started), поэтому после обрыва исход выясняется
// чтением onec_job_status.
func (s *Service) OnecInstallStart(ctx context.Context, m domain.Machine, params map[string]any) (domain.CommandResult, error) {
	return s.runOnecWrite(ctx, m, catalog.OnecInstallStart, params, catalog.OnecInstallStart.Timeout, nil)
}

// OnecCleanup удаляет каталог подготовки и файлы задачи (команда onec_cleanup, запись).
func (s *Service) OnecCleanup(ctx context.Context, m domain.Machine, params map[string]any) (domain.CommandResult, error) {
	return s.runOnecWrite(ctx, m, catalog.OnecCleanup, params, catalog.OnecCleanup.Timeout, nil)
}

// secretsOf возвращает значения параметров, которые нельзя показывать (пароль обменки).
func secretsOf(params map[string]any) []string {
	if pw, _ := params["password"].(string); pw != "" {
		return []string{pw}
	}
	return nil
}

func (s *Service) runOnecWrite(ctx context.Context, m domain.Machine, cmd catalog.Command, params map[string]any, timeout time.Duration, secrets []string) (domain.CommandResult, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		return domain.CommandResult{}, err
	}
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.CommandResult{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.CommandResult{}, err
	}
	defer unlock()
	start := s.o.Now()
	runCtx := sshx.WithLimits(ctx, timeout, cmd.MaxOutput)
	res, err := s.o.Transport.Run(runCtx, target(m, auth, pw, m.SSHHostKeySHA256), cmd.Script, params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(cmd.Name, code, start)
		return domain.CommandResult{}, onecWriteFailure(ctx, err, code, mask(scriptMessage(code, res), secrets))
	}
	out, perr := domain.ParseCommandResult(res.Stdout)
	if perr != nil {
		// Скрипт завершился с кодом 0, но ответа нет: действие могло состояться.
		s.observe(cmd.Name, domain.StatusErrBadOutput, start)
		return domain.CommandResult{}, &OutcomeUnknownError{Err: perr}
	}
	s.observe(cmd.Name, "", start)
	return out, nil
}

// onecWriteFailure выбирает ошибку по тому, что известно об исходе (как writeFailure, но без аудита): команда
// отправлена, а ответа нет — исход неизвестен; скрипт сам завершился ошибкой или команда не дошла — известен.
func onecWriteFailure(ctx context.Context, err error, code, scriptMsg string) error {
	var se *sshx.Error
	if errors.As(err, &se) {
		switch {
		case se.Code == sshx.CodeCanceled:
			return context.Cause(ctx)
		case se.Sent && se.Code != sshx.CodeScriptFailed:
			return &OutcomeUnknownError{Err: err}
		}
	}
	return &RunError{Code: code, ScriptMsg: scriptMsg}
}

func scriptMessage(code string, res sshx.Result) string {
	if code != string(sshx.CodeScriptFailed) {
		return ""
	}
	return sshx.ScriptMessage(res.Stderr)
}

// mask стирает из текста значения секретов.
func mask(text string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			text = strings.ReplaceAll(text, sec, "***")
		}
	}
	return text
}
