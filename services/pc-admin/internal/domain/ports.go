package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Пределы снимка портов: ответ машины — чужие данные, им нельзя доверять.
const (
	// MaxPortItems — предел слушающих точек на машину; остальное отбрасывается (Truncated).
	MaxPortItems = 5000
	// MaxPortServices — предел числа служб одного процесса в записи.
	MaxPortServices = 30
	// MaxPortMachines — предел ответа «на каких машинах слушается порт».
	MaxPortMachines = 2000
)

// ErrBadPorts — ответ ports_listening не разобран или не прошёл проверку.
var ErrBadPorts = errors.New("ответ ports_listening не разобран")

// Протоколы портов.
const (
	ProtoTCP = "tcp"
	ProtoUDP = "udp"
)

// Область, в которой слушается порт.
const (
	ScopeAll      = "all"      // 0.0.0.0 или :: — все интерфейсы
	ScopeLoopback = "loopback" // только локально
	ScopeSpecific = "specific" // конкретный адрес
)

// PortEntry — слушающая точка. PID, командная строка и путь процесса не собираются и не хранятся.
type PortEntry struct {
	Protocol string
	Address  string
	Port     int
	// Process — имя процесса без пути и расширения.
	Process string
	// Services — службы процесса (у svchost их может быть несколько), упорядочены.
	Services []string
}

// Scope возвращает область порта по адресу.
func (e PortEntry) Scope() string { return ScopeOf(e.Address) }

// ScopeOf возвращает область порта по адресу: all, loopback или specific.
func ScopeOf(address string) string {
	a, err := netip.ParseAddr(address)
	switch {
	case err != nil:
		return ScopeSpecific
	case a.IsUnspecified():
		return ScopeAll
	case a.IsLoopback():
		return ScopeLoopback
	}
	return ScopeSpecific
}

// PortInventory — разобранный снимок портов одной машины.
type PortInventory struct {
	Items     []PortEntry
	Truncated bool
}

// PortsState и FirewallState — состояние сохранённого снимка, как у списка ПО.
type (
	PortsState    = SoftwareState
	FirewallState = SoftwareState
)

// flexStrings принимает JSON-строку или массив строк: PowerShell сворачивает массив из одного элемента.
type flexStrings []string

func (f *flexStrings) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*f = flexStrings{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*f = many
	return nil
}

type rawPorts struct {
	Items []struct {
		Proto    string      `json:"proto"`
		Address  string      `json:"address"`
		Port     int         `json:"port"`
		Process  string      `json:"process"`
		Services flexStrings `json:"services"`
	} `json:"items"`
}

// ParsePortsListening разбирает вывод ports_listening: JSON в одной строке (возможны BOM и
// предшествующие строки — берётся последняя непустая). Записи с неверным протоколом, портом
// вне 1–65535, непонятным адресом или без имени процесса пропускаются; дубли (протокол, адрес,
// порт) убираются; текст чистится от управляющих символов; служб не больше MaxPortServices.
// Больше MaxPortItems записей — лишние отбрасываются, Truncated = true. Текст ошибки не
// содержит кусков вывода машины.
func ParsePortsListening(out []byte) (PortInventory, error) {
	line := lastLine(out)
	if len(line) == 0 {
		return PortInventory{}, fmt.Errorf("%w: пустой вывод", ErrBadPorts)
	}
	var raw rawPorts
	if err := json.Unmarshal(line, &raw); err != nil {
		return PortInventory{}, fmt.Errorf("%w: не JSON", ErrBadPorts)
	}
	if raw.Items == nil {
		return PortInventory{}, fmt.Errorf("%w: нет списка", ErrBadPorts)
	}
	type key struct {
		proto, addr string
		port        int
	}
	seen := make(map[key]struct{}, len(raw.Items))
	items := make([]PortEntry, 0, len(raw.Items))
	for _, r := range raw.Items {
		proto := strings.ToLower(strings.TrimSpace(r.Proto))
		addr, ok := normalizeAddress(r.Address)
		process := cleanProcessName(r.Process)
		if (proto != ProtoTCP && proto != ProtoUDP) || r.Port < 1 || r.Port > 65535 || !ok || process == "" {
			continue
		}
		k := key{proto, addr, r.Port}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		items = append(items, PortEntry{Protocol: proto, Address: addr, Port: r.Port, Process: process,
			Services: cleanServices(r.Services)})
	}
	SortPorts(items)
	inv := PortInventory{Items: items}
	if len(items) > MaxPortItems {
		inv.Items, inv.Truncated = items[:MaxPortItems], true
	}
	return inv, nil
}

