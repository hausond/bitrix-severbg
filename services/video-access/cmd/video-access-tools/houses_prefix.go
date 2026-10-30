package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Префиксы логинов домов. Логин жильца — префикс дома + "_kv" + квартира
// («test10_kv9012»), как уже принято в ЛК. Префикс дома берётся из существующих
// логинов его жильцов (самый частый в формате «…_kvN»), а для домов без логинов
// предлагается по тому же образцу: транслит улицы (4 буквы) + номер дома
// («6/1» → «6-1»), микрорайон — «MKR<номер>-<дом>» («мкр 99, д. 1/2» → «MKR99-1_2»);
// заглавными, как в ЛК («TEST10_kv9012»).
// Выводятся только префиксы (это дома) и количества — не логины.

var (
	kvLoginRe  = regexp.MustCompile(`(?i)^(.+?)_kv\d+[\p{L}]?$`)
	mkrLoginRe = regexp.MustCompile(`(?i)^(mkr\d+-\d+(?:_\d+)?)-\d+[\p{L}]?kv$`)
	leadRe     = regexp.MustCompile(`^([A-Za-z]+\d+)`)
)

// prefixRow — префикс дома.
type prefixRow struct {
	house   houses.House
	prefix  string
	source  string // «логины» | «логины (не _kv)» | «предложен» | «справочник»
	logins  int    // логинов жильцов дома
	matched int    // из них с этим префиксом
	kv      int    // из них в формате префикс_kvN
}

// loginCandidate — префикс из логина и в формате ли он «…_kvN».
func loginCandidate(login string) (string, bool) {
	if m := kvLoginRe.FindStringSubmatch(login); m != nil {
		return m[1], true
	}
	if m := mkrLoginRe.FindStringSubmatch(login); m != nil {
		return m[1], false
	}
	if m := leadRe.FindStringSubmatch(login); m != nil {
		return m[1], false
	}
	return "", false
}

// housePrefixes — префикс каждого дома справочника.
func housePrefixes(snap *ipeye.Snapshot, dir *houses.Directory) []prefixRow {
	type cand struct {
		n, kv    int
		spelling map[string]int
	}
	byHouse := map[string]map[string]*cand{}
	logins := map[string]int{}
	for _, u := range snap.Users {
		h, kind := loginHouse(u.Login, dir)
		if kind != "house" {
			continue
		}
		logins[h.ID]++
		p, kv := loginCandidate(u.Login)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if byHouse[h.ID] == nil {
			byHouse[h.ID] = map[string]*cand{}
		}
		c := byHouse[h.ID][key]
		if c == nil {
			c = &cand{spelling: map[string]int{}}
			byHouse[h.ID][key] = c
		}
		c.n++
		if kv {
			c.kv++
		}
		c.spelling[p]++
	}
	var rows []prefixRow
	used := map[string]string{} // префикс (нижний регистр) → id дома
	for _, h := range dir.Houses {
		row := prefixRow{house: h, logins: logins[h.ID]}
		if cs := byHouse[h.ID]; len(cs) > 0 {
			best, bestKey := (*cand)(nil), ""
			for k, c := range cs {
				if best == nil || c.kv > best.kv || c.kv == best.kv && (c.n > best.n || c.n == best.n && k < bestKey) {
					best, bestKey = c, k
				}
			}
			spelling, n := bestKey, 0
			for s, k := range best.spelling {
				if k > n || k == n && s < spelling {
					spelling, n = s, k
				}
			}
			row.prefix, row.matched, row.kv = spelling, best.n, best.kv
			row.source = "логины"
			if best.kv == 0 {
				row.source = "логины (не _kv)"
			}
		}
		if row.prefix == "" && h.LoginPrefix != "" {
			row.prefix, row.source = h.LoginPrefix, "справочник"
		}
		if row.prefix == "" {
			row.prefix, row.source = proposePrefix(h), "предложен"
		}
		key := strings.ToLower(row.prefix)
		if other, ok := used[key]; ok && other != h.ID {
			if c := cityToken(h.City); c != "" {
				row.prefix = c + "-" + row.prefix
				key = strings.ToLower(row.prefix)
			}
		}
		used[key] = h.ID
		rows = append(rows, row)
	}
	return rows
}

// proposePrefix — префикс по образцу существующих: транслит улицы (4 буквы) +
// номер дома; микрорайон — mkr<номер>-<дом с «_» вместо «/»>.
func proposePrefix(h houses.House) string {
	num := strings.ToLower(docs.Translit(strings.TrimSpace(h.House)))
	street := strings.ToLower(strings.TrimSpace(h.Street))
	if d, ok := strings.CutPrefix(street, "мкр "); ok {
		return strings.ToUpper("mkr" + docs.Translit(strings.TrimSpace(d)) + "-" + strings.ReplaceAll(num, "/", "_"))
	}
	word := ""
	for _, w := range strings.FieldsFunc(street, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 4 && !map[string]bool{"имени": true, "улица": true}[w] {
			word = w
			break
		}
	}
	if word == "" {
		word = street
	}
	t := []rune(docs.Translit(strings.ReplaceAll(word, " ", "")))
	if len(t) > 4 {
		t = t[:4]
	}
	return strings.ToUpper(string(t) + strings.ReplaceAll(num, "/", "-"))
}

