package domain

import (
	"fmt"
	"strings"
)

// WriteMode — режим записи в IPEYE.
type WriteMode string

// Режимы записи.
const (
	// WriteOff — любые изменения запрещены (по умолчанию).
	WriteOff WriteMode = "off"
	// WriteTestLogins — изменять можно только логины из списка тестовых.
	WriteTestLogins WriteMode = "test_logins"
	// WriteAll — изменять можно любые логины (боевой режим).
	WriteAll WriteMode = "all"
)

// ParseWriteMode разбирает режим записи; пусто — WriteOff.
func ParseWriteMode(s string) (WriteMode, error) {
	switch m := WriteMode(strings.ToLower(strings.TrimSpace(s))); m {
	case "":
		return WriteOff, nil
	case WriteOff, WriteTestLogins, WriteAll:
		return m, nil
	}
	return "", fmt.Errorf("режим записи: ожидается %s, %s или %s", WriteOff, WriteTestLogins, WriteAll)
}

// GuardError — действие запрещено защитой шлюза (403 forbidden_by_guard).
// Reason — без ПДн: логин в причину не попадает.
type GuardError struct{ Reason string }

func (e *GuardError) Error() string { return "запрещено защитой: " + e.Reason }

// Guard — защита записи: режим и список тестовых логинов. Создаётся NewGuard;
// нулевое значение запрещает любую запись.
type Guard struct {
	mode WriteMode
	test map[string]bool
}

// NewGuard проверяет настройки защиты: в режиме test_logins список тестовых
// логинов не пуст, и каждый логин годится для ЛК.
func NewGuard(mode WriteMode, testLogins []string) (Guard, error) {
	g := Guard{mode: mode, test: map[string]bool{}}
	for _, l := range testLogins {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if !ValidLogin(l) {
			return Guard{}, fmt.Errorf("тестовый логин №%d: ожидается 3–30 латинских букв, цифр, «_» или «-»", len(g.test)+1)
		}
		g.test[l] = true
	}
	if mode == WriteTestLogins && len(g.test) == 0 {
		return Guard{}, fmt.Errorf("режим %s: список тестовых логинов пуст", WriteTestLogins)
	}
	switch mode {
	case WriteOff, WriteTestLogins, WriteAll:
	default:
		return Guard{}, fmt.Errorf("режим записи %q не поддерживается", mode)
	}
	return g, nil
}

// Mode — режим записи (нулевое значение — WriteOff).
func (g Guard) Mode() WriteMode {
	if g.mode == "" {
		return WriteOff
	}
	return g.mode
}

// TestLogins — тестовые логины (их можно выводить полностью); порядок не определён.
func (g Guard) TestLogins() []string {
	out := make([]string, 0, len(g.test))
	for l := range g.test {
		out = append(out, l)
	}
	return out
}

// IsTestLogin — логин из списка тестовых (точное совпадение).
func (g Guard) IsTestLogin(login string) bool { return g.test[strings.TrimSpace(login)] }

// AllowWrite — можно ли изменить псевдопользователя login в текущем режиме.
// Фактический логин в ЛК ещё раз проверяет адаптер IPEYE (до запроса и в транспорте).
func (g Guard) AllowWrite(login string) error {
	switch g.Mode() {
	case WriteAll:
		return nil
	case WriteTestLogins:
		if g.IsTestLogin(login) {
			return nil
		}
		return &GuardError{Reason: "режим test_logins: логин не из списка тестовых"}
	}
	return &GuardError{Reason: "режим записи off: изменения IPEYE выключены"}
}
