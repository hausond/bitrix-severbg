package domain

import (
	"encoding/base64"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Источники сбора данных с роутера (шаг 10.18b).
const (
	SourceDHCP     = "dhcp"
	SourceARP      = "arp"
	SourceBridge   = "bridge"
	SourceNeighbor = "neighbor"
)

// Состояния источника в прогоне сбора.
const (
	// SourceOK — источник отработал (пустой ответ — тоже ok).
	SourceOK = "ok"
	// SourceUnavailable — роутер не знает такой команды: источник считается пустым, это не ошибка.
	SourceUnavailable = "unavailable"
	// SourceFailed — настоящая ошибка (таймаут, обрыв, слишком большой вывод, отказ в правах).
	SourceFailed = "failed"
)

// Итог прогона сбора.
const (
	// CollectOK — все источники отработали, снимок заменён.
	CollectOK = "ok"
	// CollectPartial — часть источников упала, прежний снимок цел.
	CollectPartial = "partial"
	// CollectFailed — не удалось подключиться или войти, либо не отработал ни один источник; прежний снимок цел.
	CollectFailed = "failed"
)

// Действия аудита сбора. В записи — только id роутера, итог и числа.
const (
	ActionRouterCollect     = "router_collect"
	ActionRouterCollectBulk = "router_collect_bulk"
)

// Эндпоинты сбора (имя в метриках и отпечатке запроса).
const (
	OpCollectRouter       Operation = "collectRouter"
	OpCollectRoutersBatch Operation = "collectRoutersBatch"
)

// Пределы данных одного роутера.
const (
	// DefaultMaxRouterClients — предел устройств на роутер по умолчанию (PC_ADMIN_ROUTER_MAX_CLIENTS).
	DefaultMaxRouterClients = 10000
	// MaxRouterNeighbors — предел соседей на роутер: лишние отбрасываются (truncated).
	MaxRouterNeighbors = 2000
	// MaxRouterTextRunes — предел длины текстового поля, пришедшего с роутера.
	MaxRouterTextRunes = 120
	// MinMACFragmentLen и MinHostnameQueryLen — минимальная длина строки поиска.
	MinMACFragmentLen   = 4
	MinHostnameQueryLen = 3
	maxClientQueryLen   = 64
)

// Признаки источников устройства.
var clientSourceOrder = []string{SourceDHCP, SourceARP, SourceBridge}

// ValidClientSource — источник годится как фильтр списка устройств.
func ValidClientSource(s string) bool {
	for _, v := range clientSourceOrder {
		if v == s {
			return true
		}
	}
	return false
}

// RawLease — запись DHCP-аренды как её разобрали из вывода роутера (MAC уже нормализован).
type RawLease struct {
	Address  string
	MAC      string
	Hostname string
	// Comment — comment аренды (название устройства из Winbox); пусто, если не запрашивался или не задан.
	Comment string
	Status  string
	// LastSeenRaw — поле last-seen как есть («3s», «never»).
	LastSeenRaw string
	// LastSeenSecs — сколько секунд назад клиент был виден; nil — не разобрано или «never».
	LastSeenSecs *int64
	Dynamic      bool
	Disabled     bool
}

// RawARP — запись ARP.
type RawARP struct {
	Address   string
	MAC       string
	Interface string
	Status    string
	// Complete — флаг C (запись complete).
	Complete bool
	Invalid  bool
	Dynamic  bool
	Disabled bool
}

// RawBridgeHost — запись таблицы хостов моста.
type RawBridgeHost struct {
	MAC       string
	Interface string
	VID       *int
	// Local — собственный интерфейс роутера (флаг L).
	Local    bool
	Invalid  bool
	Disabled bool
}

// RawNeighbor — запись /ip neighbor.
type RawNeighbor struct {
	MAC       string
	Address   string
	Identity  string
	Platform  string
	Board     string
	Version   string
	Interface string
}

// RawSnapshot — разобранные записи всех четырёх источников одного сбора.
type RawSnapshot struct {
	Leases    []RawLease
	ARP       []RawARP
	Bridge    []RawBridgeHost
	Neighbors []RawNeighbor
}

// RouterClient — устройство за роутером, объединённое по MAC.
type RouterClient struct {
	MAC          string
	LeaseAddress string
	ARPAddress   string
	IPMismatch   bool
	// Hostname — только при StoreHostnames; иначе пусто.
	Hostname    string
	DHCPStatus  string
	DHCPDynamic bool
	ARPStatus   string
	Interface   string
	VID         *int
	// Sources — в каких источниках устройство видно (dhcp, arp, bridge) в стабильном порядке.
	Sources         []string
	Active          bool
	LastSeenRouter  string
	IsRouterIface   bool
	FirstSeenAt     time.Time
	LastCollectedAt time.Time
	// Present — устройство есть в последнем снимке; GoneAt — когда его впервые не нашлось (только у Present == false).
	Present bool
	GoneAt  *time.Time
	// DHCPHostname и LeaseComment — имя хоста и комментарий аренды по отдельности (только для необязательных колонок
	// выгрузки; Hostname — название для показа). Пусто, пока хранение имён выключено.
	DHCPHostname string
	LeaseComment string
}

// RouterNeighbor — сосед роутера.
type RouterNeighbor struct {
	MAC       string
	Address   string
	Identity  string
	Platform  string
	Board     string
	Version   string
	Interface string
}

// RouterSnapshot — снимок устройств и соседей роутера для записи в базу.
type RouterSnapshot struct {
	Clients   []RouterClient
	Neighbors []RouterNeighbor
	// Truncated — устройств или соседей оказалось больше предела: лишние отброшены.
	Truncated bool
}

// CountClients возвращает число устройств без собственных интерфейсов роутера и число активных среди них.
func (s RouterSnapshot) CountClients() (total, active int) {
	for _, c := range s.Clients {
		if c.IsRouterIface {
			continue
		}
		total++
		if c.Active {
			active++
		}
	}
	return total, active
}

// SourceReport — итог одного источника в прогоне.
type SourceReport struct {
	Source       string
	Status       string
	ErrorCode    string
	Records      int
	ParseSkipped int
}

// CollectRun — последний прогон сбора роутера (хранится один на роутер).
type CollectRun struct {
	RouterID   string
	Result     string
	ErrorCode  string
	StartedAt  time.Time
	FinishedAt time.Time
	Sources    []SourceReport
	// ParseSkipped — всего неразобранных строк по источникам.
	ParseSkipped int
	Truncated    bool
	// SnapshotAt — время снимка, лежащего в базе (последнего удачного сбора); nil — снимка нет.
	SnapshotAt *time.Time
	// Clients, ActiveClients, Neighbors — размеры снимка, лежащего в базе.
	Clients       int
	ActiveClients int
	Neighbors     int
}

// RouterCollectSave — что записать одной транзакцией по итогам сбора: итог проверки связи (состояние роутера),
// прогон и, если все источники отработали, новый снимок (nil — прежний остаётся).
type RouterCollectSave struct {
	Outcome  RouterCheckOutcome
	Run      CollectRun
	Snapshot *RouterSnapshot
	// Sections — разделы данных роутера (шаг 10.19a), если сеанс их собирал: каждый заменяется независимо от остальных.
	Sections []RouterSectionSave
	// Poll — итоги опроса планировщиком (шаг 10.18c): расписание и снимок конфигурации; nil — сбор по запросу человека.
	Poll *PollSave
}

// PollSave — то, что опрос по расписанию записывает вместе со сбором одной транзакцией.
type PollSave struct {
	// Profiles — профили, выполненные в сеансе.
	Profiles PollProfiles
	// NextDue и Failures — расписание после этого сеанса (число неудач подряд, 0 после успеха).
	NextDue  time.Time
	Failures int
	// SuppressUnreachable — алерт router_unreachable не создаётся (сетевая проблема на нашей стороне).
	SuppressUnreachable bool
	// Config — снимок конфигурации сеанса (reason scheduled); nil — конфигурация не снималась или не получена.
	Config *ConfigSave
}

// MergeOptions — параметры объединения.
type MergeOptions struct {
	StoreHostnames bool
	MaxClients     int
	Now            time.Time
}

// completeARPStatus — статусы ARP, при которых запись считается рабочей (флаг complete в RouterOS).
var completeARPStatus = map[string]bool{"reachable": true, "stale": true, "delay": true, "probe": true, "permanent": true}

// ARPComplete — запись ARP рабочая: complete и не failed/incomplete/invalid, не отключена.
func ARPComplete(a RawARP) bool {
	if a.Disabled || a.Invalid {
		return false
	}
	st := strings.ToLower(a.Status)
	if st == "failed" || st == "incomplete" {
		return false
	}
	return a.Complete || completeARPStatus[st]
}

// arpStatusLabel — статус ARP для показа: invalid по флагу, иначе значение роутера, иначе complete по флагу.
func arpStatusLabel(a RawARP) string {
	switch {
	case a.Invalid:
		return "invalid"
	case a.Status != "":
		return strings.ToLower(a.Status)
	case a.Complete:
		return "complete"
	}
	return ""
}

type clientAcc struct {
	mac                    string
	lease                  *RawLease
	arp                    *RawARP
	bridge                 *RawBridgeHost
	local                  bool
	leaseActive, arpActive bool
	bridgeActive           bool
	sources                map[string]bool
}

func leaseRank(l RawLease) int {
	r := 0
	if !l.Disabled {
		r += 2
	}
	if strings.EqualFold(l.Status, "bound") {
		r++
	}
	return r
}

func arpRank(a RawARP) int {
	r := 0
	if !a.Disabled {
		r += 4
	}
	if ARPComplete(a) {
		r += 2
	}
	if !a.Invalid {
		r++
	}
	return r
}

// MergeSnapshot объединяет записи источников по MAC в устройства и соседей. Правило активности — эвристическое:
// active, если выполняется любое из условий (отключённые записи не считаются): ARP рабочая; MAC есть в хостах моста и
// это не собственный интерфейс; аренда bound и last-seen свежее activeWindow (его применил разбор, см.
// RawLease.LastSeenSecs и FreshWindow). Устройства упорядочены по MAC; сверх MaxClients — Truncated.
func MergeSnapshot(raw RawSnapshot, fresh time.Duration, o MergeOptions) RouterSnapshot {
	accs := map[string]*clientAcc{}
	get := func(mac string) *clientAcc {
		a := accs[mac]
		if a == nil {
			a = &clientAcc{mac: mac, sources: map[string]bool{}}
			accs[mac] = a
		}
		return a
	}
	for i := range raw.Leases {
		l := raw.Leases[i]
		a := get(l.MAC)
		a.sources[SourceDHCP] = true
		if a.lease == nil || leaseRank(l) > leaseRank(*a.lease) {
			a.lease = &l
		}
		if !l.Disabled && strings.EqualFold(l.Status, "bound") && l.LastSeenSecs != nil &&
			time.Duration(*l.LastSeenSecs)*time.Second <= fresh {
			a.leaseActive = true
		}
	}
	for i := range raw.ARP {
		r := raw.ARP[i]
		a := get(r.MAC)
		a.sources[SourceARP] = true
		if a.arp == nil || arpRank(r) > arpRank(*a.arp) {
			a.arp = &r
		}
		if ARPComplete(r) {
			a.arpActive = true
		}
	}
	for i := range raw.Bridge {
		b := raw.Bridge[i]
		a := get(b.MAC)
		a.sources[SourceBridge] = true
		if b.Local {
			a.local = true
			if a.bridge == nil {
				a.bridge = &b
			}
			continue
		}
		if a.bridge == nil || a.bridge.Local {
			a.bridge = &b
		}
		if !b.Disabled && !b.Invalid {
			a.bridgeActive = true
		}
	}

	clients := make([]RouterClient, 0, len(accs))
	for _, a := range accs {
		clients = append(clients, buildClient(a, o))
	}
	sort.Slice(clients, func(i, j int) bool { return clients[i].MAC < clients[j].MAC })
	neighbors, nTrunc := mergeNeighbors(raw.Neighbors)
	snap := RouterSnapshot{Clients: clients, Neighbors: neighbors, Truncated: nTrunc}
	max := o.MaxClients
	if max <= 0 {
		max = DefaultMaxRouterClients
	}
	if len(snap.Clients) > max {
		snap.Clients, snap.Truncated = snap.Clients[:max], true
	}
	return snap
}

func buildClient(a *clientAcc, o MergeOptions) RouterClient {
	c := RouterClient{MAC: a.mac, IsRouterIface: a.local, FirstSeenAt: o.Now, LastCollectedAt: o.Now, Present: true}
	for _, s := range clientSourceOrder {
		if a.sources[s] {
			c.Sources = append(c.Sources, s)
		}
	}
	if a.lease != nil {
		c.LeaseAddress = a.lease.Address
		c.DHCPStatus = strings.ToLower(a.lease.Status)
		c.DHCPDynamic = a.lease.Dynamic
		c.LastSeenRouter = a.lease.LastSeenRaw
		if o.StoreHostnames {
			c.DHCPHostname = SanitizeRouterText(a.lease.Hostname)
			c.LeaseComment = SanitizeRouterText(a.lease.Comment)
			// Название из комментария аренды важнее host-name, который сообщает само устройство.
			if name := SanitizeRouterText(a.lease.Comment); name != "" {
				c.Hostname = name
			} else {
				c.Hostname = SanitizeRouterText(a.lease.Hostname)
			}
		}
	}
	if a.arp != nil {
		c.ARPAddress = a.arp.Address
		c.ARPStatus = arpStatusLabel(*a.arp)
		c.Interface = a.arp.Interface
	}
	if a.bridge != nil {
		if a.bridge.Interface != "" {
			c.Interface = a.bridge.Interface
		}
		c.VID = a.bridge.VID
	}
	c.IPMismatch = c.LeaseAddress != "" && c.ARPAddress != "" && c.LeaseAddress != c.ARPAddress
	c.Active = a.arpActive || a.bridgeActive || a.leaseActive
	return c
}

func neighborKey(n RawNeighbor) string { return n.MAC + "|" + n.Interface }

func mergeNeighbors(in []RawNeighbor) ([]RouterNeighbor, bool) {
	seen := map[string]bool{}
	out := make([]RouterNeighbor, 0, len(in))
	for _, n := range in {
		k := neighborKey(n)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, RouterNeighbor{MAC: n.MAC, Address: n.Address, Identity: SanitizeRouterText(n.Identity),
			Platform: SanitizeRouterText(n.Platform), Board: SanitizeRouterText(n.Board),
			Version: SanitizeRouterText(n.Version), Interface: SanitizeRouterText(n.Interface)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MAC != out[j].MAC {
			return out[i].MAC < out[j].MAC
		}
		return out[i].Interface < out[j].Interface
	})
	if len(out) > MaxRouterNeighbors {
		return out[:MaxRouterNeighbors], true
	}
	return out, false
}

// SanitizeRouterText приводит текст, пришедший с роутера, к безопасному виду: валидный UTF-8, без управляющих
// символов, обрезан по пробелам и до MaxRouterTextRunes. Значение — недоверенная строка из сети.
func SanitizeRouterText(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxRouterTextRunes {
		s = string([]rune(s)[:MaxRouterTextRunes])
	}
	return s
}

// NormalizeMAC приводит MAC к виду AA:BB:CC:DD:EE:FF: двенадцать шестнадцатеричных цифр, разделители «:» или «-» (или
// без них), любой регистр. Остальное — не MAC.
func NormalizeMAC(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !macRe.MatchString(s) {
		return "", false
	}
	hex := strings.ToUpper(strings.NewReplacer(":", "", "-", "").Replace(s))
	var b strings.Builder
	for i := 0; i < 12; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(hex[i : i+2])
	}
	return b.String(), true
}

