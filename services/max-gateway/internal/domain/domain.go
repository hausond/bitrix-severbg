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
	// StateDown — панель не отвечает дольше порога DownAfter.
	StateDown State = "down"
)

// Пороги подтверждения по умолчанию: падение — 20 минут без ответа,
// возврат — 2 удачные проверки подряд.
const (
	// DefaultDownAfter — сколько панель должна молчать, чтобы это считалось
	// падением. Именно время (а не число проверок), чтобы порог не зависел от
	// интервала опроса.
	DefaultDownAfter = 20 * time.Minute
	// DefaultConfirmOK — сколько удачных проверок подряд подтверждают возврат.
	DefaultConfirmOK = 2
	// Границы порога «недоступна» и порога «на связи».
	MinDownAfter = time.Minute
	MaxDownAfter = 24 * time.Hour
	MinConfirm   = 1
	MaxConfirm   = 100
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
	// DownSince — время начала текущей непрерывной серии неудач (первая неудача
	// после последнего успеха). Нулевое — серии неудач нет.
	DownSince time.Time
}

// Thresholds — пороги подтверждения переходов.
type Thresholds struct {
	// DownAfter — сколько панель молчит, чтобы подтвердить «недоступна».
	DownAfter time.Duration
	// ConfirmOK — сколько удач подряд подтверждают возврат в строй.
	ConfirmOK int
}

// DefaultThresholds — пороги по умолчанию.
func DefaultThresholds() Thresholds {
	return Thresholds{DownAfter: DefaultDownAfter, ConfirmOK: DefaultConfirmOK}
}

// Valid сообщает, что пороги в допустимых границах.
func (t Thresholds) Valid() bool {
	return t.DownAfter >= MinDownAfter && t.DownAfter <= MaxDownAfter &&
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
	Kind  EventKind
	Panel Panel
	// Since — с какого момента состояние держится (для «был недоступен N»).
	Since time.Time
	// DownFor — сколько панель уже недоступна на момент события (для EventUp —
	// всё время простоя, для EventDown — момент срабатывания порога).
	DownFor time.Duration
	// FailedFor — сколько панель молчит на момент срабатывания (EventDown).
	FailedFor time.Duration
}

// Next — результат одного шага логики: новое состояние панели и событие (если
// переход подтверждён). Чистая функция: ничего не читает и не пишет.
type Next struct {
	Status  Status
	Event   *Event
	Changed bool // состояние изменилось (не считая счётчиков)
}

// Advance применяет наблюдение к текущему состоянию и пороги: падение
// подтверждается, когда панель молчит непрерывно не меньше DownAfter, возврат —
// после ConfirmOK удач подряд. Пока порог не достигнут, состояние не меняется
// (дребезг не порождает событий). Первый цикл (StateUnknown) событий не даёт.
func Advance(cur Status, obs Observation, th Thresholds) Next {
	st := cur
	st.Panel = obs.Panel
	st.LastErr = ""
	if obs.Online {
		st.OK++
		st.Fail = 0
		st.LastOK = obs.At
		st.DownSince = time.Time{} // серия неудач прервана
	} else {
		st.Fail++
		st.OK = 0
		st.LastErr = obs.Err
		if st.DownSince.IsZero() {
			st.DownSince = obs.At // начало серии неудач
		}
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
	case !obs.Online && st.State != StateDown && !st.DownSince.IsZero() &&
		obs.At.Sub(st.DownSince) >= th.DownAfter:
		st.State = StateDown
		st.Changed = obs.At
		next.Status = st
		next.Changed = true
		next.Event = &Event{Kind: EventDown, Panel: obs.Panel, Since: st.DownSince,
			FailedFor: obs.At.Sub(st.DownSince)}
	}
	return next
}
