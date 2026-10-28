package docs

import (
	"strings"
	"unicode"
)

// FormParts — адресные поля заявки текстом (у списков — названия вариантов).
type FormParts struct {
	City string
	// Streets — несколько списков «Улица» (по городам); берётся первое непустое.
	Streets []string
	// Districts — списки «Микрорайон»; берётся первое непустое.
	Districts   []string
	House, Flat string
}

// placeholderValues — варианты списков-заглушки («новый», «новая»): не адрес.
var placeholderValues = map[string]bool{"новыи": true, "новая": true, "новое": true} // после NormalizeWord (й→и)

// IsFormPlaceholder — значение поля формы — заглушка списка, а не адрес.
func IsFormPlaceholder(s string) bool { return placeholderValues[NormalizeWord(s)] }

func formValue(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if IsFormPlaceholder(s) {
		return ""
	}
	return s
}

func firstFormValue(vs []string) string {
	for _, v := range vs {
		if v = formValue(v); v != "" {
			return v
		}
	}
	return ""
}

// FormAddress собирает адрес заявки из полей формы. Дом адресуется улицей или
// микрорайоном («мкр 17, д. 1/2»): микрорайон берётся, если улицы нет, а в
// городах districtCities (там дома нумеруются по микрорайонам) — и при
// выбранной улице: в форме оба списка видны всегда, и улицу там выбирают
// случайно. В остальных городах лишний выбор микрорайона игнорируется.
func FormAddress(p FormParts, districtCities []string, maxDist int) Address {
	city := formValue(p.City)
	street, district := firstFormValue(p.Streets), firstFormValue(p.Districts)
	if district != "" && (street == "" || districtCity(city, districtCities, maxDist)) {
		street = "мкр " + district
	}
	return AddressFromParts(city, street, p.House, p.Flat)
}

func districtCity(city string, cities []string, maxDist int) bool {
	name := AddressFromParts(city, "", "", "").City
	if name == "" {
		return false
	}
	for _, c := range cities {
		if namesEqual(name, AddressFromParts(c, "", "", "").City, maxDist) {
			return true
		}
	}
	return false
}

// homoglyphs — латинские буквы с кириллическим двойником по начертанию.
var homoglyphs = strings.NewReplacer(
	"A", "А", "B", "В", "C", "С", "E", "Е", "H", "Н", "K", "К", "M", "М", "O", "О", "P", "Р", "T", "Т", "X", "Х", "Y", "У",
	"a", "а", "b", "в", "c", "с", "e", "е", "h", "н", "k", "к", "m", "м", "o", "о", "p", "р", "t", "т", "x", "х", "y", "у",
)

// CyrillicNumber заменяет латинские буквы-двойники кириллицей в словах с
// цифрами — номерах домов, корпусов и микрорайонов («11B» → «11В», «1A» → «1А»).
// Слова без цифр не трогаются. Для сравнения то же делает foldRune.
func CyrillicNumber(s string) string {
	words := strings.Split(s, " ")
	for i, w := range words {
		if strings.IndexFunc(w, unicode.IsDigit) >= 0 {
			words[i] = homoglyphs.Replace(w)
		}
	}
	return strings.Join(words, " ")
}
