package docs

import (
	"strings"
	"unicode"
)

// Person — ФИО в разобранном виде. Значения — как в источнике (не нормализованы).
type Person struct {
	Last, First, Middle string
}

// IsZero — ФИО пустое.
func (p Person) IsZero() bool { return p.Last == "" && p.First == "" && p.Middle == "" }

// String — «Фамилия Имя Отчество» без пустых частей. Содержит ПДн — не выводить.
func (p Person) String() string {
	var parts []string
	for _, s := range []string{p.Last, p.First, p.Middle} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// tokens — нормализованные слова ФИО (двойная фамилия через дефис — одно слово).
func (p Person) tokens() []string {
	var out []string
	for _, s := range []string{p.Last, p.First, p.Middle} {
		out = append(out, nameTokens(s)...)
	}
	return out
}

// nameTokens режет строку на нормализованные слова ФИО. Инициалы («И.»)
// остаются однобуквенными словами.
func nameTokens(s string) []string {
	f := func(r rune) bool { return !(unicode.IsLetter(r) || r == '-') }
	var out []string
	for _, w := range strings.FieldsFunc(s, f) {
		if w = NormalizeWord(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// joinParticles присоединяет частицы отчества («оглы», «кызы») к предыдущему
// слову: «ильхам оглы» → «ильхамоглы» (так же склеивается отчество паспорта).
func joinParticles(words []string) []string {
	var out []string
	for _, w := range words {
		if nameParticles[w] && len(out) > 0 {
			out[len(out)-1] += w
			continue
		}
		out = append(out, w)
	}
	return out
}

// stripParticle убирает частицу в конце склеенного отчества: «ильхамоглы» →
// «ильхам» (в одном документе частицу пишут, в другом — нет).
func stripParticle(w string) string {
	for _, p := range []string{"оглы", "кызы", "угли", "улы", "кизи", "гызы"} {
		if len(w) > len(p)+2 && strings.HasSuffix(w, p) {
			return strings.TrimSuffix(w, p)
		}
	}
	return w
}

// ParsePerson разбирает «Фамилия Имя Отчество» (отчество может быть из двух
// слов: «Оглы», «Кызы» присоединяются к нему).
func ParsePerson(s string) Person {
	words := strings.FieldsFunc(s, func(r rune) bool { return !(unicode.IsLetter(r) || r == '-' || r == '.') })
	var p Person
	switch len(words) {
	case 0:
	case 1:
		p.Last = words[0]
	case 2:
		p.Last, p.First = words[0], words[1]
	default:
		p.Last, p.First, p.Middle = words[0], words[1], strings.Join(words[2:], " ")
	}
	return p
}

// NameMatch — результат сравнения ФИО.
type NameMatch int

const (
	NameMismatch NameMatch = iota
	NameInitials           // фамилия совпала, имя/отчество — только инициалами
	NamePartial            // все слова второй стороны совпали, но их меньше трёх
	NameFull               // фамилия, имя и отчество (если есть у обоих) совпали
)

func (m NameMatch) String() string {
	switch m {
	case NameFull:
		return "совпадает"
	case NamePartial:
		return "совпадает частично"
	case NameInitials:
		return "совпадает по инициалам"
	}
	return "не совпадает"
}

// Matched — совпадение достаточное для автоматического решения.
func (m NameMatch) Matched() bool { return m == NameFull }

// MatchPerson сравнивает ФИО из паспорта (ref) с ФИО из другого источника
// (other — строка в произвольном порядке слов: «Иванов Иван Иванович»,
// «Иван Иванов», «Иванов И. И.»). maxDist — допуск правок на слово.
//
// NameFull — если совпали фамилия и имя, а отчество совпало или отсутствует
// у одной из сторон; другие слова у other — несовпадение.
func MatchPerson(ref Person, other string, maxDist int) NameMatch {
	last, first, middle := nameTokens(ref.Last), nameTokens(ref.First), nameTokens(ref.Middle)
	words := joinParticles(nameTokens(other))
	if len(words) == 0 || len(last) == 0 {
		return NameMismatch
	}
	refParts := []string{strings.Join(last, ""), strings.Join(first, ""), strings.Join(middle, "")}

	// Каждое слово other сопоставляем с одной частью ФИО паспорта.
	used := [3]bool{}
	initials := false
	for _, w := range words {
		matched := false
		for i, part := range refParts {
			if used[i] || part == "" {
				continue
			}
			if len([]rune(w)) == 1 {
				if []rune(part)[0] == []rune(w)[0] && i > 0 {
					used[i], matched, initials = true, true, true
					break
				}
				continue
			}
			if fuzzyEqual(w, part, maxDist) || fuzzyEqual(w, strings.ReplaceAll(part, "-", ""), maxDist) ||
				i == 2 && fuzzyEqual(stripParticle(w), stripParticle(part), maxDist) {
				used[i], matched = true, true
				break
			}
		}
		if !matched {
			return NameMismatch
		}
	}
	switch {
	case initials && used[0]:
		return NameInitials
	case used[0] && used[1] && (used[2] || refParts[2] == "" || len(words) == 2):
		if !used[2] && refParts[2] != "" {
			return NamePartial // у other нет отчества
		}
		return NameFull
	}
	return NamePartial
}

// PartDistances — диагностика без ПДн: для фамилии, имени и отчества ref —
// наименьшее расстояние Левенштейна до слов other и длина части ref.
// -1 — части нет. По этим числам подбираются допуски, не глядя на сами ФИО.
func PartDistances(ref Person, other string) (dist [3]int, length [3]int) {
	words := nameTokens(other)
	for i, part := range []string{ref.Last, ref.First, ref.Middle} {
		p := strings.Join(nameTokens(part), "")
		dist[i], length[i] = -1, len([]rune(p))
		if p == "" {
			continue
		}
		for _, w := range words {
			if d := Levenshtein(p, w); dist[i] < 0 || d < dist[i] {
				dist[i] = d
			}
		}
	}
	return dist, length
}

// mrzToCyrillic — таблица кодирования кириллицы в MRZ внутреннего паспорта РФ
// (буквы без латинского аналога записываются цифрами).
var mrzToCyrillic = map[rune]rune{
	'A': 'А', 'B': 'Б', 'V': 'В', 'G': 'Г', 'D': 'Д', 'E': 'Е', '2': 'Ё', 'J': 'Ж',
	'Z': 'З', 'I': 'И', 'Q': 'Й', 'K': 'К', 'L': 'Л', 'M': 'М', 'N': 'Н', 'O': 'О',
	'P': 'П', 'R': 'Р', 'S': 'С', 'T': 'Т', 'U': 'У', 'F': 'Ф', 'H': 'Х', 'C': 'Ц',
	'3': 'Ч', '4': 'Ш', 'W': 'Щ', 'X': 'Ъ', 'Y': 'Ы', '9': 'Ь', '6': 'Э', '7': 'Ю', '8': 'Я',
}

// PersonFromMRZ достаёт ФИО из первой строки MRZ внутреннего паспорта РФ
// (PNRUSФАМИЛИЯ<<ИМЯ<ОТЧЕСТВО<<<…). ok=false — строка не того вида.
func PersonFromMRZ(mrz string) (Person, bool) {
	line := strings.ToUpper(strings.TrimSpace(strings.Split(strings.ReplaceAll(mrz, "\r", ""), "\n")[0]))
	line = strings.ReplaceAll(line, " ", "")
	if !strings.HasPrefix(line, "PNRUS") || len(line) < 10 {
		return Person{}, false
	}
	body := strings.TrimRight(line[5:], "<")
	lastRaw, rest, ok := strings.Cut(body, "<<")
	if !ok {
		return Person{}, false
	}
	decode := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if c, ok := mrzToCyrillic[r]; ok {
				b.WriteRune(c)
			} else if r == '<' {
				b.WriteRune(' ')
			} else {
				return ""
			}
		}
		return strings.TrimSpace(b.String())
	}
	parts := strings.Split(rest, "<")
	var nonEmpty []string
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	p := Person{Last: decode(lastRaw)}
	if len(nonEmpty) > 0 {
		p.First = decode(nonEmpty[0])
	}
	if len(nonEmpty) > 1 {
		p.Middle = decode(strings.Join(nonEmpty[1:], "<"))
	}
	if p.Last == "" || p.First == "" {
		return Person{}, false
	}
	return p, true
}