// cityToken — 3 буквы транслита города (для различения одноимённых улиц).
func cityToken(city string) string {
	for _, w := range strings.Fields(strings.ToLower(city)) {
		w = strings.Trim(w, ".")
		if len([]rune(w)) >= 4 {
			t := []rune(docs.Translit(strings.ReplaceAll(w, "-", "")))
			return string(t[:min(3, len(t))])
		}
	}
	return ""
}

func isAlnumByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// flatRe — номер квартиры в шаблоне: цифры и, возможно, буква.
const flatRe = `[0-9]+[\p{L}]?`

// templateRegexp — шаблон логина с {flat} как регулярное выражение (без учёта регистра).
func templateRegexp(t string) *regexp.Regexp {
	before, after, _ := strings.Cut(t, houses.FlatPlaceholder)
	return regexp.MustCompile(`(?i)^` + regexp.QuoteMeta(before) + flatRe + regexp.QuoteMeta(after) + `$`)
}

// matchTemplates — логин подходит под один из шаблонов.
func matchTemplates(login string, templates []string) bool {
	for _, t := range templates {
		if strings.Count(t, houses.FlatPlaceholder) == 1 && templateRegexp(t).MatchString(login) {
			return true
		}
	}
	return false
}

var (
	kvAfterRe  = regexp.MustCompile(`(?i)^(.*kv[_-]?)([0-9]+[\p{L}]?)$`) // TEST10_kv9012, A_10_kv_9999
	kvBeforeRe = regexp.MustCompile(`(?i)^(.*?[_-]?)([0-9]+[\p{L}]?)([_-]?kv)$`)
)

// loginTemplate — шаблон логина: номер квартиры рядом с «kv» заменён на {flat}
// («TEST10_kv9012» → «TEST10_kv{flat}», «mkr99-1_2-9015kv» → «mkr99-1_2-{flat}kv»);
// "" — квартиры в логине нет («TESTZK_6-1-2P», «uch10_a»).
func loginTemplate(login string) string {
	if m := kvAfterRe.FindStringSubmatch(login); m != nil {
		return m[1] + houses.FlatPlaceholder
	}
	if m := kvBeforeRe.FindStringSubmatch(login); m != nil && m[1] != "" {
		// Номер перед «kv»: отделить его от префикса дома по последнему разделителю.
		return m[1] + houses.FlatPlaceholder + m[3]
	}
	return ""
}

var (
	restKvFirst = regexp.MustCompile(`(?i)^([_-]*kv[_-]?)([0-9]+[\p{L}]?)$`)
	restKvLast  = regexp.MustCompile(`(?i)^([_-]*)([0-9]+[\p{L}]?)([_-]?kv)$`)
)

// loginTemplateFor — шаблон логина с учётом префикса дома: номер квартиры
// начинается сразу после префикса («TESTA1<кв>_KV» → «TESTA1{flat}_KV», а не
// «TESTA{flat}_KV»). Логин не с префикса — как loginTemplate.
func loginTemplateFor(login, prefix string) string {
	if p := len(prefix); p > 0 && len(login) > p && strings.EqualFold(login[:p], prefix) {
		rest := login[p:]
		if m := restKvFirst.FindStringSubmatch(rest); m != nil {
			return login[:p] + m[1] + houses.FlatPlaceholder
		}
		if m := restKvLast.FindStringSubmatch(rest); m != nil {
			return login[:p] + m[1] + houses.FlatPlaceholder + m[3]
		}
		if !isAlnumByte(rest[0]) || len(rest) >= 2 && strings.EqualFold(rest[:2], "kv") {
			// Логин с префикса дома, но без квартиры («TESTA1_KV»): номер дома — не квартира.
			return ""
		}
	}
	return loginTemplate(login)
}

// templateRow — шаблоны логина дома.
type templateRow struct {
	house      houses.House
	templates  []string // основной (префикс + _kv{flat}) первым, затем фактические по частоте
	logins     int      // живых логинов жильцов дома
	recognized int      // из них узнаются выведенными шаблонами
	// inDir — узнаётся шаблонами, записанными в справочнике (то, по чему ищет сервис).
	inDir      int
	byTemplate map[string]int
}

