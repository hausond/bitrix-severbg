package docs

import "strings"

// Несовпадение заявителя с правообладателями: письмо жильцу «заявку подаёт
// собственник» уходит, только если ошибка распознавания исключена. Иначе —
// ReasonOwnerUncertain, заявку смотрит сотрудник.
//
// Правило (шаг 7.5):
//   - ФИО паспорта уверенно: напечатанное совпало с MRZ или с ФИО контакта сделки
//     (жилец сам вписал своё ФИО в форму) — два независимых источника;
//   - каждый правообладатель уверенно: ровно три слова (фамилия, имя, отчество), в
//     каждом не меньше двух букв, последнее — с окончанием отчества (-вич, -вна,
//     -ична, -оглы…). Обрывки и мусор OCR так не выглядят;
//   - явно разные: у каждого правообладателя близкой оказалась не больше чем одна
//     часть ФИО паспорта из трёх (фамилия, имя, отчество). Близко — расстояние
//     Левенштейна ≤ OwnerCloseDistance без учёта порядка слов, регистра и ё/е;
//     инициал совпадает с первой буквой. Две близкие части — это опечатка,
//     перепутанные имя и фамилия, смена фамилии (имя и отчество те же) или
//     родственник с тем же именем — решает сотрудник.
//
// Почему так: родственник собственника (жена, сын) совпадает с ним в лучшем случае
// фамилией — одна часть, это и есть типичный «не собственник». Ошибка OCR или
// опечатка оставляет близкими все три части, смена фамилии — две.

// OwnerCloseDistance — правок на слово, при которых часть ФИО считается «близкой».
const OwnerCloseDistance = 2

// OwnerSimilarity — сходство заявителя с ближайшим правообладателем (без ФИО:
// только числа и первые буквы фамилий для обезличенной проверки).
type OwnerSimilarity struct {
	// CloseParts — сколько частей ФИО паспорта (из PartsTotal) близки к словам
	// ближайшего правообладателя.
	CloseParts int
	PartsTotal int
	// Score — 0…1: средняя доля совпавших букв по частям ФИО паспорта.
	Score float64
	// Dist — расстояние до ближайшего слова: фамилия, имя, отчество (-1 — части нет).
	Dist [3]int
	// PassportConfident, OwnersConfident — ФИО распознаны уверенно (см. правило выше).
	PassportConfident bool
	OwnersConfident   bool
	// PassportInitial, OwnerInitial — первая буква фамилии из паспорта и у ближайшего
	// правообладателя (ПДн в минимальном объёме, как в MaskName).
	PassportInitial, OwnerInitial string
	Owners                        int
}

// ClearlyDifferent — ФИО явно разные: близка не больше чем одна часть.
func (s OwnerSimilarity) ClearlyDifferent() bool { return s.Owners > 0 && s.CloseParts <= 1 }

// Certain — несовпадение можно сообщить жильцу: обе стороны распознаны уверенно
// и явно разные.
func (s OwnerSimilarity) Certain() bool {
	return s.PassportConfident && s.OwnersConfident && s.ClearlyDifferent()
}

// CompareOwners считает сходство вариантов написания ФИО заявителя (паспорт, MRZ)
// с правообладателями; берётся ближайший правообладатель (больше близких частей,
// затем больший Score).
func CompareOwners(spellings []Person, owners []string, passportConfident bool) OwnerSimilarity {
	s := OwnerSimilarity{PassportConfident: passportConfident, Owners: len(owners), CloseParts: -1, Dist: [3]int{-1, -1, -1}}
	if len(spellings) > 0 {
		s.PassportInitial = firstLetter(spellings[0].Last)
	}
	s.OwnersConfident = len(owners) > 0
	for _, o := range owners {
		if !plausibleFullName(o) {
			s.OwnersConfident = false
		}
		words := joinParticles(nameTokens(o))
		for _, p := range spellings {
			close, total, score, dist := partSimilarity(p, words)
			if close > s.CloseParts || close == s.CloseParts && score > s.Score {
				s.CloseParts, s.PartsTotal, s.Score, s.Dist = close, total, score, dist
				s.OwnerInitial = firstLetter(o)
			}
		}
	}
	if s.CloseParts < 0 {
		s.CloseParts = 0
	}
	return s
}

// partSimilarity — для каждой части ФИО p ближайшее слово правообладателя.
func partSimilarity(p Person, words []string) (close, total int, score float64, dist [3]int) {
	for i, part := range []string{p.Last, p.First, p.Middle} {
		w := strings.Join(joinParticles(nameTokens(part)), "")
		dist[i] = -1
		if w == "" {
			continue
		}
		total++
		best, bestLen, initial := -1, 0, false
		for _, o := range words {
			if len([]rune(o)) == 1 {
				if i > 0 && []rune(o)[0] == []rune(w)[0] {
					initial = true
				}
				continue
			}
			d := Levenshtein(w, o)
			if i == 2 {
				d = min(d, Levenshtein(stripParticle(w), stripParticle(o)))
			}
			if best < 0 || d < best {
				best, bestLen = d, max(len([]rune(w)), len([]rune(o)))
			}
		}
		dist[i] = best
		switch {
		case best >= 0 && best <= OwnerCloseDistance:
			close++
			score += 1 - float64(best)/float64(bestLen)
		case initial:
			close++
			score += 0.5
		case best >= 0:
			score += max(0, 1-float64(best)/float64(bestLen))
		}
	}
	if total > 0 {
		score /= float64(total)
	}
	return close, total, score, dist
}

// patronymicEnds — окончания отчеств (после склейки частиц «оглы», «кызы»).
var patronymicEnds = []string{"вич", "вна", "ична", "чна", "ьич", "ич", "оглы", "кызы", "угли", "улы", "гызы"}

// plausibleFullName — строка похожа на полностью распознанное ФИО: три слова не
// короче двух букв, последнее — отчество.
func plausibleFullName(s string) bool {
	words := joinParticles(nameTokens(s))
	if len(words) != 3 {
		return false
	}
	for _, w := range words {
		if len([]rune(w)) < 2 {
			return false
		}
	}
	for _, e := range patronymicEnds {
		if strings.HasSuffix(words[2], e) {
			return true
		}
	}
	return false
}

func firstLetter(s string) string {
	for _, r := range strings.TrimSpace(s) {
		return strings.ToUpper(string(r))
	}
	return ""
}
