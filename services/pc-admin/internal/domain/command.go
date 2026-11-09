package domain

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrBadCommandResult — ответ команды записи не разобран.
var ErrBadCommandResult = errors.New("ответ команды не разобран")

// Статусы ответа port_close и service_start (поле status).
const (
	CmdStopped        = "stopped"
	CmdOwnerChanged   = "owner_changed"
	CmdNotListening   = "not_listening"
	CmdProtected      = "protected"
	CmdHasService     = "has_service"
	CmdFailed         = "failed"
	CmdStarted        = "started"
	CmdAlreadyRunning = "already_running"
	CmdNotFound       = "not_found"
)

// CommandResult — разобранный ответ команды записи: статус и короткий код-уточнение.
type CommandResult struct {
	Status string
	Detail string
}

// ParseCommandResult разбирает вывод port_close или service_start: JSON {"status","detail"} в последней
// строке. Статус — слово из строчных латинских букв и «_» до 30 символов; detail — тоже, иначе пусто
// (чужой текст в журнал и аудит не попадает). Текст ошибки не содержит кусков вывода машины.
func ParseCommandResult(out []byte) (CommandResult, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return CommandResult{}, fmt.Errorf("%w: пустой вывод", ErrBadCommandResult)
	}
	var raw struct {
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return CommandResult{}, fmt.Errorf("%w: не JSON", ErrBadCommandResult)
	}
	if !isCode(raw.Status) {
		return CommandResult{}, fmt.Errorf("%w: нет статуса", ErrBadCommandResult)
	}
	res := CommandResult{Status: raw.Status}
	if isCode(raw.Detail) {
		res.Detail = raw.Detail
	}
	return res, nil
}

func isCode(s string) bool {
	if s == "" || len(s) > 30 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}
