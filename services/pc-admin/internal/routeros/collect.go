package routeros

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Команды сбора устройств (шаг 10.18b). Как и команды проверки связи — константы без параметров, только print. Список
// колонок задан явно (proplist): поле comment не запрашивается и на сервис не приходит — кроме аренд DHCP при
// PC_ADMIN_ROUTER_COLLECT_LEASE_COMMENTS=true (название устройства, которое в Winbox вписано в комментарий аренды). Форматы вывода RouterOS 6 и 7
// отличаются мелочами — разбор терпим к обоим, но каждый вариант команды помечен «проверить на живом роутере».
const (
	cmdDHCP = "/ip dhcp-server lease print terse without-paging proplist=address,mac-address,host-name,status,last-seen,dynamic,disabled"
	// cmdDHCPComment — то же с comment аренды; при отказе роутера пробуется cmdDHCP.
	cmdDHCPComment = "/ip dhcp-server lease print terse without-paging proplist=address,mac-address,host-name,comment,status,last-seen,dynamic,disabled"

	// ARP: колонка status есть не во всех версиях — при отказе команды пробуем вариант без неё.
	cmdARP      = "/ip arp print terse without-paging proplist=address,mac-address,interface,status,complete,invalid,dynamic,disabled"
	cmdARPPlain = "/ip arp print terse without-paging proplist=address,mac-address,interface,complete,invalid,dynamic,disabled"

	// Хосты моста: колонка vid есть не во всех версиях.
	cmdBridge      = "/interface bridge host print terse without-paging proplist=mac-address,on-interface,vid,local,invalid,disabled"
	cmdBridgePlain = "/interface bridge host print terse without-paging proplist=mac-address,on-interface,local,invalid,disabled"

	cmdNeighbor      = "/ip neighbor print terse without-paging proplist=mac-address,address,identity,platform,board,version,interface"
	cmdNeighborPlain = "/ip neighbor print terse without-paging proplist=mac-address,address,identity,platform,version,interface"
)

// SourceCommands — команды источников сбора в порядке выполнения: для каждого источника список вариантов (следующий
// пробуется, только если предыдущий отвергнут роутером).
var SourceCommands = sourceSpecs{
	{domain.SourceDHCP, []string{cmdDHCP}},
	{domain.SourceARP, []string{cmdARP, cmdARPPlain}},
	{domain.SourceBridge, []string{cmdBridge, cmdBridgePlain}},
	{domain.SourceNeighbor, []string{cmdNeighbor, cmdNeighborPlain}},
}

type sourceSpecs []struct {
	Source string
	Cmds   []string
}

// sourcesFor — команды источников с учётом настроек: при leaseComments у аренд DHCP первым пробуется вариант с comment.
func sourcesFor(leaseComments bool) sourceSpecs {
	if !leaseComments {
		return SourceCommands
	}
	out := make(sourceSpecs, len(SourceCommands))
	copy(out, SourceCommands)
	for i := range out {
		if out[i].Source == domain.SourceDHCP {
			out[i].Cmds = append([]string{cmdDHCPComment}, out[i].Cmds...)
		}
	}
	return out
}

// Значения по умолчанию для сбора.
const (
	DefaultCollectTimeout   = 60 * time.Second
	DefaultCollectMaxOutput = 4 << 20
)

// CollectResult — итог одного сбора.
type CollectResult struct {
	Result
	Raw     domain.RawSnapshot
	Sources []domain.SourceReport
	// Sections — разделы данных роутера (только у Refresh).
	Sections []domain.RouterSectionSave
}

// Collector собирает данные с роутера. Реализация — Client. При ошибке подключения или сведений о роутере возвращает
// *Error; ошибки отдельных источников — в Sources, не в error.
type Collector interface {
	Collect(ctx context.Context, t Target) (CollectResult, error)
	// Refresh — тот же сеанс плюс разделы данных роутера (шаг 10.19a).
	Refresh(ctx context.Context, t Target) (CollectResult, error)
}

