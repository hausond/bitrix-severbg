package docs

import (
	"strings"
	"unicode"
)

var translitTable = map[rune]string{'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "zh",
	'з': "z", 'и': "i", 'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s",
	'т': "t", 'у': "u", 'ф': "f", 'х': "h", 'ц': "c", 'ч': "ch", 'ш': "sh", 'щ': "sch", 'ъ': "", 'ы': "y", 'ь': "",
	'э': "e", 'ю': "yu", 'я': "ya"}

// Translit — кириллица латиницей в нижнем регистре («Единства» → «edinstva»):
// так сотрудники составляют логины IPEYE.
func Translit(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if t, ok := translitTable[r]; ok {
			b.WriteString(t)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FlatToken — номер квартиры для логина: латиница и цифры без пробелов и
// знаков («12 а» → «12a», «№ 45» → «45»). Пусто — квартиры нет.
func FlatToken(flat string) string {
	var b strings.Builder
	for _, r := range Translit(flat) {
		if r < unicode.MaxASCII && (unicode.IsDigit(r) || unicode.IsLetter(r)) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
