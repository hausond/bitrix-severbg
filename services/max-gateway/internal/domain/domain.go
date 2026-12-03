// Package domain — типы предметной области шлюза: наблюдаемое устройство
// (панель домофона, локальная камера, облачная камера), пороги подтверждения
// и «чистая» логика переходов (без ввода-вывода).
package domain

import "time"

// State — состояние устройства.
type State string

// Состояния устройства.
const (
	// StateUnknown — состояние ещё не определено (первый цикл после старта).
	StateUnknown State = "unknown"
	// StateUp — устройство отвечает.
	StateUp State = "up"
	// StateDown — устройство не отвечает дольше порога DownAfter.
	StateDown State = "down"
)

// Kind — вид наблюдаемого устройства.
type Kind string

// Виды устройств.
const (
	// KindDomophone — панель домофона Beward (проверка TCP :80).
	KindDomophone Kind = "domophone"
	// KindCamera — локальная сетевая камера (проверка TCP :80).
	KindCamera Kind = "camera"
	// KindCloudCamera — облачная камера (IPEYE): в сети её может не быть,
	// состояние берётся из облака (online), а не TCP-подключением.
	KindCloudCamera Kind = "cloud_camera"
	// KindGatewayCamera — камера локальная, но доступна только через свой
	// шлюз-адаптер (Redline): напрямую к ней не ходим, состояние берём
	// у шлюза (is_online), а не TCP-подключением.
	KindGatewayCamera Kind = "gateway_camera"
)

// ValidKind сообщает, что вид устройства поддерживается.
func ValidKind(k Kind) bool {
	switch k {
	case KindDomophone, KindCamera, KindCloudCamera, KindGatewayCamera:
		return true
	}
	return false
}

// Пороги подтверждения по умолчанию: падение — 20 минут без ответа,
// возврат — 2 успешные проверки подряд.
const (
	// DefaultDownAfter — сколько устройство должно молчать, чтобы это считалось
	// падением. Именно время (а не число проверок), чтобы порог не зависел от
	// интервала опроса.
	DefaultDownAfter = 20 * time.Minute
	// DefaultConfirmOK — сколько удачных проверок подряд подтверждают возврат.
	DefaultConfirmOK = 2
	// Границы порога «недоступно» и порога «на связи».
	MinDownAfter = time.Minute
	MaxDownAfter = 24 * time.Hour
	MinConfirm   = 1
	MaxConfirm   = 100
)

// Device — наблюдаемое устройство. Для домофонов и локальных камер важен Host
// (TCP-проверка); для облачных камер — Devcode (состояние спрашивают у облака).
type Device struct {
	ID       string
	Kind     Kind
	Label    string
	Site     string
	Entrance string
	Host     string
	Devcode  string
}

// Name — человекочитаемое имя устройства для сообщений и панели. ПДн нет:
// только адресные поля (площадка, подъезд, название) и адрес.
func (d Device) Name() string {
	switch {
	case d.Label != "":
		return d.Label
	case d.Site != "" && d.Entrance != "":
		return d.Site + " — " + d.Entrance
	case d.Site != "":
		return d.Site
	case d.Entrance != "":
		return d.Entrance
	case d.Host != "":
		return d.Host
	}
	return d.ID
}

// Address — адрес устройства для сообщения: IP (если есть) либо имя.
func (d Device) Address() string {
	if d.Host != "" {
		if d.Label != "" {
			return d.Name() + " (" + d.Host + ")"
		}
		return d.Host
	}
	return d.Name()
}

// Observation — итог одной проверки устройства.
type Observation struct {
	Device Device
	// Online — устройство ответило (TCP для домофонов/камер, online для облачных).
	Online bool
	// Known — проверку удалось выполнить. false — проверить не удалось (нет
	// данных облака и т.п.): состояние устройства не меняется, событий нет.
	Known bool
	// Err — текст ошибки проверки (без ПДн), пустая строка при успехе.
	Err string
	// At — время проверки.
	At time.Time
}

// CloudState — состояние облачной камеры (из снимка облака). Known=false —
// камеры нет в снимке: состояние не меняется, чтобы сбой чтения облака не давал
// ложных тревог.
type CloudState struct {
	Online bool
	Known  bool
	// Err — причина недоступности (без ПДн), пустая строка при успехе.
	Err string
}

// Status — состояние устройства в базе шлюза.
type Status struct {
	Device   Device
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
	// DownAfter — сколько устройство молчит, чтобы подтвердить «недоступно».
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
	// EventDown — устройство подтверждённо перестало отвечать.
	EventDown EventKind = "down"
	// EventUp — устройство подтверждённо вернулось в строй.
	EventUp EventKind = "up"
)

// Event — подтверждённый переход состояния, подлежащий оповещению.
type Event struct {
	Kind   EventKind
	Device Device
	// Since — с какого момента состояние держится (для «был недоступен N»).
	Since time.Time
	// DownFor — сколько устройство уже недоступно на момент события (для EventUp —
	// всё время простоя, для EventDown — момент срабатывания порога).
	DownFor time.Duration
	// FailedFor — сколько устройство молчит на момент срабатывания (EventDown).
	FailedFor time.Duration
}

// Next — результат одного шага логики: новое состояние устройства и событие
// (если переход подтверждён). Чистая функция: ничего не читает и не пишет.
type Next struct {
	Status  Status
	Event   *Event
	Changed bool // состояние изменилось (не считая счётчиков)
}

// Advance применяет наблюдение к текущему состоянию и пороги: падение
// подтверждается, когда устройство молчит непрерывно не меньше DownAfter,
// возврат — после ConfirmOK удач подряд. Пока порог не достигнут, состояние не
// меняется (дребезг не порождает событий). Первый цикл (StateUnknown) событий не
// даёт. Наблюдение с Known=false игнорируется (состояние не меняется).
func Advance(cur Status, obs Observation, th Thresholds) Next {
	st := cur
	st.Device = obs.Device
	if !obs.Known {
		// Проверку выполнить не удалось: состояние и счётчики не трогаем.
		return Next{Status: st}
	}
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
			next.Event = &Event{Kind: EventUp, Device: obs.Device, DownFor: obs.At.Sub(cur.Changed)}
		}
	case !obs.Online && st.State != StateDown && !st.DownSince.IsZero() &&
		obs.At.Sub(st.DownSince) >= th.DownAfter:
		st.State = StateDown
		st.Changed = obs.At
		next.Status = st
		next.Changed = true
		next.Event = &Event{Kind: EventDown, Device: obs.Device, Since: st.DownSince,
			FailedFor: obs.At.Sub(st.DownSince)}
	}
	return next
}
