package onecupdate

import (
	"context"
	"errors"
	"net"
	"path"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// codeScriptFailed — скрипт на машине завершился ошибкой (код SSH-запуска, см. sshx.CodeScriptFailed).
const codeScriptFailed = "script_failed"

// preflight — фаза проверки: свежие факты о машине перед копированием. Вернула false — задача уже завершена.
func (r *jobRun) preflight(ctx context.Context) bool {
	r.setPhase(ctx, domain.PhasePreflight)
	man, found, err := r.s.o.Store.GetManifest(ctx, r.job.Version)
	if err != nil || !found || !man.Ready() {
		if ctx.Err() == nil {
			r.fail(ctx, domain.UpdErrManifestNotReady)
		}
		return false
	}
	facts, err := r.s.o.Remote.OnecPreflight(ctx, r.m, r.job.Kind)
	if err != nil {
		r.readFailed(ctx, err)
		return false
	}
	checks := machineChecks(facts, domain.RequiredFreeBytes(man.Bytes), r.job.Mode == domain.ModeStageOnly, r.job.Kind)
	if c, bad := domain.FirstFailed(checks); bad {
		r.fail(ctx, c.Code)
		return false
	}
	return true
}

// readFailed завершает задачу по ошибке команды чтения: машина не ответила или нет способа войти.
func (r *jobRun) readFailed(ctx context.Context, err error) {
	var runErr *remote.RunError
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, remote.ErrNotConfigured):
		r.fail(ctx, domain.SoftwareErrNotConfigured)
	case errors.As(err, &runErr):
		r.s.o.Logger.WarnContext(ctx, "чтение состояния машины не удалось", "job_id", r.job.ID, "error_code", runErr.Code,
			"script_error", runErr.ScriptMsg)
		r.fail(ctx, domain.UpdErrMachineOffline)
	default:
		r.fail(ctx, domain.UpdErrMachineOffline)
	}
}

// distribution возвращает файлы манифеста и имя установщика.
func (r *jobRun) distribution(ctx context.Context) (files []domain.ManifestFile, msi string, ok bool) {
	files, err := r.s.o.Store.LoadManifestFiles(ctx, r.job.Version)
	if err == nil {
		msi, err = domain.FindInstaller(files)
	}
	if err != nil {
		if ctx.Err() == nil {
			r.fail(ctx, domain.UpdErrManifestNotReady)
		}
		return nil, "", false
	}
	return files, msi, true
}

// stage — фаза копирования дистрибутива с обменки на машину и проверки sha256 на ней.
func (r *jobRun) stage(ctx context.Context) bool {
	r.setPhase(ctx, domain.PhaseStage)
	files, _, ok := r.distribution(ctx)
	if !ok {
		return false
	}
	acc, err := r.shareAccess(ctx)
	if err != nil {
		r.fail(ctx, domain.UpdErrReferenceUnknown)
		return false
	}
	params, err := catalog.StageParams(acc, r.job.Version, r.s.o.Update.StagingDir, files)
	if err != nil {
		r.s.o.Logger.ErrorContext(ctx, "параметры копирования 1С не прошли проверку", "job_id", r.job.ID, "err", err.Error())
		r.fail(ctx, domain.UpdErrNotConfigured)
		return false
	}
	res, err := r.s.o.Remote.OnecStage(ctx, r.m, params, r.s.o.Update.StageTimeout)
	if err != nil {
		r.writeFailed(ctx, err, domain.UpdErrStageFailed)
		return false
	}
	return r.stageResult(ctx, res)
}

// stageResult разбирает ответ onec_stage.
func (r *jobRun) stageResult(ctx context.Context, res domain.CommandResult) bool {
	switch res.Status {
	case domain.CmdStaged:
		return true
	case domain.CmdSMBAuthFailed:
		// Один отказ останавливает всех: повторные неверные пароли блокируют учётную запись на файловом сервере.
		r.s.o.Share.ReportAuthFailure(ctx, r.job.ID)
		r.fail(ctx, domain.UpdErrSMBAuthFailed)
	case domain.CmdHashMismatch:
		r.fail(ctx, domain.UpdErrHashMismatch)
	case domain.CmdSMBCredConfl:
		r.fail(ctx, domain.UpdErrSMBCredentialsConflict)
	case domain.CmdSMBUnreach:
		r.fail(ctx, domain.UpdErrSMBUnreachable)
	case domain.CmdUnsupportedOS:
		r.fail(ctx, domain.UpdErrUnsupportedOS)
	case domain.CmdDiskSpace:
		r.fail(ctx, domain.UpdErrDiskSpace)
	default:
		r.fail(ctx, domain.UpdErrStageFailed)
	}
	return false
}