// normalizeAddress приводит адрес к каноническому виду без идентификатора зоны.
func normalizeAddress(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return a.Unmap().String(), true
}

// cleanProcessName чистит имя процесса и убирает суффикс «.exe».
func cleanProcessName(s string) string {
	s = cleanText(s)
	if len(s) > 4 && strings.EqualFold(s[len(s)-4:], ".exe") {
		s = s[:len(s)-4]
	}
	return s
}

func cleanServices(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = cleanText(s)
		if s == "" {
			continue
		}
		if _, dup := seen[strings.ToLower(s)]; dup {
			continue
		}
		seen[strings.ToLower(s)] = struct{}{}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	if len(out) > MaxPortServices {
		out = out[:MaxPortServices]
	}
	return out
}

// SortPorts упорядочивает записи: порт, протокол, адрес.
func SortPorts(items []PortEntry) {
	sort.Slice(items, func(i, j int) bool { return lessPort(items[i], items[j]) })
}

func lessPort(a, b PortEntry) bool {
	if a.Port != b.Port {
		return a.Port < b.Port
	}
	if a.Protocol != b.Protocol {
		return a.Protocol < b.Protocol
	}
	return a.Address < b.Address
}

// PortFilter — фильтры списка портов; пустое поле — без фильтра.
type PortFilter struct {
	Protocol string
	Scope    string
	// Query — уже в нижнем регистре (см. TextQuery).
	Query string
}

// MatchPort — запись подходит под фильтр. Подстрока ищется в имени процесса, именах служб и номере порта.
func MatchPort(e PortEntry, f PortFilter) bool {
	switch {
	case f.Protocol != "" && e.Protocol != f.Protocol:
		return false
	case f.Scope != "" && e.Scope() != f.Scope:
		return false
	case f.Query == "":
		return true
	case strings.Contains(strings.ToLower(e.Process), f.Query), strings.Contains(strconv.Itoa(e.Port), f.Query):
		return true
	}
	for _, s := range e.Services {
		if strings.Contains(strings.ToLower(s), f.Query) {
			return true
		}
	}
	return false
}

// PortMachine — машина, на которой слушается порт. Ответственный сюда не входит.
type PortMachine struct {
	ID       string
	Name     string
	IP       string
	Group    *string
	Protocol string
	Address  string
	Port     int
	Process  string
}

// Scope возвращает область порта.
func (m PortMachine) Scope() string { return ScopeOf(m.Address) }

// TextQuery приводит поисковую подстроку к виду для сравнения (как SoftwareQuery): без пробелов
// по краям, в нижнем регистре; nil — без фильтра, пустая строка и длиннее 200 символов — ошибка.
func TextQuery(q *string) (string, error) { return SoftwareQuery(q) }

// ValidProtocol проверяет протокол из параметра запроса.
func ValidProtocol(p string) bool { return p == ProtoTCP || p == ProtoUDP }

// ValidScope проверяет область из параметра запроса.
func ValidScope(s string) bool { return s == ScopeAll || s == ScopeLoopback || s == ScopeSpecific }

// ValidPort проверяет номер порта.
func ValidPort(p int) bool { return p >= 1 && p <= 65535 }

// ProcessNameOK — имя процесса пригодно для передачи скрипту: до 100 символов, буквы, цифры и « _.()+-».
func ProcessNameOK(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > 100 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" _.()+-", r) {
			return false
		}
	}
	return strings.TrimSpace(s) == s
}

// ServiceNameOK — имя службы пригодно для передачи скрипту: до 80 символов из «A–Z a–z 0–9 _ . $ -».
// Подстановочные символы (* ? [ ]) не допускаются: имя ищется точным совпадением.
func ServiceNameOK(s string) bool {
	if s == "" || len(s) > 80 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == '$', r == '-':
		default:
			return false
		}
	}
	return true
}