var _ Collector = (*Client)(nil)

// Collect: один SSH-вход, сведения о роутере (как при проверке связи) и по одной команде чтения на источник, все в
// одном сеансе. Общий срок — CollectTimeout, общий предел вывода — CollectMaxOutput. Источник, который упал, не
// прерывает остальные; ошибка подключения, входа или сведений о роутере — ошибка всего сбора.
func (c *Client) Collect(ctx context.Context, t Target) (CollectResult, error) {
	return c.collect(ctx, t, false)
}

// Refresh: всё, что делает Collect, и в том же сеансе — разделы данных роутера (SectionSpecs). Раздел, который упал,
// не прерывает остальные: он попадает в Sections с кодом ошибки. Срок — RefreshTimeout, предел вывода — RefreshMaxOutput.
func (c *Client) Refresh(ctx context.Context, t Target) (CollectResult, error) {
	return c.collect(ctx, t, true)
}

func (c *Client) collect(ctx context.Context, t Target, withSections bool) (CollectResult, error) {
	return c.collectWith(ctx, t, withSections, 0, nil)
}

// collectWith — сеанс сбора; after (если задан) выполняется в том же сеансе после источников и разделов, extra
// добавляется к сроку сеанса (на работу after).
func (c *Client) collectWith(ctx context.Context, t Target, withSections bool, extra time.Duration,
	after func(ctx context.Context, client *ssh.Client, out *CollectResult)) (CollectResult, error) {
	timeout, budget := c.cfg.CollectTimeout, c.cfg.CollectMaxOutput
	if withSections {
		timeout, budget = c.cfg.RefreshTimeout, c.cfg.RefreshMaxOutput
	}
	sctx, cancel := context.WithTimeout(ctx, timeout+extra)
	defer cancel()

	var out CollectResult
	client, err := c.connect(sctx, t, &out.Result)
	if err != nil {
		return out, err
	}
	defer client.Close()
	out.Authenticated = true
	stop := context.AfterFunc(sctx, func() { _ = client.Close() })
	defer stop()

	if err := c.identify(sctx, client, &out.Result); err != nil {
		return out, err
	}
	for _, src := range sourcesFor(c.cfg.LeaseComments) {
		rep := domain.SourceReport{Source: src.Source}
		if sctx.Err() != nil {
			rep.Status, rep.ErrorCode = domain.SourceFailed, string(CodeTimeout)
			out.Sources = append(out.Sources, rep)
			continue
		}
		text, used, serr := c.collectSource(sctx, client, src.Cmds, budget)
		budget -= used
		if serr != nil {
			rep.Status, rep.ErrorCode = domain.SourceFailed, string(serr.Code)
			if serr.Code == CodeCommandFailed && serr.unknown {
				rep.Status, rep.ErrorCode = domain.SourceUnavailable, ""
			}
			out.Sources = append(out.Sources, rep)
			continue
		}
		rep.Status = domain.SourceOK
		rep.Records, rep.ParseSkipped = parseSource(src.Source, text, &out.Raw)
		if src.Source == domain.SourceDHCP && !c.cfg.LeaseComments {
			// Комментарии не запрашивались; если роутер всё же вернул их, они не сохраняются.
			for i := range out.Raw.Leases {
				out.Raw.Leases[i].Comment = ""
			}
		}
		out.Sources = append(out.Sources, rep)
	}
	if withSections {
		out.Sections = c.collectSections(sctx, client, &budget)
	}
	if after != nil {
		after(sctx, client, &out)
	}
	return out, nil
}

// sourceError — отказ источника; unknown — роутер не знает команды (источник пуст, это не ошибка).
type sourceError struct {
	Code    Code
	unknown bool
}