// writeFailed завершает задачу по ошибке команды записи. Копирование повторять безопасно (скрипт пропускает уже
// скопированные файлы), поэтому обрыв во время него — обычная неудача; для установки обрыв разбирает install.
func (r *jobRun) writeFailed(ctx context.Context, err error, scriptCode string) {
	var (
		guard  *domain.GuardError
		runErr *remote.RunError
	)
	switch {
	case ctx.Err() != nil:
	case errors.As(err, &guard):
		r.fail(ctx, domain.UpdErrWriteDenied)
	case errors.Is(err, remote.ErrNotConfigured):
		r.fail(ctx, domain.SoftwareErrNotConfigured)
	case errors.As(err, &runErr):
		r.s.o.Logger.WarnContext(ctx, "команда записи на машине не удалась", "job_id", r.job.ID, "error_code", runErr.Code,
			"script_error", runErr.ScriptMsg)
		if runErr.Code == codeScriptFailed {
			r.fail(ctx, scriptCode)
		} else {
			r.fail(ctx, domain.UpdErrMachineOffline)
		}
	default:
		r.fail(ctx, scriptCode)
	}
}

// shareAccess собирает учётные данные обменки для машины. Путь — каталог эталонной версии относительно ресурса.
func (r *jobRun) shareAccess(ctx context.Context) (catalog.ShareAccess, error) {
	ref, ok, err := r.s.o.Store.GetOneCReference(ctx)
	if err != nil || !ok || ref.Version != r.job.Version || ref.SourceKind != domain.OneCSourceDir {
		return catalog.ShareAccess{}, errors.New("эталон изменился")
	}
	return buildShareAccess(r.s.o.Share.Config(), ref.SourceRelPath)
}

