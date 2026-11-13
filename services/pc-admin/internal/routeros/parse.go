// Package routeros — чтение данных с роутеров MikroTik по SSH (шаг 10.18a): жёсткий список команд только чтения,
// разбор их вывода и SSH-исполнитель проверки связи. Записи на роутерах здесь нет и быть не может: команды —
// константы, параметров у них нет, пользовательские значения в команду не попадают.
package routeros

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Команды чтения — единственные, которые сервис отправляет на роутер. Список жёсткий: добавить команду можно только
// правкой этого файла (и только print).
const (
	CmdIdentity    = "/system identity print"
	CmdResource    = "/system resource print"
	CmdRouterboard = "/system routerboard print"
)

// Commands — все команды проверки связи в порядке выполнения.
var Commands = []string{CmdIdentity, CmdResource, CmdRouterboard}

// Info — сведения о роутере из вывода команд.
type Info struct {
	Identity    string
	BoardName   string
	Model       string
	Version     string
	Uptime      int64
	HasUptime   bool
	Routerboard bool
}

const (
	maxValueRunes = 120
	maxVersionLen = 64
)

var (
	// ansiRe — управляющие последовательности терминала (CSI, OSC и одиночные), которые RouterOS может печатать даже
	// без pty.
	ansiRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")
	// kvLineRe — строка «ключ: значение» из print (RouterOS 6 и 7).
	kvLineRe = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9._-]*):[ \t]?(.*)$`)
	// terseKeyRe — начало пары «ключ=значение» в выводе terse (значение может содержать пробелы).
	terseKeyRe = regexp.MustCompile(`(?:^|\s)([A-Za-z][A-Za-z0-9._-]*)=`)
	// terseLineRe — строка terse: необязательный номер записи и флаги, затем «ключ=…».
	terseLineRe = regexp.MustCompile(`^\s*(?:\d+\s+)?(?:[A-Z]+\s+)?[A-Za-z][A-Za-z0-9._-]*=`)
	uptimeRe    = regexp.MustCompile(`^(?:(\d+)w)?(?:(\d+)d)?(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?(?:(\d+)ms)?$`)
	clockRe     = regexp.MustCompile(`^(?:(\d+)d\s*)?(\d+):(\d{2}):(\d{2})$`)
)

// CleanOutput убирает из вывода управляющие последовательности терминала, «\r» и прочие управляющие символы
// (кроме перевода строки и табуляции), невалидный UTF-8.
func CleanOutput(b []byte) string {
	s := strings.ToValidUTF8(string(b), "")
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r", "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f) {
			return r
		}
		return -1
	}, s)
}

// parseKV разбирает вывод print в карту «ключ → значение». Понимает вид «ключ: значение» и terse «ключ=значение»
// (в том числе строку с номером записи в начале). Повторные ключи — первое значение. Ключи в нижнем регистре.
func parseKV(out string) map[string]string {
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !terseLineRe.MatchString(line) {
			if m := kvLineRe.FindStringSubmatch(line); m != nil {
				put(kv, m[1], m[2])
			}
			continue
		}
		idx := terseKeyRe.FindAllStringSubmatchIndex(line, -1)
		for i, m := range idx {
			valStart := m[1]
			valEnd := len(line)
			if i+1 < len(idx) {
				valEnd = idx[i+1][0]
			}
			put(kv, line[m[2]:m[3]], line[valStart:valEnd])
		}
	}
	return kv
}

func put(kv map[string]string, k, v string) {
	k = strings.ToLower(k)
	if _, ok := kv[k]; ok {
		return
	}
	v = strings.TrimSpace(v)
	v = strings.Trim(v, `"`)
	kv[k] = v
}

// limit обрезает значение до n символов.
func limit(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ParseIdentity разбирает вывод `/system identity print`: имя роутера.
func ParseIdentity(out string) (string, bool) {
	name, ok := parseKV(out)["name"]
	if !ok || name == "" {
		return "", false
	}
	return limit(name, maxValueRunes), true
}

// ParseResource разбирает вывод `/system resource print`: версия RouterOS, название платы, время работы.
// Версия обязательна: без неё вывод не похож на ответ RouterOS.
func ParseResource(out string) (Info, bool) {
	kv := parseKV(out)
	ver, ok := kv["version"]
	if !ok || ver == "" {
		return Info{}, false
	}
	info := Info{Version: limit(ver, maxVersionLen), BoardName: limit(kv["board-name"], maxValueRunes)}
	if u, ok := ParseUptime(kv["uptime"]); ok {
		info.Uptime, info.HasUptime = u, true
	}
	return info, true
}

// ParseRouterboard разбирает вывод `/system routerboard print`: модель платы. На CHR и x86 RouterBOARD нет — тогда
// ok == false, это не ошибка.
func ParseRouterboard(out string) (model string, ok bool) {
	kv := parseKV(out)
	if rb := strings.ToLower(kv["routerboard"]); rb == "no" || rb == "false" {
		return "", false
	}
	if m := kv["model"]; m != "" {
		return limit(m, maxValueRunes), true
	}
	return "", false
}

// ParseUptime разбирает время работы RouterOS: «1w2d3h4m5s», «3d4h», «12h30m», «45s», «2d 03:04:05», «03:04:05».
func ParseUptime(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if m := clockRe.FindStringSubmatch(s); m != nil {
		return atoi(m[1])*86400 + atoi(m[2])*3600 + atoi(m[3])*60 + atoi(m[4]), true
	}
	m := uptimeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	return atoi(m[1])*604800 + atoi(m[2])*86400 + atoi(m[3])*3600 + atoi(m[4])*60 + atoi(m[5]), true
}

func atoi(s string) int64 {
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
