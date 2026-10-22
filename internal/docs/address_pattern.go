package docs

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// houseAnchorRe — «д. 12», «дом 12», «зд. 3», «д.№5»: опора для поиска адреса
// по шаблону (текст после NormalizeText).
var houseAnchorRe = regexp.MustCompile(`(?:^|[\s,(])(?:д|дом|зд|здание)\.?\s*№?\s*\d`)

// addressHeadCuts — что отделяет адрес от предыдущего текста: подписи полей и
// соседние атрибуты объекта.
var addressHeadCuts = append([]string{":", "местоположение", "адрес", "данные отсутствуют", "объект недвижимости", "номер"}, addressStops...)

// findAddressByPattern ищет адрес объекта без опоры на подпись поля: вокруг
// каждого «д. N» берётся окно текста, слева обрезается по ближайшей подписи
// или атрибуту, затем отбрасываются части (по запятым) до первой, похожей на
// элемент адреса (регион, населённый пункт, улица, индекс). Возвращает самый
// полный адрес и его оценку (addressScore).
func findAddressByPattern(t string) (Address, int) {
	best, bestScore := Address{}, 0
	for _, loc := range houseAnchorRe.FindAllStringIndex(t, -1) {
		anchor := loc[0]
		start := runeStart(t, max(0, anchor-250))
		pre := t[start:anchor]
		cut := 0
		for _, st := range addressHeadCuts {
			if j := strings.LastIndex(pre, st); j >= 0 && j+len(st) > cut {
				cut = j + len(st)
			}
		}
		pre = trimAddressHead(pre[cut:])
		if pre == "" {
			continue // перед «д. N» нет ни улицы, ни населённого пункта
		}
		post := t[anchor:runeStart(t, min(len(t), loc[1]+80))]
		post = cutAtStops(post, addressStops, 120)
		a := ParseAddress(pre + post)
		if a.Street == "" {
			continue
		}
		if score := addressScore(a); score > bestScore {
			best, bestScore = a, score
		}
	}
	return best, bestScore
}

// trimAddressHead отбрасывает части (по запятым) до первой, в которой есть
// слово-тип элемента адреса или почтовый индекс.
func trimAddressHead(s string) string {
	parts := strings.Split(s, ",")
	for i, p := range parts {
		for _, t := range tokenizeAddress(p) {
			if regionWords[t.text] || cityWords[t.text] || streetWords[t.text] != "" || postcodeRe.MatchString(t.text) {
				return strings.Join(parts[i:], ",")
			}
		}
	}
	return ""
}

// runeStart сдвигает байтовую позицию назад к началу руны.
func runeStart(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}
