package main

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Обезличивание писем сотрудников (staff-letters). Заглушки: <ФИО>, <И.О.>,
// <адрес>, <email>, <телефон>, <ссылка …>, <слово>, цифры → #. Контакты УК
// (email и телефоны, встречающиеся в письмах трёх и более сделок и не
// принадлежащие контактам сделок или сотрудникам) остаются видны — это подпись УК.

var (
	reHTMLDrop  = regexp.MustCompile(`(?is)<(style|script|head)[^>]*>.*?</(style|script|head)>`)
	reHTMLBreak = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h\d|table|blockquote)>`)
	reHTMLTag   = regexp.MustCompile(`(?s)<[^>]+>`)
	reBBBreak   = regexp.MustCompile(`(?i)\[(br|/p|/div|/\*)\]`)
	reBBTag     = regexp.MustCompile(`\[/?[a-zA-Z*]+(=[^\]]*)?\]`)
	reQuote     = regexp.MustCompile(`(?i)^(-{2,}.*(original|исходное|пересылаемое|forwarded)|.*(написал|написала|написал\(а\)|wrote)\s*:\s*$|(от|from|sent|отправлено)\s*:\s)`)
	reEmail     = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reURL       = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"')\]]+`)
	rePhone     = regexp.MustCompile(`\+?\d[\d\s\-()]{8,}\d`)
	reInitials  = regexp.MustCompile(`[А-ЯЁ]\.\s?[А-ЯЁ]\.?`)
	reWord      = regexp.MustCompile(`[А-Яа-яЁё]+(?:-[А-Яа-яЁё]+)*`)
	reDigit     = regexp.MustCompile(`\d`)
	reSecret    = regexp.MustCompile(`(?i)(логин|пароль|login|password|пасс)\s*[:\-–—]?\s*\S.*$`)
	// reToken — email | ссылка | латинское слово (логин, пароль, домен).
	reToken = regexp.MustCompile(reEmail.String() + `|` + reURL.String() + `|[A-Za-z][A-Za-z0-9_\-.]*`)
)

// latinAllowed — латинские слова, которые можно показать (названия сервисов).
var latinAllowed = map[string]bool{"ipeye": true, "re": true, "fw": true, "mp4": true, "ktotam": true, "xmeye": true,
	"google": true, "play": true, "app": true, "store": true, "android": true, "iphone": true, "ios": true}

// letterLines — текст письма строками: HTML/BB-код снят, цитаты переписки отрезаны.
func letterLines(body string, descType int64) []string {
	text := body
	switch descType {
	case 3:
		text = reHTMLDrop.ReplaceAllString(text, "")
		text = reHTMLBreak.ReplaceAllString(text, "\n")
		text = reHTMLTag.ReplaceAllString(text, " ")
		text = html.UnescapeString(text)
	case 2:
		text = reBBBreak.ReplaceAllString(text, "\n")
		text = reBBTag.ReplaceAllString(text, "")
	}
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		s := strings.Join(strings.Fields(strings.ReplaceAll(raw, " ", " ")), " ")
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, ">") || reQuote.MatchString(s) {
			out = append(out, "[цитата скрыта]")
			break
		}
		out = append(out, s)
	}
	return out
}

// contactKey — email или телефон для сравнения: email в нижнем регистре,
// телефон — последние 10 цифр.
func contactKey(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "@") {
		return strings.ToLower(s)
	}
	var d []rune
	for _, r := range s {
		if unicode.IsDigit(r) {
			d = append(d, r)
		}
	}
	if len(d) > 10 {
		d = d[len(d)-10:]
	}
	return string(d)
}

// isPhone — российский номер: 11 цифр с 7/8 в начале или 10 цифр с 9 (мобильный
// без кода страны). Иначе это другие цифры (номер паспорта и т. п.).
func isPhone(s string) bool {
	d := strings.Join(reDigit.FindAllString(s, -1), "")
	switch len(d) {
	case 11:
		return d[0] == '7' || d[0] == '8'
	case 10:
		return d[0] == '9'
	}
	return false
}