// collectSource выполняет варианты команды источника по порядку. Возвращает очищенный вывод и сколько байт бюджета
// потрачено. Отказ роутера (ненулевой код выхода или текст ошибки RouterOS в выводе) — переход к следующему варианту;
// когда варианты кончились — unknown, если роутер ответил «нет такой команды», иначе command_failed.
func (c *Client) collectSource(ctx context.Context, client *ssh.Client, cmds []string, budget int) (string, int, *sourceError) {
	if budget <= 0 {
		return "", 0, &sourceError{Code: CodeOutputTooLarge}
	}
	used := 0
	unknown := true
	for _, cmd := range cmds {
		o, e, err := c.exec(ctx, client, cmd, budget-used)
		used += len(o) + len(e)
		var re *Error
		switch {
		case err == nil:
			text := CleanOutput(o)
			if kind := routerFailure(text); kind != failNone {
				unknown = unknown && kind == failUnknown
				continue
			}
			return text, used, nil
		case errors.As(err, &re) && re.Code == CodeCommandFailed:
			kind := routerFailure(CleanOutput(o) + "\n" + CleanOutput(e))
			unknown = unknown && (kind == failUnknown)
			continue
		case errors.As(err, &re):
			return "", used, &sourceError{Code: re.Code}
		default:
			return "", used, &sourceError{Code: CodeCommandFailed}
		}
	}
	return "", used, &sourceError{Code: CodeCommandFailed, unknown: unknown}
}

type failKind int

const (
	failNone failKind = iota
	// failUnknown — «нет такой команды» (другая версия RouterOS, пакет не установлен).
	failUnknown
	// failOther — отказ в правах или другая ошибка RouterOS.
	failOther
)

// routerFailure распознаёт текст ошибки RouterOS в выводе: роутер по ssh может ответить ошибкой с нулевым кодом
// выхода. Смотрим только начало первой строки: печатная таблица так не начинается.
func routerFailure(text string) failKind {
	for _, line := range strings.Split(text, "\n") {
		line = strings.ToLower(strings.TrimSpace(line))
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "bad command name"), strings.HasPrefix(line, "no such command"),
			strings.HasPrefix(line, "expected end of command"), strings.HasPrefix(line, "syntax error"),
			strings.HasPrefix(line, "input does not match any value"):
			return failUnknown
		case strings.HasPrefix(line, "failure:"), strings.HasPrefix(line, "not enough permissions"),
			strings.HasPrefix(line, "permission denied"), strings.HasPrefix(line, "error:"):
			return failOther
		}
		return failNone
	}
	return failNone
}

// parseSource разбирает вывод источника и дописывает записи в raw. Возвращает числа записей и пропущенных строк.
func parseSource(source, text string, raw *domain.RawSnapshot) (records, skipped int) {
	lines := splitRecords(text)
	for _, ln := range lines {
		switch source {
		case domain.SourceDHCP:
			if l, ok := parseLease(ln); ok {
				raw.Leases = append(raw.Leases, l)
				records++
				continue
			}
		case domain.SourceARP:
			if a, ok := parseARP(ln); ok {
				raw.ARP = append(raw.ARP, a)
				records++
				continue
			}
		case domain.SourceBridge:
			if b, ok := parseBridgeHost(ln); ok {
				raw.Bridge = append(raw.Bridge, b)
				records++
				continue
			}
		case domain.SourceNeighbor:
			if n, ok := parseNeighbor(ln); ok {
				raw.Neighbors = append(raw.Neighbors, n)
				records++
				continue
			}
		}
		skipped++
	}
	return records, skipped
}

// record — одна запись terse: флаги и пары «ключ=значение».
type record struct {
	flags string
	kv    map[string]string
}

func (r record) flag(c byte) bool { return strings.IndexByte(r.flags, c) >= 0 }

// yes — значение логическое «да» (yes/true) или флаг.
func (r record) yes(key string, flag byte) bool {
	switch strings.ToLower(r.kv[key]) {
	case "yes", "true":
		return true
	case "no", "false":
		return false
	}
	return flag != 0 && r.flag(flag)
}

