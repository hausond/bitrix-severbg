package domain

import (
	"encoding/json"
	"hash/fnv"
	"strings"
	"time"
)

// Опрос роутеров по расписанию и журнал событий (шаг 10.18c). Всё здесь — чистые функции и типы без ввода-вывода:
// правила расписания, backoff, джиттер и сравнение снимков отделены от SSH и базы, чтобы проверяться подменяемыми часами.

// Виды событий. Событие-состояние живёт, пока действует условие (недоступен, пауза, пропало устройство, сервис включён,
// остановка планировщика, сетевая проблема); разовое — до подтверждения.
const (
	EventDeviceAppeared    = "device_appeared"
	EventDeviceGone        = "device_gone"
	EventDeviceIPChanged   = "device_ip_changed"
	EventDevicePortChanged = "device_port_changed"
	EventRouterUnreachable = "router_unreachable"
	EventRouterRecovered   = "router_recovered"
	EventRouterPaused      = "router_paused"
	EventRouterRebooted    = "router_rebooted"
	EventRouterVersion     = "router_version_changed"
	EventRouterConfig      = "router_config_changed"
	EventRouterServiceOpen = "router_service_exposed"
	EventSchedulerHalted   = "scheduler_halted"
	EventSchedulerResumed  = "scheduler_resumed"
	EventNetworkIssue      = "network_issue"
	// EventMaintAttention — операция обслуживания закончилась так, что роутер ждёт осмотра (шаг 10.22). Разовое событие:
	// закрывается подтверждением; пока открыто, новые тяжёлые операции на роутер запрещены.
	EventMaintAttention     = "router_maintenance_attention"
	SeverityInfo            = "info"
	SeverityWarn            = "warn"
	SeverityCritical        = "critical"
	MaxEventAckBatch        = 200
	MaxEventsPerSnapshot    = 200
	MaxEventDetailRunes     = 80
	DefaultEventsRetention  = 90 * 24 * time.Hour
	DefaultClientKeep       = 30 * 24 * time.Hour
	DefaultGoneAfter        = 24 * time.Hour
	DefaultUnreachableAfter = 30 * time.Minute
)

type eventMeta struct {
	severity string
	state    bool
}

var eventKinds = map[string]eventMeta{
	EventDeviceAppeared:    {SeverityInfo, false},
	EventDeviceGone:        {SeverityInfo, true},
	EventDeviceIPChanged:   {SeverityInfo, false},
	EventDevicePortChanged: {SeverityInfo, false},
	EventRouterUnreachable: {SeverityCritical, true},
	EventRouterRecovered:   {SeverityInfo, false},
	EventRouterPaused:      {SeverityCritical, true},
	EventRouterRebooted:    {SeverityWarn, false},
	EventRouterVersion:     {SeverityInfo, false},
	EventRouterConfig:      {SeverityWarn, false},
	EventRouterServiceOpen: {SeverityCritical, true},
	EventSchedulerHalted:   {SeverityCritical, true},
	EventSchedulerResumed:  {SeverityInfo, false},
	EventNetworkIssue:      {SeverityWarn, true},
	EventMaintAttention:    {SeverityCritical, false},
}

// EventKinds — все виды событий в стабильном порядке (для проверок и справочников).
var EventKinds = []string{EventDeviceAppeared, EventDeviceGone, EventDeviceIPChanged, EventDevicePortChanged,
	EventRouterUnreachable, EventRouterRecovered, EventRouterPaused, EventRouterRebooted, EventRouterVersion,
	EventRouterConfig, EventRouterServiceOpen, EventSchedulerHalted, EventSchedulerResumed, EventNetworkIssue, EventMaintAttention}

// ValidEventKind — известный вид события.
func ValidEventKind(k string) bool { _, ok := eventKinds[k]; return ok }

// ValidEventSeverity — известная важность.
func ValidEventSeverity(s string) bool {
	return s == SeverityInfo || s == SeverityWarn || s == SeverityCritical
}

// EventSeverityOf — важность события данного вида.
func EventSeverityOf(kind string) string { return eventKinds[kind].severity }

// IsStateEvent — событие-состояние: закрывается, когда условие перестало действовать, а не подтверждением.
func IsStateEvent(kind string) bool { return eventKinds[kind].state }