// letterAnonymizer заменяет ПДн в строках писем заглушками.
type letterAnonymizer struct {
	stems  []string        // основы ФИО контактов и сотрудников (без последней буквы)
	exact  map[string]bool // короткие части ФИО — целиком
	keep   map[string]bool // контакты УК: email и телефоны, которые можно показать
	common map[string]bool // частые слова с заглавной буквы (письма ≥ 5 сделок)
}

// Слова-признаки адреса: следующее за ними слово заменяется на <адрес>.
var addressMarkers = map[string]bool{
	"ул": true, "улица": true, "улице": true, "улицы": true, "пр": true, "проспект": true, "пр-т": true,
	"мкр": true, "микрорайон": true, "микрорайона": true, "мкрн": true, "пер": true, "переулок": true,
	"г": true, "город": true, "городе": true, "п": true, "пос": true, "поселок": true, "пгт": true,
	"проезд": true, "бульвар": true, "б-р": true, "наб": true, "набережная": true, "шоссе": true,
}

// Окончания отчеств и фамилий: слово с заглавной буквы с таким окончанием — <ФИО>.
var (
	patronymicEnds = []string{"вич", "вна", "чна", "ична", "ьич", "оглы", "кызы"}
	surnameEnds    = []string{"ов", "ова", "ев", "ева", "ёв", "ёва", "ин", "ина", "ын", "ына", "ский", "ская",
		"цкий", "цкая", "ко", "ук", "юк", "ых", "их", "ян", "дзе", "швили", "ова", "ову", "овой", "еву", "евой", "ину", "иной"}
)

func newLetterAnonymizer(col *letterCollection) *letterAnonymizer {
	an := &letterAnonymizer{exact: map[string]bool{}, keep: map[string]bool{}, common: map[string]bool{}}
	for _, n := range col.names {
		for _, part := range reWord.FindAllString(n, -1) {
			p := foldName(part)
			switch r := []rune(p); {
			case len(r) < 2:
			case len(r) <= 3:
				an.exact[p] = true
			default:
				an.stems = append(an.stems, string(r[:len(r)-1]))
			}
		}
	}
	// Контакты и частые слова — по числу сделок, в письмах которых они встречаются.
	contactDeals := map[string]map[int64]bool{}
	wordDeals := map[string]map[int64]bool{}
	add := func(m map[string]map[int64]bool, k string, deal int64) {
		if m[k] == nil {
			m[k] = map[int64]bool{}
		}
		m[k][deal] = true
	}
	for _, l := range col.letters {
		for _, s := range append([]string{l.subject}, l.lines...) {
			for _, e := range reEmail.FindAllString(s, -1) {
				add(contactDeals, contactKey(e), l.deal)
			}
			for _, p := range rePhone.FindAllString(s, -1) {
				if isPhone(p) {
					add(contactDeals, contactKey(p), l.deal)
				}
			}
			// Латинские слова без «логин/пароль» перед ними: частые — домены УК.
			for _, t := range reToken.FindAllString(reSecret.ReplaceAllString(s, ""), -1) {
				if !strings.Contains(t, "@") {
					add(contactDeals, strings.ToLower(t), l.deal)
				}
			}
			for _, w := range reWord.FindAllString(s, -1) {
				if isCapitalized(w) {
					add(wordDeals, w, l.deal)
				}
			}
		}
	}
	for k, deals := range contactDeals {
		if len(deals) >= 3 && !col.contact[k] {
			an.keep[k] = true
		}
	}
	for w, deals := range wordDeals {
		if len(deals) >= 5 && !an.isName(w) {
			an.common[w] = true
		}
	}
	return an
}

func foldName(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "ё", "е")
}

func isCapitalized(w string) bool {
	r := []rune(w)
	return len(r) > 0 && unicode.IsUpper(r[0])
}

