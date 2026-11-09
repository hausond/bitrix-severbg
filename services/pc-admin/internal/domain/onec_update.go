package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Обновление платформы 1С на машинах (шаг 10.16b). Ставится всегда текущий эталон (onec_reference): версию, пути и
// учётные данные вызывающий не передаёт. Новая платформа ставится рядом со старыми, старые не удаляются,
// перезагрузка не выполняется.

// JobState — состояние задачи обновления.
type JobState string

// Состояния задачи.
const (
	JobQueued    JobState = "queued"
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
	// JobUnknown — исход неясен (машина не отвечала дольше предела или процесс установки пропал): повторять вслепую
	// нельзя, сначала читается фактическое состояние машины (стандарт §4.3).
	JobUnknown JobState = "unknown"
)

// ValidJobState — значение фильтра state.
func ValidJobState(s string) bool {
	switch JobState(s) {
	case JobQueued, JobRunning, JobSucceeded, JobFailed, JobUnknown:
		return true
	}
	return false
}

// Final — состояние окончательное: задача больше не меняется.
func (s JobState) Final() bool { return s == JobSucceeded || s == JobFailed || s == JobUnknown }

// JobPhase — фаза задачи.
type JobPhase string

// Фазы задачи (порядок — порядок выполнения).
const (
	PhaseQueued    JobPhase = "queued"
	PhasePreflight JobPhase = "preflight"
	PhaseStage     JobPhase = "stage"
	PhaseInstall   JobPhase = "install"
	PhaseVerify    JobPhase = "verify"
	PhaseCleanup   JobPhase = "cleanup"
	PhaseDone      JobPhase = "done"
)

// JobKind — вид задачи (шаг 10.16c). Определяется сервисом по состоянию машины в момент запроса: клиент его не задаёт.
type JobKind string

// Виды задач.
const (
	// KindUpdate — на машине есть платформа 1С, эталонной версии нет.
	KindUpdate JobKind = "update"
	// KindInstall — платформы 1С на машине нет совсем (установка с нуля).
	KindInstall JobKind = "install"
)

// ValidJobKind — значение вида задачи.
func ValidJobKind(s string) bool { return JobKind(s) == KindUpdate || JobKind(s) == KindInstall }

// JobMode — что делает задача.
type JobMode string

// Режимы задачи.
const (
	// ModeStageOnly — скопировать дистрибутив и сверить хэши, не устанавливая.
	ModeStageOnly JobMode = "stage_only"
	// ModeInstall — скопировать, сверить и установить.
	ModeInstall JobMode = "install"
)

// Коды причин (error_code задачи, поле code ответов 409, имена проверок готовности).
const (
	UpdErrReferenceUnknown       = "reference_unknown"
	UpdErrManifestNotReady       = "manifest_not_ready"
	UpdErrSMBAuthFailed          = OneCErrAuthFailed
	UpdErrSMBCredentialsConflict = "smb_credentials_conflict"
	UpdErrSMBUnreachable         = OneCErrUnreachable
	UpdErrMachineOffline         = "machine_offline"
	UpdErrApplicationRunning     = "application_running"
	UpdErrDiskSpace              = "disk_space"
	UpdErrInstallerBusy          = "installer_busy"
	UpdErrServerPresent          = "onec_server_present"
	UpdErrUnsupportedOS          = "unsupported_os"
	UpdErrInProgress             = "update_in_progress"
	UpdErrUnknownUnresolved      = "outcome_unknown_unresolved"
	UpdErrNotConfigured          = "onec_not_configured"
	UpdErrWriteDenied            = "write_denied"
	// Установка с нуля (шаг 10.16c).
	UpdErrServerOS       = "server_os"
	UpdErrOSUnknown      = "os_unknown"
	UpdErrAlreadyPresent = "onec_already_present"
	// UpdErrKindMismatch — заданный вид задачи не совпадает с определённым по состоянию машины (только предпроверка).
	UpdErrKindMismatch = "kind_mismatch"

	UpdErrHashMismatch      = "hash_mismatch"
	UpdErrStageFailed       = "stage_failed"
	UpdErrInstallerFailed   = "installer_failed"
	UpdErrInstallNotStarted = "install_not_started"
	UpdErrInstallInterrupt  = "install_interrupted"
	UpdErrInstallTimeout    = "install_timeout"
	UpdErrServiceRestarted  = "service_restarted"
	UpdErrBadOutput         = StatusErrBadOutput
)