// buildShareAccess переводит настройки обменки в параметры подключения машины. Подключение New-SmbMapping работает
// только с портом 445: другой порт — ошибка.
func buildShareAccess(c config.OneC, versionDir string) (catalog.ShareAccess, error) {
	host := c.ShareHost
	if h, port, err := net.SplitHostPort(host); err == nil {
		if port != "445" {
			return catalog.ShareAccess{}, errors.New("порт обменки: машина подключается только к 445")
		}
		host = h
	}
	rel := strings.Trim(path.Join(strings.ReplaceAll(c.SharePath, `\`, "/"), versionDir), "/")
	return catalog.ShareAccess{Host: host, Share: c.ShareName, Path: rel, User: c.User.Reveal(), Domain: c.Domain,
		Password: c.Password.Reveal()}, nil
}

// install — фаза установки. resumed — задачу подхватили после перезапуска сервиса: сначала читается, запущена ли
// установка на машине. Вернула false — задача уже завершена (или сервис останавливается).
func (r *jobRun) install(ctx context.Context, resumed bool) bool {
	if !resumed {
		r.setPhase(ctx, domain.PhaseInstall)
	}
	deadline := r.s.o.Now().Add(r.s.o.Update.InstallTimeout)
	if resumed && r.job.StartedAt != nil {
		deadline = r.job.StartedAt.Add(r.s.o.Update.StageTimeout + r.s.o.Update.InstallTimeout)
	}
	started := false
	if resumed {
		if st, err := r.s.o.Remote.OnecJobStatus(ctx, r.m, r.job.ID, r.s.o.Update.StagingDir); err == nil && st.Found {
			started = true
		}
	}
	if !started && (!r.recheckInstall(ctx) || !r.startInstall(ctx)) {
		return false
	}
	r.job.RemoteJobID = r.job.ID
	r.save(ctx, nil)
	return r.waitInstall(ctx, deadline)
}

// recheckInstall — перед установкой с нуля ещё раз проверяется, что платформы 1С на ПК нет и другая установка не идёт
// (с проверки в начале задачи прошло время копирования). Для обновления проверка не нужна.
func (r *jobRun) recheckInstall(ctx context.Context) bool {
	if r.job.Kind != domain.KindInstall {
		return true
	}
	facts, err := r.s.o.Remote.OnecPreflight(ctx, r.m, domain.KindInstall)
	if err != nil {
		r.readFailed(ctx, err)
		return false
	}
	for _, c := range facts.ChecksFor(domain.KindInstall, 0) {
		if !c.OK && (c.Code == domain.UpdErrAlreadyPresent || c.Code == domain.UpdErrInstallerBusy) {
			r.fail(ctx, c.Code)
			return false
		}
	}
	return true
}

// startInstall запускает установку на машине. Скрипт идемпотентен по идентификатору задачи (already_started), а после
// обрыва исход выясняется чтением состояния задачи на машине: нет её — установку запускали, но не запустили, одна
// повторная попытка; не вышло — неизвестный исход.
func (r *jobRun) startInstall(ctx context.Context) bool {
	_, msi, ok := r.distribution(ctx)
	if !ok {
		return false
	}
	params, err := catalog.InstallStartParams(r.job.ID, r.job.Version, r.s.o.Update.StagingDir, msi)
	if err != nil {
		r.fail(ctx, domain.UpdErrInstallNotStarted)
		return false
	}
	for attempt := 0; attempt < 2; attempt++ {
		res, err := r.s.o.Remote.OnecInstallStart(ctx, r.m, params)
		var unknown *remote.OutcomeUnknownError
		if errors.As(err, &unknown) {
			if st, serr := r.s.o.Remote.OnecJobStatus(ctx, r.m, r.job.ID, r.s.o.Update.StagingDir); serr == nil && st.Found {
				return true
			}
			continue
		}
		if err != nil {
			r.writeFailed(ctx, err, domain.UpdErrInstallNotStarted)
			return false
		}
		switch res.Status {
		case "started", "already_started":
			return true
		case domain.CmdBusy:
			r.fail(ctx, domain.UpdErrInstallerBusy)
		default:
			r.fail(ctx, domain.UpdErrInstallNotStarted)
		}
		return false
	}
	if ctx.Err() == nil {
		r.unknown(ctx, domain.UpdErrInstallInterrupt)
	}
	return false
}

// waitInstall опрашивает ход установки на машине до окончания или до предела ожидания. Недоступная машина — не
// отказ: опрос продолжается до предела, после него исход неизвестен.
func (r *jobRun) waitInstall(ctx context.Context, deadline time.Time) bool {
	for {
		st, err := r.s.o.Remote.OnecJobStatus(ctx, r.m, r.job.ID, r.s.o.Update.StagingDir)
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			if done, ok := r.installState(ctx, st); done {
				return ok
			}
		}
		if !r.s.o.Now().Before(deadline) {
			r.unknown(ctx, domain.UpdErrInstallTimeout)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(r.s.o.PollEvery):
		}
	}
}

// installState разбирает состояние установки. done — опрос окончен; ok — установка удалась.
func (r *jobRun) installState(ctx context.Context, st domain.RemoteJobStatus) (done, ok bool) {
	switch {
	case !st.Found, st.State == domain.RemoteJobLost:
		r.unknown(ctx, domain.UpdErrInstallInterrupt)
		return true, false
	case st.State == domain.RemoteJobRunning:
		return false, false
	case st.ExitCode == nil:
		r.fail(ctx, domain.UpdErrBadOutput)
		return true, false
	}
	r.job.ExitCode = st.ExitCode
	okExit, reboot := domain.InstallSucceeded(*st.ExitCode)
	if st.State != domain.RemoteJobDone || !okExit {
		r.fail(ctx, domain.UpdErrInstallerFailed)
		return true, false
	}
	r.job.RebootRequired = reboot
	return true, true
}

// verify — фаза сверки: после установки читается список ПО машины и ищется эталонная версия. Неудача сверки установку
// не отменяет: она записывается предупреждением.
func (r *jobRun) verify(ctx context.Context) {
	r.setPhase(ctx, domain.PhaseVerify)
	st, err := r.s.o.Remote.RefreshSoftware(ctx, r.who, r.m)
	if err != nil || st.ErrorCode != "" {
		r.job.Warning = domain.UpdWarnVerifyFailed
		return
	}
	found, err := r.s.alreadyCurrent(ctx, r.m.ID, r.job.Version)
	if err != nil {
		r.job.Warning = domain.UpdWarnVerifyFailed
		return
	}
	r.job.Verified = &found
	if !found {
		r.job.Warning = domain.UpdWarnVersionNotListed
	}
}

// cleanup — фаза очистки: каталог подготовки и файлы задачи; логи установщика остаются. Неудача очистки задачу не
// портит: каталог уберёт следующая задача (устаревшие каталоги чистятся по возрасту).
func (r *jobRun) cleanup(ctx context.Context) {
	r.setPhase(ctx, domain.PhaseCleanup)
	params, err := catalog.CleanupParams(r.job.ID, r.job.Version, r.s.o.Update.StagingDir, r.s.o.Update.StaleDays)
	if err != nil {
		return
	}
	res, err := r.s.o.Remote.OnecCleanup(ctx, r.m, params)
	if err != nil || res.Status != domain.CmdCleaned {
		r.s.o.Logger.WarnContext(ctx, "каталог подготовки 1С на машине не очищен", "job_id", r.job.ID)
	}
}