// splitRecords выбирает из вывода записи terse. Заголовки таблицы («Flags: …», «Columns: …») пропускаются без
// подсчёта; остальные строки, не похожие на запись, возвращаются как пустая запись (она будет посчитана пропущенной).
func splitRecords(text string) []record {
	var out []record
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		if strings.HasPrefix(low, "flags:") || strings.HasPrefix(low, "columns:") {
			continue
		}
		if rec, ok := parseTerseLine(line); ok {
			out = append(out, rec)
		} else {
			out = append(out, record{})
		}
	}
	return out
}

var (
	flagsRe  = regexp.MustCompile(`^[A-Za-z]{1,8}$`)
	keyOnlyR = regexp.MustCompile(`^\.?[A-Za-z][A-Za-z0-9._-]*$`)
)

// parseTerseLine разбирает строку terse: «[номер] [флаги] ключ=значение …». Значения в кавычках могут содержать
// пробелы и экранирование, значения без кавычек заканчиваются пробелом: значение одного поля не может «подделать»
// другое. Строка без единой пары — не запись.
func parseTerseLine(line string) (record, bool) {
	rec := record{kv: map[string]string{}}
	i, n := 0, len(line)
	skipSpace := func() {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	// Номер записи.
	skipSpace()
	j := i
	for j < n && line[j] >= '0' && line[j] <= '9' {
		j++
	}
	if j > i && j < n && (line[j] == ' ' || line[j] == '\t') {
		i = j
	}
	skipSpace()
	// Флаги: слово из букв без «=».
	j = i
	for j < n && line[j] != ' ' && line[j] != '\t' && line[j] != '=' {
		j++
	}
	if j > i && j < n && line[j] != '=' && flagsRe.MatchString(line[i:j]) {
		// Слово без «=», следом пробел: это флаги.
		rec.flags = line[i:j]
		i = j
	}
	pairs := 0
	for {
		skipSpace()
		if i >= n {
			break
		}
		k := i
		for k < n && line[k] != '=' && line[k] != ' ' && line[k] != '\t' {
			k++
		}
		if k >= n || line[k] != '=' || !keyOnlyR.MatchString(line[i:k]) {
			// Посторонний токен: пропускаем до пробела.
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			continue
		}
		key := strings.ToLower(line[i:k])
		i = k + 1
		var val string
		if i < n && line[i] == '"' {
			val, i = readQuoted(line, i)
		} else {
			s := i
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			val = decodeHexEscapes(line[s:i])
		}
		if _, dup := rec.kv[key]; !dup {
			rec.kv[key] = limit(strings.TrimSpace(domain.SanitizeRouterText(val)), maxValueRunes)
		}
		pairs++
	}
	if pairs == 0 {
		return record{}, false
	}
	return rec, true
}

// readQuoted читает значение в кавычках начиная с открывающей кавычки; возвращает значение и позицию после закрывающей.
// Экранирование RouterOS: \" \\ \n \r \t \$ \? \_ и \XX (байт в шестнадцатеричном виде, так печатаются не-ASCII символы).
func readQuoted(s string, i int) (string, int) {
	i++ // открывающая кавычка
	var b []byte
	for i < len(s) {
		c := s[i]
		switch {
		case c == '"':
			return string(b), i + 1
		case c == '\\' && i+1 < len(s):
			nx := s[i+1]
			switch nx {
			case 'n':
				b = append(b, '\n')
			case 'r':
				b = append(b, '\r')
			case 't':
				b = append(b, '\t')
			case '_':
				b = append(b, ' ')
			case '"', '\\', '$', '?':
				b = append(b, nx)
			default:
				if i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
					v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
					b = append(b, byte(v))
					i += 3
					continue
				}
				b = append(b, nx)
			}
			i += 2
		default:
			b = append(b, c)
			i++
		}
	}
	return string(b), i
}