var macRe = regexp.MustCompile(`^(?:[0-9A-Fa-f]{12}|[0-9A-Fa-f]{2}(?:[:-][0-9A-Fa-f]{2}){5})$`)

// MACKey — MAC без разделителей в верхнем регистре (для поиска по фрагменту).
func MACKey(mac string) string { return strings.ReplaceAll(mac, ":", "") }

// ClientSearch — разобранная строка поиска устройств; любое из заполненных полей даёт совпадение.
type ClientSearch struct {
	// MACFragment — шестнадцатеричные цифры верхним регистром (от 4 до 12), без разделителей.
	MACFragment string
	// IPPrefix — начало IPv4-адреса.
	IPPrefix string
	// Hostname — подстрока имени хоста в нижнем регистре (от 3 символов).
	Hostname string
}

// IsZero — условий поиска нет.
func (c ClientSearch) IsZero() bool {
	return c.MACFragment == "" && c.IPPrefix == "" && c.Hostname == ""
}

// ClientQueryError — строка поиска не годится (ответ 422). Значение строки в ошибку не попадает.
type ClientQueryError struct{ Reason string }

func (e *ClientQueryError) Error() string { return "q: " + e.Reason }

var (
	ipPrefixRe = regexp.MustCompile(`^\d{1,3}(\.\d{0,3}){1,3}$`)
	hexOnlyRe  = regexp.MustCompile(`^[0-9A-Fa-f]+$`)
)