// houseTemplates — шаблоны логина по фактическим логинам жильцов: основной
// «ПРЕФИКС_kv{flat}» и все другие форматы с номером квартиры.
func houseTemplates(snap *ipeye.Snapshot, dir *houses.Directory, prefixes []prefixRow) []templateRow {
	prefix := map[string]string{}
	for _, p := range prefixes {
		prefix[p.house.ID] = p.prefix
	}
	logins := map[string][]string{}
	for _, u := range snap.Users {
		if h, kind := loginHouse(u.Login, dir); kind == "house" {
			logins[h.ID] = append(logins[h.ID], u.Login)
		}
	}
	var rows []templateRow
	for _, h := range dir.Houses {
		main := prefix[h.ID] + "_kv" + houses.FlatPlaceholder
		count := map[string]int{} // нижний регистр → логинов
		spelling := map[string]string{}
		for _, l := range logins[h.ID] {
			if t := loginTemplateFor(l, prefix[h.ID]); t != "" {
				k := strings.ToLower(t)
				count[k]++
				if _, ok := spelling[k]; !ok {
					spelling[k] = t
				}
			}
		}
		row := templateRow{house: h, logins: len(logins[h.ID]), templates: []string{main}, byTemplate: map[string]int{}}
		var other []string
		for k := range count {
			if k != strings.ToLower(main) {
				other = append(other, k)
			}
		}
		sort.Slice(other, func(i, j int) bool {
			return count[other[i]] > count[other[j]] || count[other[i]] == count[other[j]] && other[i] < other[j]
		})
		for _, k := range other {
			row.templates = append(row.templates, spelling[k])
		}
		for _, l := range logins[h.ID] {
			for _, t := range row.templates {
				if matchTemplates(l, []string{t}) {
					row.recognized++
					row.byTemplate[t]++
					break
				}
			}
		}
		for _, l := range logins[h.ID] {
			if matchTemplates(l, h.LoginTemplates()) {
				row.inDir++
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func printTemplates(w io.Writer, rows []templateRow) {
	fmt.Fprintln(w, "\n== Шаблоны логина домов (поиск — по всем без учёта регистра, новый — по первому) ==")
	tw := newTable(w)
	fmt.Fprintln(tw, "  дом\tадрес\tшаблоны по логинам (узнаётся)\tлогинов жильцов\tузнаётся\tпо справочнику")
	for _, r := range rows {
		if r.logins == 0 && len(r.templates) == 1 {
			continue
		}
		var ts []string
		for _, t := range r.templates {
			ts = append(ts, fmt.Sprintf("%s (%d)", t, r.byTemplate[t]))
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%d\t%d\t%d\n", r.house.ID, houseLabel(r.house), strings.Join(ts, ", "), r.logins, r.recognized, r.inDir)
	}
	tw.Flush()
}

// writeLoginPrefixes записывает в справочник префиксы, найденные по логинам
// жильцов (предложенные — нет: их подтверждает владелец). Перед записью — копия.
func writeLoginPrefixes(w io.Writer, path string, dir *houses.Directory, rows []prefixRow, tpls []templateRow, withProposed bool) error {
	set := map[string]string{}
	for _, r := range rows {
		if strings.HasPrefix(r.source, "логины") || withProposed && r.source == "предложен" {
			set[r.house.ID] = r.prefix
		}
	}
	patterns := map[string][]string{}
	for _, t := range tpls {
		if len(t.templates) > 1 {
			patterns[t.house.ID] = t.templates
		}
	}
	hs := append([]houses.House(nil), dir.Houses...)
	changed := 0
	for i := range hs {
		if p, ok := set[hs[i].ID]; ok && hs[i].LoginPrefix != p {
			hs[i].LoginPrefix = p
			changed++
		}
		if p, ok := patterns[hs[i].ID]; ok && strings.Join(hs[i].LoginPatterns, "|") != strings.Join(p, "|") {
			hs[i].LoginPatterns = p
			changed++
		}
	}
	if changed == 0 {
		fmt.Fprintln(w, "login_prefix: менять нечего")
		return nil
	}
	backup := path + ".bak-" + time.Now().Format("20060102-150405")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(backup, data, 0o644); err != nil {
		return err
	}
	if err := config.SaveHouses(path, hs, dir.Ignored); err != nil {
		return err
	}
	fmt.Fprintf(w, "login_prefix и login_patterns: изменений %d; копия справочника — %s\n", changed, backup)
	return nil
}

func printPrefixes(w io.Writer, rows []prefixRow) {
	fmt.Fprintln(w, "\n== Префиксы логинов домов (логин = префикс + \"_kv\" + квартира) ==")
	tw := newTable(w)
	fmt.Fprintln(tw, "  дом\tадрес\tпрефикс\tисточник\tлогинов жильцов\tс этим префиксом\tиз них «_kvN»\tв справочнике")
	sort.SliceStable(rows, func(i, j int) bool {
		if (rows[i].logins > 0) != (rows[j].logins > 0) {
			return rows[i].logins > 0
		}
		return rows[i].house.ID < rows[j].house.ID
	})
	for _, r := range rows {
		cur := r.house.LoginPrefix
		if cur == "" {
			cur = "—"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n", r.house.ID, houseLabel(r.house), r.prefix, r.source, r.logins, r.matched, r.kv, cur)
	}
	tw.Flush()
}
