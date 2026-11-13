package domain

import (
	"fmt"
	"strings"
)

// WriteMode — режим записи: разрешены ли действия, меняющие машины. Правки
// реестра (данные самого сервиса) режимом не ограничиваются.
type WriteMode string

// Режимы записи.
const (
	// WriteOff — действия, меняющие машины, запрещены (по умолчанию).
	WriteOff WriteMode = "off"
	// WriteAll — действия разрешены на всех машинах без флага read_only. Только при
	// роли машины reference или production (проверяет config).
	WriteAll WriteMode = "all"
)

// ParseWriteMode разбирает режим записи; пусто — WriteOff.
func ParseWriteMode(s string) (WriteMode, error) {
	switch m := WriteMode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return WriteOff, nil
	case WriteOff, WriteAll:
		return m, nil
	}
	return "", fmt.Errorf("режим записи: ожидается %s или %s", WriteOff, WriteAll)
}

// GuardError — действие запрещено защитой сервиса (403 forbidden_by_guard).
type GuardError struct{ Reason string }

func (e *GuardError) Error() string { return "запрещено защитой: " + e.Reason }

// Guard — защита действий на машинах. Нулевое значение запрещает любую запись.
type Guard struct{ mode WriteMode }

// NewGuard создаёт защиту с режимом mode.
func NewGuard(mode WriteMode) (Guard, error) {
	switch mode {
	case WriteOff, WriteAll:
		return Guard{mode: mode}, nil
	}
	return Guard{}, fmt.Errorf("режим записи %q не поддерживается", mode)
}

// Mode — режим записи (нулевое значение — WriteOff).
func (g Guard) Mode() WriteMode {
	if g.mode == "" {
		return WriteOff
	}
	return g.mode
}

// AllowRouterWrite — можно ли выполнить на роутере команду записи (шаг 10.19b): режим all и роутер без read_only.
// Режим берётся из PC_ADMIN_ROUTER_WRITE_MODE (отдельная защита от записи на машины).
func (g Guard) AllowRouterWrite(r Router) error {
	switch {
	case g.Mode() != WriteAll:
		return &GuardError{Reason: "режим записи на роутеры off: действия на роутерах выключены"}
	case r.ReadOnly:
		return &GuardError{Reason: "роутер помечен read_only: сервис на нём ничего не меняет"}
	}
	return nil
}

// AllowWrite — можно ли выполнить на машине команду записи из каталога. Команды
// чтения защитой не ограничиваются. На этапах а–е вызывается перед каждой записью.
func (g Guard) AllowWrite(m Machine) error {
	switch {
	case g.Mode() != WriteAll:
		return &GuardError{Reason: "режим записи off: действия на машинах выключены"}
	case m.ReadOnly:
		return &GuardError{Reason: "машина помечена read_only: сервис на ней ничего не меняет"}
	}
	return nil
}
