package requests

import (
	"regexp"
	"strings"
	"unicode"
)

// quoteReplacer сводит все виды кавычек к обычной двойной: в названиях сделок
// встречаются и «ёлочки», и "прямые", и “лапки”.
var quoteReplacer = strings.NewReplacer(
	"«", `"`, "»", `"`,
	"“", `"`, "”", `"`, "„", `"`, "‟", `"`,
	"″", `"`, "＂", `"`,
)

// NormalizeTitle готовит строку к сравнению: нижний регистр, единые кавычки,
// любые пробельные символы (включая неразрывный пробел) схлопнуты в один пробел.
func NormalizeTitle(s string) string {
	s = quoteReplacer.Replace(strings.ToLower(s))
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// testTagRe — метка тестовой сделки в конце названия («… [ТЕСТ ipeye-access]»).
// Она не часть названия формы: в ней бывают слова, по которым распознаются формы
// («ipeye»), поэтому перед сравнением метка отбрасывается.
var testTagRe = regexp.MustCompile(`\s*\[тест[^\]]*\]\s*$`)

// HasTestTag сообщает, что название оканчивается меткой тестовой сделки.
func HasTestTag(title string) bool { return testTagRe.MatchString(NormalizeTitle(title)) }

// TitleMatcher проверяет, что название содержит ВСЕ заданные подстроки
// без учёта регистра и вида кавычек.
type TitleMatcher struct {
	needles []string
}

// NewTitleMatcher создаёт фильтр. Пустые подстроки игнорируются;
// фильтр без подстрок пропускает любое название.
func NewTitleMatcher(substrings []string) TitleMatcher {
	var m TitleMatcher
	for _, s := range substrings {
		if n := NormalizeTitle(s); n != "" {
			m.needles = append(m.needles, n)
		}
	}
	return m
}

// Match сообщает, подходит ли название.
func (m TitleMatcher) Match(title string) bool {
	t := testTagRe.ReplaceAllString(NormalizeTitle(title), "")
	for _, n := range m.needles {
		if !strings.Contains(t, n) {
			return false
		}
	}
	return true
}
