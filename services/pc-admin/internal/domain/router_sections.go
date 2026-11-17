package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Разделы данных роутера (шаг 10.19a): то, что показывает Winbox. Только чтение.
const (
	SectionInterfaces     = "interfaces"
	SectionAddresses      = "addresses"
	SectionRoutes         = "routes"
	SectionDHCP           = "dhcp"
	SectionFirewallFilter = "firewall_filter"
	SectionFirewallNAT    = "firewall_nat"
	SectionQueues         = "queues"
	SectionDNS            = "dns"
	SectionSystem         = "system"
	SectionUsers          = "users"
	SectionServices       = "services"
)

// SectionOrder — порядок разделов в ответах и в сеансе сбора.
var SectionOrder = []string{SectionInterfaces, SectionAddresses, SectionRoutes, SectionDHCP, SectionFirewallFilter,
	SectionFirewallNAT, SectionQueues, SectionDNS, SectionSystem, SectionUsers, SectionServices}

// ValidSection — известное имя раздела.
func ValidSection(s string) bool {
	for _, n := range SectionOrder {
		if n == s {
			return true
		}
	}
	return false
}

// Состояния раздела в ответах: ok — данные свежие; failed — раздела нет, последний сбор не удался; stale — последний
// сбор не удался, показаны данные прежнего удачного.
const (
	SectionOK     = "ok"
	SectionFailed = "failed"
	SectionStale  = "stale"
)

// MaxRouteRows — предел строк таблицы маршрутов в разделе (лишние отбрасываются с пометкой truncated).
const MaxRouteRows = 2000

// MaxSectionRows — предел строк остальных таблиц раздела.
const MaxSectionRows = 5000

// Действия аудита и эндпоинты чтения 10.19a. В аудит попадают id роутера, числа и коды, без значений.
const (
	ActionRouterRefresh        = "router_refresh"
	ActionRouterRefreshBulk    = "router_refresh_bulk"
	ActionRouterConfigSnapshot = "router_config_snapshot"
	ActionRouterConfigDownload = "router_config_download"
	ActionRouterLogView        = "router_log_view"

	OpRefreshRouter        Operation = "refreshRouter"
	OpRefreshRoutersBatch  Operation = "refreshRoutersBatch"
	OpSnapshotRouterConfig Operation = "snapshotRouterConfig"
)

// SectionData — данные раздела, разобранные в JSON: объект «часть → строки». Содержимое — недоверенный текст с
// роутера, прошедший SanitizeRouterText; комментарии у адресов клиентов, аренд, Wi-Fi и пользователей не запрашиваются.
type SectionData = json.RawMessage

// RouterSectionSave — раздел для записи.
type RouterSectionSave struct {
	Section string
	// OK — раздел собран; Data — JSON. Иначе ErrorCode — код ошибки (прежние данные остаются).
	OK        bool
	ErrorCode string
	Data      SectionData
}

// RouterSection — раздел роутера из базы.
type RouterSection struct {
	Section     string
	State       string
	ErrorCode   string
	CollectedAt time.Time
	// DataAt — время последних удачных данных (nil — данных нет).
	DataAt *time.Time
	Data   SectionData
}

// Причины снимка конфигурации.
const (
	ConfigReasonManual    = "manual"
	ConfigReasonScheduled = "scheduled"
	ConfigReasonPreChange = "pre-change"
	// ConfigReasonPostChange — снимок сразу после записи на роутер из панели: ожидаемое изменение не считается внешним.
	ConfigReasonPostChange = "post-change"
)

// Пределы истории конфигураций.
const (
	DefaultConfigKeep     = 20
	MaxConfigKeep         = 200
	DefaultConfigMaxBytes = 2 << 20
	MaxConfigMaxBytes     = 16 << 20
)

// ValidConfigReason — известная причина снимка.
func ValidConfigReason(s string) bool {
	return s == ConfigReasonManual || s == ConfigReasonScheduled || s == ConfigReasonPreChange || s == ConfigReasonPostChange
}