// RouterEvent — событие журнала. Имени хоста и комментария устройства в нём нет: только MAC, IP и интерфейс.
type RouterEvent struct {
	ID         int64
	At         time.Time
	RouterID   string
	RouterName string
	Kind       string
	Severity   string
	MAC        string
	IP         string
	Interface  string
	Details    map[string]string
	Open       bool
	AckAt      *time.Time
	AckBy      string
}

// EventDraft — событие, которое нужно записать. Subject различает события одного вида на одном роутере.
type EventDraft struct {
	Kind string
	// Severity — важность вместо принятой для вида события (пусто — по виду): ожидаемая перезагрузка из панели — info.
	Severity  string
	Subject   string
	MAC       string
	IP        string
	Interface string
	Details   map[string]string
}

// Details — короткая запись деталей события: пары «ключ, значение» из вызова (нечётное число — последний ключ без значения
// отбрасывается). Значения очищаются от управляющих символов и режутся: детали не должны превращаться в склад данных с роутера.
func Details(kv ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		v := SanitizeRouterText(kv[i+1])
		if r := []rune(v); len(r) > MaxEventDetailRunes {
			v = string(r[:MaxEventDetailRunes])
		}
		if v != "" {
			out[kv[i]] = v
		}
	}
	return out
}

// DetailsJSON — детали в виде JSON для базы.
func DetailsJSON(d map[string]string) string {
	if len(d) == 0 {
		return "{}"
	}
	b, err := json.Marshal(d)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// ---- Расписание ----

// Профили опроса. Лёгкий — проверка связи, клиенты и соседи (всегда); тяжёлый добавляет разделы данных; конфиг — снимок
// конфигурации. Если подошло несколько — они выполняются в одном сеансе.
const (
	ProfileLight    = "light"
	ProfileSections = "sections"
	ProfileConfig   = "config"
)

// PollProfiles — какие профили выполняются в сеансе. Лёгкий входит всегда.
type PollProfiles struct {
	Sections bool
	Config   bool
}

// Name — имя самого полного профиля сеанса (для журнала и метрик): config, sections или light.
func (p PollProfiles) Name() string {
	switch {
	case p.Config:
		return ProfileConfig
	case p.Sections:
		return ProfileSections
	}
	return ProfileLight
}

// PollPolicy — интервалы и правила расписания.
type PollPolicy struct {
	// Collect — опрос собирает устройства (лёгкий профиль) и, по своим интервалам, разделы и конфигурацию. false —
	// сеанс только проверяет связь (как опрос шага 10.18c): тяжёлый профиль и конфигурация не выполняются.
	Collect bool
	// LightInterval — интервал лёгкого профиля; SectionsInterval и ConfigInterval — тяжёлого и конфигурации.
	LightInterval    time.Duration
	SectionsInterval time.Duration
	ConfigInterval   time.Duration
	// MaxBackoff — пауза после неудачной попытки.
	MaxBackoff time.Duration
}

// PollState — расписание и состояние опроса одного роутера.
type PollState struct {
	RouterID            string
	Enabled             bool
	NextDueAt           *time.Time
	ConsecutiveFailures int
	LastProfile         string
	LastPolledAt        *time.Time
	LastOKAt            *time.Time
	LastSectionsAt      *time.Time
	LastConfigAt        *time.Time
	LastErrorCode       string
	UnreachableSince    *time.Time
	// Armed — исходное состояние роутера (версия, аптайм, конфигурация) запомнено первым удачным сеансом опроса: события
	// перезагрузки, версии и конфигурации создаются только после этого.
	Armed bool
	// DevicesArmed — исходные устройства запомнены (опрос заменил снимок): события устройств создаются только после
	// этого. Отдельно от Armed: сбор устройств можно включить позже проверки связи, а прежний снимок бывает старым.
	DevicesArmed bool
}

// DueProfiles возвращает профили сеанса, если роутеру пора (NextDueAt наступил) и опрос включён. Второй результат — false:
// не пора. Тяжёлый и конфиг подходят отдельно по своим интервалам от последнего удачного выполнения; без Collect их нет.
func (p PollPolicy) DueProfiles(now time.Time, st PollState) (PollProfiles, bool) {
	if !st.Enabled || st.NextDueAt == nil || st.NextDueAt.After(now) {
		return PollProfiles{}, false
	}
	if !p.Collect {
		return PollProfiles{}, true
	}
	return PollProfiles{
		Sections: st.LastSectionsAt == nil || now.Sub(*st.LastSectionsAt) >= p.SectionsInterval,
		Config:   st.LastConfigAt == nil || now.Sub(*st.LastConfigAt) >= p.ConfigInterval,
	}, true
}

// NextAfterSuccess — когда опрашивать после удачного сеанса.
func (p PollPolicy) NextAfterSuccess(now time.Time) time.Time { return now.Add(p.LightInterval) }

// Backoff — пауза после неудачной попытки: сразу MaxBackoff (но не меньше обычного интервала), без наращивания, как у
// опроса шага 10.18c. Сбрасывается первой же удачей (тогда следующий срок — NextAfterSuccess).
func (p PollPolicy) Backoff() time.Duration {
	if p.MaxBackoff > p.LightInterval {
		return p.MaxBackoff
	}
	return p.LightInterval
}

// NextAfterFailure — когда опрашивать после неудачи.
func (p PollPolicy) NextAfterFailure(now time.Time) time.Time { return now.Add(p.Backoff()) }

// Jitter — детерминированное смещение в [0, span) по id роутера: старты раздвигаются поровну между роутерами, а после
// перезапуска один и тот же роутер получает то же смещение. span <= 0 — нет смещения.
func Jitter(routerID string, span time.Duration) time.Duration {
	if span <= 0 {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(routerID))
	return time.Duration(h.Sum64() % uint64(span))
}

// IsNetworkFailure — код неудачи «нет связи по сети» (а не отказ входа или ошибка команды): им меряется сетевая
// проблема на нашей стороне.
func IsNetworkFailure(code string) bool {
	return code == RouterErrTimeout || code == RouterErrRefused
}

// IsPausingFailure — код, после которого роутер ставится на паузу и повторов нет.
func IsPausingFailure(code string) bool {
	return code == RouterErrAuthFailed || code == RouterErrHostKeyMismatch
}

// ---- Сравнение снимков устройств ----

// ClientView — устройство прежнего снимка в том виде, который нужен для сравнения.
type ClientView struct {
	MAC         string
	IP          string
	Interface   string
	Present     bool
	LastPresent time.Time
	Local       bool
}

// ClientIP — адрес устройства для событий: ARP в первую очередь (как в списке), иначе аренда.
func ClientIP(c RouterClient) string {
	if c.ARPAddress != "" {
		return c.ARPAddress
	}
	return c.LeaseAddress
}

// IsWirelessInterface — имя интерфейса похоже на беспроводной (wlan*, wifi*, cap*, …). Роуминг между беспроводными
// интерфейсами одного роутера (диапазоны, точки доступа) не считается сменой порта: иначе событий было бы по
// несколько на каждое движущееся устройство.
func IsWirelessInterface(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"wlan", "wifi", "cap", "ssid", "wireless"} {
		if strings.HasPrefix(n, p) || strings.Contains(n, "-"+p) || strings.Contains(n, "_"+p) {
			return true
		}
	}
	return false
}

