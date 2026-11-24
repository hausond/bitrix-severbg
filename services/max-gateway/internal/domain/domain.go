// Package domain — типы предметной области шлюза: состояние панели,
// пороги подтверждения и «чистая» логика переходов (без ввода-вывода).
package domain

import "time"

// State — состояние панели домофона.
type State string

// Состояния панели.
const (
	// StateUnknown — состояние ещё не определено (первый цикл после старта).
	StateUnknown State = "unknown"
	// StateUp — панель отвечает на TCP-подключение.
	StateUp State = "up"
	// StateDown — панель не отвечает подтверждённое число циклов подряд.
	StateDown State = "down"
)

// Пороги подтверждения по умолчанию: падение — 3 неудачи подряд, возврат — 2 удачи.
const (
	DefaultConfirmFail = 3
	DefaultConfirmOK   = 2
	// MinConfirm, MaxConfirm — допустимые границы порога.
	MinConfirm = 1
	MaxConfirm = 100
)

// Panel — панель домофона, как её отдаёт источник (панель управления).
type Panel struct {
	ID       string
	Site     string
	Entrance string
	Host     string
}

// Observation — итог одной проверки панели.
type Observation struct {
	Panel Panel
	// Online — панель ответила на TCP-подключение.
	Online bool
	// Err — текст ошибки проверки (без ПДн), пустая строка при успехе.
	Err string
	// At — время проверки.
	At time.Time
}

// Status — состояние панели в базе шлюза.
type Status struct {
	Panel    Panel
	State    State
	Fail     int
	OK       int
	LastErr  string
	Changed  time.Time
	LastOK   time.Time
	Notified time.Time
}

// Thresholds — пороги подтверждения переходов.
type Thresholds struct {
	ConfirmFail int
	ConfirmOK   int
}

// DefaultThresholds — пороги по умолчанию.
func DefaultThresholds() Thresholds {
	return Thresholds{ConfirmFail: DefaultConfirmFail, ConfirmOK: DefaultConfirmOK}
}

// Valid сообщает, что пороги в допустимых границах.
func (t Thresholds) Valid() bool {
	return t.ConfirmFail >= MinConfirm && t.ConfirmFail <= MaxConfirm &&
		t.ConfirmOK >= MinConfirm && t.ConfirmOK <= MaxConfirm
}

// EventKind — вид события перехода.
type EventKind string

// События перехода состояния.
const (
	// EventDown — панель подтверждённо перестала отвечать.
	EventDown EventKind = "down"
	// EventUp — панель подтверждённо вернулась в строй.
	EventUp EventKind = "up"
)

// Event — подтверждённый переход состояния, подлежащий оповещению.
type Event struct {
	Kind       EventKind
	Panel      Panel
	Since      time.Time // с какого момента состояние держится (для «был недоступен N»)
	DownFor    time.Duration
	CyclesDown int
}

// Next — результат одного шага логики: новое состояние панели и событие (если
// переход подтверждён). Чистая функция: ничего не читает и не пишет.
type Next struct {
	Status  Status
	Event   *Event
	Changed bool // состояние изменилось (не считая счётчиков)
}

// Advance применяет наблюдение к текущему состоянию и пороги: падение
// подтверждается после ConfirmFail неудач подряд, возврат — после ConfirmOK
// удач подряд. Пока порог не достигнут, состояние не меняется (дребезг не
// порождает событий). Первый цикл (StateUnknown) событий не даёт.
func Advance(cur Status, obs Observation, th Thresholds) Next {
	st := cur
	st.Panel = obs.Panel
	st.LastErr = ""
	if obs.Online {
		st.OK++
		st.Fail = 0
		st.LastOK = obs.At
	} else {
		st.Fail++
		st.OK = 0
		st.LastErr = obs.Err
	}

	next := Next{Status: st}
	switch {
	case obs.Online && st.State != StateUp && st.OK >= th.ConfirmOK:
		from := st.State
		st.State = StateUp
		st.Changed = obs.At
		next.Status = st
		next.Changed = true
		// Первичное появление (из unknown) — не событие «вернулся».
		if from == StateDown {
			next.Event = &Event{Kind: EventUp, Panel: obs.Panel, DownFor: obs.At.Sub(cur.Changed)}
		}
	case !obs.Online && st.State != StateDown && st.Fail >= th.ConfirmFail:
		st.State = StateDown
		st.Changed = obs.At
		next.Status = st
		next.Changed = true
		next.Event = &Event{Kind: EventDown, Panel: obs.Panel, Since: obs.At, CyclesDown: st.Fail}
	}
	return next
}
