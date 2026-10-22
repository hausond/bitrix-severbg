package docs

import (
	"strings"
	"unicode"
)

func isCyrillic(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }

// latinToCyrillic — латинские буквы, которые OCR путает с кириллицей
// (одинаковое начертание). Применяется только при сравнении.
var latinToCyrillic = map[rune]rune{
	'a': 'а', 'b': 'в', 'c': 'с', 'e': 'е', 'h': 'н', 'k': 'к', 'm': 'м',
	'o': 'о', 'p': 'р', 't': 'т', 'x': 'х', 'y': 'у', 'u': 'и', 'r': 'г', 'n': 'п',
}

// normalizeSpace схлопывает любые пробельные символы в один пробел.
func normalizeSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// foldRune приводит букву к виду для сравнения: нижний регистр, ё→е, й→и
// (OCR их часто путает), латинские двойники → кириллица.
func foldRune(r rune) rune {
	r = unicode.ToLower(r)
	switch r {
	case 'ё':
		return 'е'
	case 'й':
		return 'и'
	}
	if c, ok := latinToCyrillic[r]; ok {
		return c
	}
	return r
}

// NormalizeWord — слово для сравнения: только буквы и цифры, foldRune.
func NormalizeWord(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(foldRune(r))
		}
	}
	return b.String()
}

// NormalizeText — текст для поиска ключевых слов: нижний регистр, ё→е,
// пробелы схлопнуты. Латиница не трогается (в выписке есть латинские коды).
func NormalizeText(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, "ё", "е")
	return normalizeSpace(s)
}

// Levenshtein — расстояние редактирования по рунам.
func Levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// fuzzyEqual — слова совпадают с допуском maxDist правок, но не больше
// четверти длины слова (короткие имена должны совпадать точнее).
func fuzzyEqual(a, b string, maxDist int) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	n := max(len([]rune(a)), len([]rune(b)))
	allowed := min(maxDist, n/4)
	return Levenshtein(a, b) <= allowed
}