// DeviceDiff — итог сравнения снимков устройств: события и устройства, вернувшиеся после отсутствия (их событие
// device_gone закрывается).
type DeviceDiff struct {
	Events   []EventDraft
	Returned []string
	// Dropped — событий отброшено сверх MaxEventsPerSnapshot.
	Dropped int
}

// DiffDevices сравнивает прежние устройства роутера с новым снимком и возвращает события:
//   - device_appeared — MAC, которого не было на роутере вообще (в том числе среди пропавших);
//   - device_gone — устройства нет в снимке дольше goneAfter с последнего присутствия;
//   - device_ip_changed — у присутствовавшего устройства сменился адрес (оба известны);
//   - device_port_changed — сменился интерфейс (оба известны; между беспроводными интерфейсами — нет).
//
// Собственные интерфейсы роутера не участвуют. Событий не больше MaxEventsPerSnapshot (лишние считаются в Dropped).
func DiffDevices(prev []ClientView, next []RouterClient, now time.Time, goneAfter time.Duration) DeviceDiff {
	old := make(map[string]ClientView, len(prev))
	for _, p := range prev {
		old[p.MAC] = p
	}
	seen := make(map[string]bool, len(next))
	var d DeviceDiff
	add := func(e EventDraft) {
		if len(d.Events) >= MaxEventsPerSnapshot {
			d.Dropped++
			return
		}
		d.Events = append(d.Events, e)
	}
	for _, c := range next {
		seen[c.MAC] = true
		if c.IsRouterIface {
			continue
		}
		ip := ClientIP(c)
		p, known := old[c.MAC]
		switch {
		case !known:
			add(EventDraft{Kind: EventDeviceAppeared, Subject: c.MAC, MAC: c.MAC, IP: ip, Interface: c.Interface})
		case !p.Present:
			d.Returned = append(d.Returned, c.MAC)
		default:
			if p.IP != "" && ip != "" && p.IP != ip {
				add(EventDraft{Kind: EventDeviceIPChanged, Subject: c.MAC, MAC: c.MAC, IP: ip, Interface: c.Interface,
					Details: Details("old_ip", p.IP)})
			}
			if p.Interface != "" && c.Interface != "" && p.Interface != c.Interface &&
				!(IsWirelessInterface(p.Interface) && IsWirelessInterface(c.Interface)) {
				add(EventDraft{Kind: EventDevicePortChanged, Subject: c.MAC, MAC: c.MAC, IP: ip, Interface: c.Interface,
					Details: Details("old_interface", p.Interface)})
			}
		}
	}
	for _, p := range prev {
		if seen[p.MAC] || p.Local {
			continue
		}
		if now.Sub(p.LastPresent) >= goneAfter {
			add(EventDraft{Kind: EventDeviceGone, Subject: p.MAC, MAC: p.MAC, IP: p.IP, Interface: p.Interface})
		}
	}
	return d
}