// Предупреждения успешной задачи.
const (
	UpdWarnVersionNotListed = "version_not_listed"
	UpdWarnVerifyFailed     = "verify_failed"
)

// Коды возврата установщика (msiexec), с которыми установка считается успешной.
const (
	InstallExitOK            = 0
	InstallExitRebootNeeded  = 3010
	InstallExitRebootStarted = 1641
)

// InstallSucceeded — код возврата msiexec означает успех; reboot — установщик просит перезагрузку.
func InstallSucceeded(exit int) (ok, reboot bool) {
	switch exit {
	case InstallExitOK:
		return true, false
	case InstallExitRebootNeeded, InstallExitRebootStarted:
		return true, true
	}
	return false, false
}

// Job — задача обновления платформы 1С на машине.
type Job struct {
	// ID — 32 шестнадцатеричных знака; он же имя каталога задачи на машине (remote_job_id).
	ID         string
	MachineID  string
	Kind       JobKind
	Version    string
	Mode       JobMode
	State      JobState
	Phase      JobPhase
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
	ExitCode   *int
	ErrorCode  string
	Warning    string
	// RebootRequired — установщик просит перезагрузку (3010/1641).
	RebootRequired bool
	// Verified — эталонная версия найдена в списке ПО после установки; nil — не проверялось.
	Verified *bool
	Actor    string
	// RemoteJobID — идентификатор задачи на машине; пусто, пока установка не запускалась.
	RemoteJobID string
}

// Active — задача занимает машину (в очереди или выполняется).
func (j Job) Active() bool { return j.State == JobQueued || j.State == JobRunning }

var jobIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidJobID — идентификатор задачи: 32 строчных шестнадцатеричных знака (он попадает в путь на машине).
func ValidJobID(s string) bool { return jobIDRe.MatchString(s) }

// stagingDirRe — каталог подготовки на машине: диск, обратные слэши, безопасные знаки; без «..».
var stagingDirRe = regexp.MustCompile(`^[A-Za-z]:\\[\p{L}\p{N} _.()\-]+(?:\\[\p{L}\p{N} _.()\-]+)*$`)

// ValidStagingDir — каталог подготовки принимается: абсолютный путь Windows без «..», двоеточий и спецзнаков.
func ValidStagingDir(p string) bool {
	if len(p) > 200 || !stagingDirRe.MatchString(p) {
		return false
	}
	for _, part := range strings.Split(p[3:], `\`) {
		if part == ".." || part == "." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

// ErrBadJob — задача не прошла проверку формы.
var ErrBadJob = errors.New("задача обновления 1С: неверные данные")

// CheckNew проверяет данные новой задачи.
func (j Job) CheckNew() error {
	switch {
	case !ValidJobID(j.ID):
		return fmt.Errorf("%w: id", ErrBadJob)
	case !ValidMachineID(j.MachineID):
		return fmt.Errorf("%w: machine_id", ErrBadJob)
	case j.Mode != ModeStageOnly && j.Mode != ModeInstall:
		return fmt.Errorf("%w: mode", ErrBadJob)
	case !ValidJobKind(string(j.Kind)):
		return fmt.Errorf("%w: kind", ErrBadJob)
	}
	if _, ok := ParseOneCVersion(j.Version); !ok {
		return fmt.Errorf("%w: version", ErrBadJob)
	}
	return CheckActor(j.Actor)
}