// isName — слово похоже на часть ФИО контакта или сотрудника (с учётом падежа)
// или на отчество/фамилию по окончанию.
func (an *letterAnonymizer) isName(w string) bool {
	f := foldName(w)
	if an.exact[f] {
		return true
	}
	for _, st := range an.stems {
		if strings.HasPrefix(f, st) && len([]rune(f)) <= len([]rune(st))+4 {
			return true
		}
	}
	if !isCapitalized(w) || len([]rune(f)) < 4 {
		return false
	}
	for _, e := range patronymicEnds {
		if strings.HasSuffix(f, e) {
			return true
		}
	}
	for _, e := range surnameEnds {
		if strings.HasSuffix(f, e) && !an.common[w] {
			return true
		}
	}
	return false
}

// mask обезличивает строку. strict — строка редкая (встречается в письмах
// меньше трёх сделок): все слова с заглавной буквы, кроме частых, заменяются.
func (an *letterAnonymizer) mask(s string, strict bool) string {
	// Логины и пароли IPEYE сотрудники пишут в письмах открытым текстом: значение
	// после «логин»/«пароль» — заглушка.
	s = reSecret.ReplaceAllString(s, "$1: <секрет>")
	// Email, ссылки и латинские слова — одним проходом (email и ссылка важнее слова).
	s = reToken.ReplaceAllStringFunc(s, func(t string) string {
		switch {
		case reEmail.MatchString(t) && reEmail.FindString(t) == t:
			if an.keep[contactKey(t)] {
				return t
			}
			return "<email>"
		case reURL.MatchString(t) && reURL.FindString(t) == t:
			raw := t
			if !strings.Contains(raw, "://") {
				raw = "http://" + raw
			}
			if p, err := url.Parse(raw); err == nil && p.Host != "" {
				return "<ссылка " + p.Host + ">"
			}
			return "<ссылка>"
		case latinAllowed[strings.ToLower(t)] || an.keep[strings.ToLower(t)]:
			return t
		}
		return "<латиница>"
	})
	s = rePhone.ReplaceAllStringFunc(s, func(p string) string {
		if !isPhone(p) {
			return p
		}
		if an.keep[contactKey(p)] {
			return p
		}
		return "<телефон>"
	})
	// Цифры вне показанных контактов УК — заглушки.
	s = maskDigitsOutsideKept(s, an.keep)
	s = reInitials.ReplaceAllString(s, "<И.О.>")
	if i := strings.Index(strings.ToLower(s), "адрес"); i >= 0 {
		if j := strings.IndexAny(s[i:], ":"); j >= 0 && strings.TrimSpace(s[i+j+1:]) != "" {
			s = s[:i+j+1] + " <адрес>"
		}
	}
	prevMarker := false
	return reWord.ReplaceAllStringFunc(s, func(w string) string {
		f := foldName(w)
		wasMarker := prevMarker
		prevMarker = addressMarkers[f]
		switch {
		case wasMarker:
			return "<адрес>"
		case an.isName(w):
			return "<ФИО>"
		case strict && isCapitalized(w) && !an.common[w] && !addressMarkers[f]:
			return "<слово>"
		}
		return w
	})
}

// maskDigitsOutsideKept заменяет цифры на #, кроме цифр в показываемых
// телефонах и email УК.
func maskDigitsOutsideKept(s string, keep map[string]bool) string {
	type span struct{ a, b int }
	var spans []span
	for _, re := range []*regexp.Regexp{reToken, rePhone} {
		for _, loc := range re.FindAllStringIndex(s, -1) {
			m := s[loc[0]:loc[1]]
			if re == reToken && !strings.Contains(m, "@") {
				m = strings.ToLower(m)
			} else {
				m = contactKey(m)
			}
			if (re == reToken || isPhone(s[loc[0]:loc[1]])) && keep[m] {
				spans = append(spans, span{loc[0], loc[1]})
			}
		}
	}
	var b strings.Builder
	for i, r := range s {
		inKept := false
		for _, sp := range spans {
			if i >= sp.a && i < sp.b {
				inKept = true
				break
			}
		}
		if unicode.IsDigit(r) && !inKept {
			b.WriteByte('#')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