// ConfigSnapshot — версия конфигурации роутера. Content заполнен только при чтении конкретной версии.
type ConfigSnapshot struct {
	ID              int64
	RouterID        string
	TakenAt         time.Time
	LastCheckedAt   time.Time
	Reason          string
	Size            int
	SHA256          string
	ROSVersion      string
	Content         string
	PreviousSameHit bool
}

// ConfigSave — что записать: новая версия или отметка «конфиг не изменился».
type ConfigSave struct {
	Reason     string
	Content    string
	ROSVersion string
	// Keep — сколько последних версий оставить.
	Keep int
}

// NormalizeConfig приводит текст экспорта к стабильному виду для сравнения: без «\r», без пробелов в конце строк, без
// ведущих строк-комментариев «# …» (дата, версия, модель, серийный номер — они меняются при каждом экспорте) и без
// пустых строк в начале и конце.
func NormalizeConfig(text string) string {
	text = strings.ReplaceAll(text, "\r", "")
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	header := true
	for _, ln := range lines {
		ln = strings.TrimRight(ln, " \t")
		if header && (strings.HasPrefix(ln, "#") || strings.TrimSpace(ln) == "") {
			continue
		}
		header = false
		out = append(out, ln)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// DiffOp — вид строки диффа.
type DiffOp byte

// Виды строк диффа.
const (
	DiffEqual DiffOp = ' '
	DiffAdd   DiffOp = '+'
	DiffDel   DiffOp = '-'
)

// DiffLine — строка диффа.
type DiffLine struct {
	Op   DiffOp
	Text string
}

// ErrDiffTooLarge — версии отличаются слишком сильно для построчного сравнения.
var ErrDiffTooLarge = errors.New("версии отличаются слишком сильно для сравнения")

// maxDiffEdits — предел длины редакторского предписания (добавленных и удалённых строк вместе).
const maxDiffEdits = 2000

// DiffLines строит построчный дифф двух текстов (алгоритм Майерса; общие начало и конец отсекаются заранее).
// Возвращает все строки с пометкой; ErrDiffTooLarge — если различий больше maxDiffEdits.
func DiffLines(a, b string) ([]DiffLine, error) {
	x, y := splitLines(a), splitLines(b)
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	mid, err := myers(x[pre:len(x)-suf], y[pre:len(y)-suf])
	if err != nil {
		return nil, err
	}
	out := make([]DiffLine, 0, len(x)+len(y)-pre-suf)
	for _, s := range x[:pre] {
		out = append(out, DiffLine{DiffEqual, s})
	}
	out = append(out, mid...)
	for _, s := range x[len(x)-suf:] {
		out = append(out, DiffLine{DiffEqual, s})
	}
	return out, nil
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// myers — кратчайшее редакторское предписание между x и y.
func myers(x, y []string) ([]DiffLine, error) {
	n, m := len(x), len(y)
	switch {
	case n == 0 && m == 0:
		return nil, nil
	case n == 0:
		return ops(DiffAdd, y), nil
	case m == 0:
		return ops(DiffDel, x), nil
	}
	maxD := n + m
	if maxD > maxDiffEdits {
		maxD = maxDiffEdits
	}
	off := maxD + 1
	v := make([]int, 2*maxD+3)
	var trace [][]int
	found := -1
	for d := 0; d <= maxD && found < 0; d++ {
		cp := make([]int, len(v))
		copy(cp, v)
		trace = append(trace, cp)
		for k := -d; k <= d; k += 2 {
			var px int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				px = v[off+k+1]
			} else {
				px = v[off+k-1] + 1
			}
			py := px - k
			for px < n && py < m && x[px] == y[py] {
				px++
				py++
			}
			v[off+k] = px
			if px >= n && py >= m {
				found = d
				break
			}
		}
	}
	if found < 0 {
		return nil, ErrDiffTooLarge
	}
	// Восстановление пути.
	var rev []DiffLine
	px, py := n, m
	for d := found; d > 0; d-- {
		pv := trace[d]
		k := px - py
		var prevK int
		if k == -d || (k != d && pv[off+k-1] < pv[off+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := pv[off+prevK]
		prevY := prevX - prevK
		for px > prevX && py > prevY {
			px--
			py--
			rev = append(rev, DiffLine{DiffEqual, x[px]})
		}
		if px == prevX {
			py--
			rev = append(rev, DiffLine{DiffAdd, y[py]})
		} else {
			px--
			rev = append(rev, DiffLine{DiffDel, x[px]})
		}
	}
	for px > 0 && py > 0 {
		px--
		py--
		rev = append(rev, DiffLine{DiffEqual, x[px]})
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

func ops(op DiffOp, lines []string) []DiffLine {
	out := make([]DiffLine, len(lines))
	for i, s := range lines {
		out[i] = DiffLine{op, s}
	}
	return out
}

// DiffStat — число добавленных и удалённых строк.
func DiffStat(d []DiffLine) (added, removed int) {
	for _, l := range d {
		switch l.Op {
		case DiffAdd:
			added++
		case DiffDel:
			removed++
		}
	}
	return added, removed
}

// FormatDiff показывает дифф текстом: изменённые строки с префиксом «+ » и «- », вокруг — context неизменённых строк с
// префиксом «  », куски между ними — строка «@@ … @@». Одинаковые версии — пустая строка.
func FormatDiff(d []DiffLine, context int) string {
	keep := make([]bool, len(d))
	for i, l := range d {
		if l.Op == DiffEqual {
			continue
		}
		for j := max(0, i-context); j <= min(len(d)-1, i+context); j++ {
			keep[j] = true
		}
	}
	var b strings.Builder
	skipped := false
	for i, l := range d {
		if !keep[i] {
			skipped = true
			continue
		}
		if skipped {
			b.WriteString("@@\n")
			skipped = false
		}
		b.WriteByte(byte(l.Op))
		b.WriteByte(' ')
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// Журнал роутера (шаг 10.19a): не хранится, читается по запросу.
const (
	DefaultLogLines = 200
	MaxLogLines     = 1000
	maxLogLineRunes = 400
)

// logTopics — белый список тем фильтра журнала (значения идут в команду RouterOS).
var logTopics = map[string]bool{"system": true, "info": true, "error": true, "warning": true, "critical": true,
	"account": true, "firewall": true, "dhcp": true, "interface": true, "ssh": true, "wireless": true, "dns": true,
	"route": true, "ppp": true, "ipsec": true, "script": true, "caps": true, "bridge": true, "health": true}

// ValidLogTopic — тема из белого списка.
func ValidLogTopic(t string) bool { return logTopics[t] }

// LogTopics возвращает белый список тем (для контракта и интерфейса).
func LogTopics() []string {
	out := make([]string, 0, len(logTopics))
	for t := range logTopics {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// LogRequest — запрос журнала после проверки.
type LogRequest struct {
	Lines int
	Topic string
}

// NewLogRequest проверяет число строк (0 — по умолчанию) и тему (пусто — все).
func NewLogRequest(lines int, topic string) (LogRequest, error) {
	if lines == 0 {
		lines = DefaultLogLines
	}
	if lines < 1 || lines > MaxLogLines {
		return LogRequest{}, &FieldError{Field: "lines", Reason: fmt.Sprintf("ожидается число от 1 до %d", MaxLogLines)}
	}
	if topic != "" && !ValidLogTopic(topic) {
		return LogRequest{}, &FieldError{Field: "topic", Reason: "тема не из списка"}
	}
	return LogRequest{Lines: lines, Topic: topic}, nil
}

var logCtrlRe = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)

// CleanLogLine приводит строку журнала к безопасному виду: без управляющих символов, до 400 символов.
func CleanLogLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = logCtrlRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxLogLineRunes {
		s = string(r[:maxLogLineRunes])
	}
	return s
}