// ---- События роутера по сведениям сеанса ----

// Rebooted — аптайм уменьшился по сравнению с прежним: роутер перезагружался.
func Rebooted(prev, next *int64) bool { return prev != nil && next != nil && *next < *prev }

// UnsafeServices — службы RouterOS, включение которых считается небезопасным (событие router_service_exposed).
var UnsafeServices = []string{"telnet", "ftp", "www", "api", "api-ssl"}

// ExposedServices разбирает раздел «services» (JSON `{"services":[{"name":…,"disabled":bool}]}`) и возвращает набор
// включённых небезопасных служб. ok=false — данных нет или они не разобрались (тогда сравнения не делаются).
func ExposedServices(data []byte) (map[string]bool, bool) {
	if len(data) == 0 {
		return nil, false
	}
	var v struct {
		Services []struct {
			Name     string `json:"name"`
			Disabled bool   `json:"disabled"`
		} `json:"services"`
	}
	if err := json.Unmarshal(data, &v); err != nil || v.Services == nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, s := range v.Services {
		for _, u := range UnsafeServices {
			if s.Name == u && !s.Disabled {
				out[u] = true
			}
		}
	}
	return out, true
}

// Действия аудита опроса, событий и выгрузок. В записи — идентификатор роутера (поле machine_id), числа и виды выгрузок,
// без адресов, названий устройств и значений.
const (
	ActionRouterPoll            = "router_poll"
	ActionRouterPollEnable      = "router_poll_enable"
	ActionRouterPollDisable     = "router_poll_disable"
	ActionRouterPollerResume    = "router_poller_resume"
	ActionRouterPollerEnable    = "router_poller_enable"
	ActionRouterPollerDisable   = "router_poller_disable"
	ActionRouterEventAck        = "router_event_ack"
	ActionRouterExport          = "router_export"
	ActionRouterHaltedByBreaker = "router_poller_halted"
)

// Эндпоинты, меняющие данные (имя в метриках и отпечатке запроса).
const (
	OpEnableRoutersPolling  Operation = "enableRoutersPolling"
	OpDisableRoutersPolling Operation = "disableRoutersPolling"
	OpResumeRoutersPoller   Operation = "resumeRoutersPoller"
	OpEnableRoutersPoller   Operation = "enableRoutersPoller"
	OpDisableRoutersPoller  Operation = "disableRoutersPoller"
	OpAckRouterEvent        Operation = "ackRouterEvent"
	OpAckRouterEventsBatch  Operation = "ackRouterEventsBatch"
)

// Состояния планировщика.
const (
	PollerOff     = "off"
	PollerRunning = "running"
	PollerHalted  = "halted"
	// HaltAuthBreaker — причина остановки: общий предохранитель (несколько роутеров с отказом входа за короткое окно).
	HaltAuthBreaker = "auth_failed_breaker"
)

// PollerState — состояние планировщика, хранящееся в базе (останавливается ли он предохранителем и когда был цикл).
type PollerState struct {
	Halted       bool
	HaltedReason string
	HaltedAt     *time.Time
	LastCycleAt  *time.Time
	NetworkIssue bool
}