// decodeHexEscapes раскрывает в значении без кавычек только \XX (байт в шестнадцатеричном виде, так RouterOS может
// печатать не-ASCII символы); остальные обратные косые черты остаются как есть.
func decodeHexEscapes(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b = append(b, byte(v))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return string(b)
}

// decodeHostname раскрывает имя хоста, которое RouterOS 7 печатает в terse-выводе hex-парами для не-ASCII байт:
// «D09CD0BED0BDD0BED0B1D0BBD0BED0BA» → «Моноблок» (UTF-8), «ECEEEDEEE1EBEEEA» → «Моноблок» (Windows-1251).
// Обычные ASCII-имена не меняются; строка, которая раскодируется в непечатное, остаётся как есть — иначе имя вида «BEEF»
// превратилось бы в мусор. Кавычки и \XX разбираются раньше (parseRecord/readQuoted).
func decodeHostname(s string) string {
	if s == "" || !hasHexPair(s) {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if i+1 < len(s) && isHex(s[i]) && isHex(s[i+1]) {
			v, _ := strconv.ParseUint(s[i:i+2], 16, 8)
			b = append(b, byte(v))
			i += 2
			continue
		}
		b = append(b, s[i])
		i++
	}
	if t, ok := utf8Text(b); ok {
		return t
	}
	if t, ok := cp1251Text(b); ok {
		return t
	}
	return s
}

// utf8Text — байты как UTF-8: печатный текст с хотя бы одним не-ASCII символом.
func utf8Text(b []byte) (string, bool) {
	t := string(b)
	if !utf8.ValidString(t) || !printableText(t) || !hasNonASCII(t) {
		return "", false
	}
	return t, true
}

// cp1251Text — байты как Windows-1251 (так приходят имена с русских Windows). Берём только «словесные» строки:
// не меньше четырёх байт, все печатные, минимум три кириллические буквы (0xC0–0xFF). Иначе короткое ASCII-имя вроде
// «CAFE» или «DEADBEEF» превратилось бы в мусор.
func cp1251Text(b []byte) (string, bool) {
	if len(b) < 4 {
		return "", false
	}
	high, sb := 0, strings.Builder{}
	for _, c := range b {
		if c < 0x20 || c == 0x7F || c == 0x98 {
			return "", false
		}
		if c >= 0xC0 {
			high++
			sb.WriteRune(cp1251High[c-0x80])
			continue
		}
		if c >= 0x80 {
			sb.WriteRune(cp1251High[c-0x80])
			continue
		}
		sb.WriteByte(c)
	}
	if high < 3 || !printableText(sb.String()) {
		return "", false
	}
	return sb.String(), true
}

// cp1251High — Windows-1251 для байтов 0x80–0xFF.
var cp1251High = [128]rune{
	'Ђ', 'Ѓ', '‚', 'ѓ', '„', '…', '†', '‡', '€', '‰', 'Љ', '‹', 'Њ', 'Ќ', 'Ћ', 'Џ',
	'ђ', '‘', '’', '“', '”', '•', '–', '—', '\uFFFD', '™', 'љ', '›', 'њ', 'ќ', 'ћ', 'џ',
	'\u00A0', 'Ў', 'ў', 'Ј', '¤', 'Ґ', '¦', '§', 'Ё', '©', 'Є', '«', '¬', '\u00AD', '®', 'Ї',
	'°', '±', 'І', 'і', 'ґ', 'µ', '¶', '·', 'ё', '№', 'є', '»', 'ј', 'Ѕ', 'ѕ', 'ї',
	'А', 'Б', 'В', 'Г', 'Д', 'Е', 'Ж', 'З', 'И', 'Й', 'К', 'Л', 'М', 'Н', 'О', 'П',
	'Р', 'С', 'Т', 'У', 'Ф', 'Х', 'Ц', 'Ч', 'Ш', 'Щ', 'Ъ', 'Ы', 'Ь', 'Э', 'Ю', 'Я',
	'а', 'б', 'в', 'г', 'д', 'е', 'ж', 'з', 'и', 'й', 'к', 'л', 'м', 'н', 'о', 'п',
	'р', 'с', 'т', 'у', 'ф', 'х', 'ц', 'ч', 'ш', 'щ', 'ъ', 'ы', 'ь', 'э', 'ю', 'я',
}

