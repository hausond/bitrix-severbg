package domain

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// Предпроверки обновления платформы 1С (шаг 10.16b). Скрипт onec_preflight только читает и отдаёт факты о машине;
// решение «можно ли обновлять» принимается здесь, в сервисе, чтобы его можно было проверить тестами.

// Пороги места на диске: нужно не меньше трёх размеров дистрибутива (копия, распаковка установщиком, запас) и не
// меньше двух гигабайт.
const (
	preflightDiskFactor   = 3
	preflightDiskMinBytes = int64(2) << 30
)

// RequiredFreeBytes — сколько свободного места нужно на системном диске для дистрибутива размером dist байт.
func RequiredFreeBytes(dist int64) int64 {
	return max(preflightDiskFactor*max(dist, 0), preflightDiskMinBytes)
}

// PreflightCheck — результат одной проверки готовности. Code — код причины, который получит 409 при отказе.
type PreflightCheck struct {
	Code   string
	OK     bool
	Detail string
}

// PreflightFacts — факты о машине из onec_preflight. FreeBytes == -1 — не прочитано.
type PreflightFacts struct {
	OSBuild       int   `json:"os_build"`
	OS64          bool  `json:"os64"`
	SmbMapping    bool  `json:"smb_mapping"`
	FreeBytes     int64 `json:"free_bytes"`
	ClientRunning bool  `json:"client_running"`
	ServerRunning bool  `json:"server_running"`
	MSIBusy       bool  `json:"msi_busy"`
	// OnecPresent — на самом ПК найдена платформа 1С (каталог 1cv8, запись об удалении, профили пользователей); читается
	// только для kind=install.
	OnecPresent bool `json:"onec_present"`
}

// ParsePreflightFacts разбирает вывод onec_preflight: JSON в последней строке. Имён процессов в выводе нет.
func ParsePreflightFacts(out []byte) (PreflightFacts, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return PreflightFacts{}, fmt.Errorf("%w: пустой вывод", ErrBadCommandResult)
	}
	f := PreflightFacts{FreeBytes: -1}
	if err := json.Unmarshal(line, &f); err != nil {
		return PreflightFacts{}, fmt.Errorf("%w: не JSON", ErrBadCommandResult)
	}
	if f.OSBuild < 0 || f.FreeBytes < -1 {
		return PreflightFacts{}, fmt.Errorf("%w: недопустимые значения", ErrBadCommandResult)
	}
	return f, nil
}

// Checks оценивает факты. required — нужно свободного места (RequiredFreeBytes). Порядок — порядок выбора причины 409.
func (f PreflightFacts) Checks(required int64) []PreflightCheck {
	return f.ChecksFor(KindUpdate, required)
}

// ChecksFor — Checks для вида задачи: при установке с нуля добавляется проверка «платформы 1С на ПК нет».
func (f PreflightFacts) ChecksFor(kind JobKind, required int64) []PreflightCheck {
	disk := PreflightCheck{Code: UpdErrDiskSpace, OK: f.FreeBytes >= required}
	switch {
	case f.FreeBytes < 0:
		disk.OK, disk.Detail = false, "free_unknown"
	case !disk.OK:
		disk.Detail = "free_mb=" + strconv.FormatInt(f.FreeBytes>>20, 10) + " need_mb=" + strconv.FormatInt(required>>20, 10)
	}
	out := []PreflightCheck{
		{Code: UpdErrUnsupportedOS, OK: f.OS64 && f.SmbMapping, Detail: osDetail(f)},
		{Code: UpdErrServerPresent, OK: !f.ServerRunning},
		{Code: UpdErrApplicationRunning, OK: !f.ClientRunning},
		{Code: UpdErrInstallerBusy, OK: !f.MSIBusy},
		disk,
	}
	if kind == KindInstall {
		out = append(out, PreflightCheck{Code: UpdErrAlreadyPresent, OK: !f.OnecPresent})
	}
	return out
}

func osDetail(f PreflightFacts) string {
	switch {
	case !f.OS64:
		return "os_not_64bit"
	case !f.SmbMapping:
		return "no_new_smbmapping"
	}
	return ""
}

// FirstFailed возвращает первую непройденную проверку.
func FirstFailed(checks []PreflightCheck) (PreflightCheck, bool) {
	for _, c := range checks {
		if !c.OK {
			return c, true
		}
	}
	return PreflightCheck{}, false
}

// Статусы скрипта onec_job_status (state файла status.json на машине).
const (
	RemoteJobRunning = "running"
	RemoteJobDone    = "done"
	RemoteJobFailed  = "failed"
	// RemoteJobLost — файл говорит «выполняется», но процесса уже нет (машину перезагрузили или процесс убит).
	RemoteJobLost = "lost"
)

// RemoteJobStatus — разобранный ответ onec_job_status.
type RemoteJobStatus struct {
	// Found — у задачи есть status.json на машине.
	Found bool
	State string
	// ExitCode — код возврата установщика; nil — ещё нет.
	ExitCode *int
}

// ParseRemoteJobStatus разбирает вывод onec_job_status: {"status":"ok"|"not_found","state":"…","exit_code":N|null}.
func ParseRemoteJobStatus(out []byte) (RemoteJobStatus, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return RemoteJobStatus{}, fmt.Errorf("%w: пустой вывод", ErrBadCommandResult)
	}
	var raw struct {
		Status   string `json:"status"`
		State    string `json:"state"`
		ExitCode *int   `json:"exit_code"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return RemoteJobStatus{}, fmt.Errorf("%w: не JSON", ErrBadCommandResult)
	}
	switch raw.Status {
	case "not_found":
		return RemoteJobStatus{}, nil
	case "ok":
	default:
		return RemoteJobStatus{}, fmt.Errorf("%w: нет статуса", ErrBadCommandResult)
	}
	switch raw.State {
	case RemoteJobRunning, RemoteJobDone, RemoteJobFailed, RemoteJobLost:
	default:
		return RemoteJobStatus{}, fmt.Errorf("%w: неизвестное состояние", ErrBadCommandResult)
	}
	return RemoteJobStatus{Found: true, State: raw.State, ExitCode: raw.ExitCode}, nil
}

// Статусы ответа скриптов onec_stage, onec_install_start и onec_cleanup (поле status).
const (
	CmdStaged        = "staged"
	CmdHashMismatch  = "hash_mismatch"
	CmdSMBAuthFailed = "smb_auth_failed"
	CmdSMBCredConfl  = "smb_credentials_conflict"
	CmdSMBUnreach    = "smb_unreachable"
	CmdUnsupportedOS = "unsupported_os"
	CmdDiskSpace     = "disk_space"
	CmdNotStaged     = "not_staged"
	CmdBusy          = "busy"
	CmdCleaned       = "cleaned"
)