// ParseClientSearch разбирает строку поиска: начало IP (цифры и точки), фрагмент MAC (от 4 шестнадцатеричных цифр,
// «:» и «-» допускаются) и подстрока имени хоста (от 3 символов). Не подошло ни одно условие — *ClientQueryError.
func ParseClientSearch(q string) (ClientSearch, error) {
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) > maxClientQueryLen {
		return ClientSearch{}, &ClientQueryError{Reason: "слишком длинная строка поиска"}
	}
	var out ClientSearch
	if ipPrefixRe.MatchString(q) {
		out.IPPrefix = q
		return out, nil
	}
	hex := strings.NewReplacer(":", "", "-", "").Replace(q)
	if len(hex) >= MinMACFragmentLen && len(hex) <= 12 && hexOnlyRe.MatchString(hex) {
		out.MACFragment = strings.ToUpper(hex)
	}
	if utf8.RuneCountInString(q) >= MinHostnameQueryLen {
		out.Hostname = strings.ToLower(q)
	}
	if out.IsZero() {
		return ClientSearch{}, &ClientQueryError{Reason: "слишком короткая строка поиска: нужен фрагмент MAC от 4 шестнадцатеричных цифр, начало IP-адреса или часть имени хоста от 3 символов"}
	}
	return out, nil
}

// ClientCursor разбирает и собирает курсор списков устройств: «id роутера|MAC» последней записи страницы.
type ClientCursor struct {
	RouterID string
	MAC      string
}

// Encode возвращает непрозрачную строку курсора.
func (c ClientCursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.RouterID + "|" + c.MAC))
}

// ParseClientCursor разбирает курсор; nil и пустая строка — первая страница.
func ParseClientCursor(cursor *string) (ClientCursor, error) {
	if cursor == nil || *cursor == "" {
		return ClientCursor{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*cursor)
	bad := &FieldError{Field: "cursor", Reason: "курсор не распознан"}
	if err != nil {
		return ClientCursor{}, bad
	}
	id, mac, ok := strings.Cut(string(raw), "|")
	if !ok || (id != "" && !ValidMachineID(id)) {
		return ClientCursor{}, bad
	}
	if _, valid := NormalizeMAC(mac); !valid {
		return ClientCursor{}, bad
	}
	return ClientCursor{RouterID: id, MAC: mac}, nil
}