// hasHexPair — есть ли в строке хотя бы одна hex-пара (иначе раскодировать нечего).
func hasHexPair(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if isHex(s[i]) && isHex(s[i+1]) {
			return true
		}
	}
	return false
}

// printableText — все символы печатные (управляющие и форматные — признак ложного раскодирования).
func printableText(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// hasNonASCII — раскодированное имя содержит хотя бы один не-ASCII символ (ради них раскодирование и делается).
func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 0x7F {
			return true
		}
	}
	return false
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// validIP возвращает адрес в каноническом виде; пустая строка и не-IP — "" (поле не заполнено).
func validIP(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return ""
	}
	return a.String()
}

func parseLease(r record) (domain.RawLease, bool) {
	mac, ok := domain.NormalizeMAC(r.kv["mac-address"])
	if !ok {
		return domain.RawLease{}, false
	}
	l := domain.RawLease{
		MAC:      mac,
		Address:  validIP(r.kv["address"]),
		Hostname: decodeHostname(r.kv["host-name"]),
		Comment:  r.kv["comment"],
		Status:   r.kv["status"],
		Dynamic:  r.yes("dynamic", 'D'),
		Disabled: r.yes("disabled", 'X'),
	}
	if ls := r.kv["last-seen"]; ls != "" {
		l.LastSeenRaw = limit(ls, 32)
		if secs, ok := ParseUptime(ls); ok {
			l.LastSeenSecs = &secs
		}
	}
	return l, true
}

func parseARP(r record) (domain.RawARP, bool) {
	mac, ok := domain.NormalizeMAC(r.kv["mac-address"])
	if !ok {
		return domain.RawARP{}, false
	}
	return domain.RawARP{
		MAC:       mac,
		Address:   validIP(r.kv["address"]),
		Interface: r.kv["interface"],
		Status:    r.kv["status"],
		Complete:  r.yes("complete", 'C'),
		Invalid:   r.yes("invalid", 'I'),
		Dynamic:   r.yes("dynamic", 'D'),
		Disabled:  r.yes("disabled", 'X'),
	}, true
}

func parseBridgeHost(r record) (domain.RawBridgeHost, bool) {
	mac, ok := domain.NormalizeMAC(r.kv["mac-address"])
	if !ok {
		return domain.RawBridgeHost{}, false
	}
	h := domain.RawBridgeHost{
		MAC:       mac,
		Interface: r.kv["on-interface"],
		Local:     r.yes("local", 'L'),
		Invalid:   r.yes("invalid", 'I'),
		Disabled:  r.yes("disabled", 'X'),
	}
	if v := r.kv["vid"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 4095 {
			h.VID = &n
		}
	}
	return h, true
}

func parseNeighbor(r record) (domain.RawNeighbor, bool) {
	mac, ok := domain.NormalizeMAC(r.kv["mac-address"])
	if !ok {
		return domain.RawNeighbor{}, false
	}
	// Адрес соседа может быть списком через запятую: берём первый.
	addr, _, _ := strings.Cut(r.kv["address"], ",")
	return domain.RawNeighbor{
		MAC:       mac,
		Address:   validIP(strings.TrimSpace(addr)),
		Identity:  r.kv["identity"],
		Platform:  r.kv["platform"],
		Board:     r.kv["board"],
		Version:   r.kv["version"],
		Interface: r.kv["interface"],
	}, true
}
