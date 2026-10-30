package docs

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Address — адрес объекта по компонентам. Значения нормализованы для
// сравнения (нижний регистр, ё→е, без слов-типов «г.», «ул.», «д.», «кв.»).
type Address struct {
	City   string // «екатеринбург»
	Street string // «ленина» (тип улицы — в StreetType)
	// StreetType — «ул», «пр-кт», «пер», «мкр» и т. п. Для сравнения не обязателен.
	StreetType string
	// Microdistrict — «мкр …» / «кв-л …», если в адресе есть и он, и улица.
	// Если улицы нет, микрорайон стоит в Street (так его пишут в заявке).
	Microdistrict string
	House         string // «12», «12а», «12к1», «12/3»
	Flat          string // «45»
	Raw           string // исходная строка (ПДн — не выводить)
	// cityTyped — город задан со словом-типом («г.», «город», «пгт»): такой
	// важнее названия без типа, принятого за город раньше.
	cityTyped bool
}

// IsZero — ни одного компонента не найдено.
func (a Address) IsZero() bool {
	return a.City == "" && a.Street == "" && a.House == "" && a.Flat == ""
}

// String — нормализованный адрес одной строкой (ПДн — не выводить).
func (a Address) String() string {
	var parts []string
	add := func(prefix, v string) {
		if v != "" {
			parts = append(parts, prefix+v)
		}
	}
	add("г. ", a.City)
	if a.Street != "" {
		t := a.StreetType
		if t == "" {
			t = "ул"
		}
		parts = append(parts, t+". "+a.Street)
	}
	add("д. ", a.House)
	add("кв. ", a.Flat)
	return strings.Join(parts, ", ")
}

// Слова-типы компонентов адреса (после NormalizeText, без точки).
var (
	regionWords = map[string]bool{
		"обл": true, "область": true, "край": true, "респ": true, "республика": true,
		"р-н": true, "район": true, "р-он": true, "ао": true, "округ": true, "россия": true,
		"рф": true, "российская": true, "федерация": true, "мо": true, "муниципальный": true,
		"городской": true, "го": true, "г.о": true, "м.р-н": true, "м.о": true, "вн.тер.г": true,
		"муниципальное": true, "образование": true, "городское": true, "сельское": true,
		"поселение": true, "сельсовет": true, "волость": true, "автономный": true,
	}
	cityWords = map[string]bool{
		"г": true, "город": true, "гор": true, "пгт": true, "поселок": true, "пос": true,
		"п": true, "рп": true, "с": true, "село": true, "деревня": true, "дер": true,
		"ст-ца": true, "станица": true, "х": true, "хутор": true, "нп": true, "снт": true,
	}
	streetWords = map[string]string{
		"ул": "ул", "улица": "ул", "пр-кт": "пр-кт", "пр-т": "пр-кт", "просп": "пр-кт",
		"проспект": "пр-кт", "пр": "пр-кт", "пер": "пер", "переулок": "пер", "б-р": "б-р", "бульвар": "б-р",
		"бул": "б-р", "ш": "ш", "шоссе": "ш", "наб": "наб", "набережная": "наб", "пл": "пл",
		"площадь": "пл", "проезд": "проезд", "пр-д": "проезд", "тракт": "тракт", "мкр": "мкр",
		"микрорайон": "мкр", "мкр-н": "мкр", "кв-л": "кв-л", "квартал": "кв-л", "тер": "тер",
		"аллея": "аллея", "линия": "линия", "туп": "туп", "тупик": "туп", "сквер": "сквер",
	}
	houseWords = map[string]bool{"д": true, "дом": true, "зд": true, "здание": true, "влд": true, "владение": true}
	buildWords = map[string]string{
		"корп": "к", "корпус": "к", "к": "к", "стр": "с", "строение": "с", "лит": "", "литер": "", "литера": "",
	}
	flatWords = map[string]bool{
		"кв": true, "квартира": true, "пом": true, "помещение": true, "ком": true, "комната": true, "комн": true,
	}
)

var postcodeRe = regexp.MustCompile(`^\d{6}$`)

// addrToken — слово адреса и признак «перед ним была запятая».
type addrToken struct {
	text  string
	comma bool
}

func tokenizeAddress(s string) []addrToken {
	s = NormalizeText(s)
	// «д.12» → «д. 12», «кв.5» → «кв. 5»; точки как разделители.
	var toks []addrToken
	var b strings.Builder
	comma := false
	flush := func() {
		if b.Len() > 0 {
			toks = append(toks, addrToken{text: b.String(), comma: comma})
			b.Reset()
			comma = false
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case r == ',' || r == ';':
			flush()
			comma = true
		case unicode.IsSpace(r) || r == '(' || r == ')' || r == '"' || r == '«' || r == '»':
			flush()
		case r == '.':
			// Точка между цифрами — часть номера («12.1» редко, но бывает); иначе разделитель.
			if i > 0 && i+1 < len(rs) && unicode.IsDigit(rs[i-1]) && unicode.IsDigit(rs[i+1]) {
				b.WriteRune('/')
				continue
			}
			flush()
		default:
			// Граница буквы-типа и цифры: «д12» → «д», «12» только для коротких типов.
			if b.Len() > 0 && unicode.IsDigit(r) {
				prev := b.String()
				if houseWords[prev] || flatWords[prev] || prev == "корп" || prev == "стр" || prev == "к" {
					flush()
				}
			}
			b.WriteRune(r)
		}
	}
	flush()
	return toks
}

// ParseAddress разбирает адрес вида «Свердловская обл., г. Екатеринбург,
// ул. Ленина, д. 12, корп. 1, кв. 45» (порядок типов перед и после названия —
// любой: «ул Ленина», «Ленина ул»).
func ParseAddress(s string) Address {
	a := Address{Raw: s}
	toks := tokenizeAddress(s)

	// Делим на части по запятым; в OCR-тексте запятых может не быть —
	// тогда часть начинается с каждого слова-типа.
	type part struct{ words []string }
	var parts []part
	for _, t := range toks {
		isType := cityWords[t.text] || houseWords[t.text] || flatWords[t.text] || streetWords[t.text] != "" || regionWords[t.text]
		if len(parts) == 0 || t.comma || (isType && !hasCommas(toks) && !partHasOnlyType(parts[len(parts)-1].words)) {
			parts = append(parts, part{})
		}
		parts[len(parts)-1].words = append(parts[len(parts)-1].words, t.text)
	}

	for _, p := range parts {
		classifyPart(&a, p.words)
	}
	return a
}

func hasCommas(toks []addrToken) bool {
	for _, t := range toks {
		if t.comma {
			return true
		}
	}
	return false
}

// partHasOnlyType — в части пока только слово-тип (значение ещё впереди).
func partHasOnlyType(words []string) bool {
	return len(words) == 1 && (cityWords[words[0]] || houseWords[words[0]] || flatWords[words[0]] || streetWords[words[0]] != "")
}

func classifyPart(a *Address, words []string) {
	if len(words) == 0 {
		return
	}
	if len(words) == 1 && postcodeRe.MatchString(words[0]) {
		return
	}
	for _, w := range words {
		if regionWords[w] {
			return // область, район, страна
		}
	}
	// «г.п.», «с.п.» (поселение), «г.о.», «м.о.» (округ) — уровень выше населённого пункта.
	// Поселение и городской округ обычно названы по своему центру («с.п. Солнечный»):
	// название — город без типа, его заменит «п. …»/«г. …», если он есть дальше.
	if len(words) >= 2 {
		switch words[0] + "." + words[1] {
		case "г.п", "с.п", "г.о":
			setCity(a, words[2:])
			return
		case "м.о", "м.р-н", "м.р":
			return
		}
	}
	first, last := words[0], words[len(words)-1]

	switch {
	case flatWords[first] && len(words) > 1:
		if a.Flat == "" {
			a.Flat = parseFlat(words[1:])
		}
		return
	case houseWords[first] && len(words) > 1 && startsWithDigit(words[1]):
		if a.House == "" {
			a.House = parseHouse(words[1:])
		}
		return
	case buildWords[first] != "" && len(words) > 1 && a.House != "":
		a.House += buildWords[first] + normalizeNumber(strings.Join(words[1:], ""))
		return
	case buildWords[first] != "" && len(words) == 1 && a.House != "" && !strings.HasSuffix(a.House, buildWords[first]):
		a.House += buildWords[first] // «д. 1, корп.» без номера корпуса: метка потерянного корпуса
		return
	case streetWords[first] != "" && len(words) > 1:
		setStreet(a, streetWords[first], words[1:])
		return
	case streetWords[last] != "" && len(words) > 1:
		setStreet(a, streetWords[last], words[:len(words)-1])
		return
	case cityWords[first] && len(words) > 1:
		setTypedCity(a, words[1:])
		return
	case cityWords[last] && len(words) > 1:
		setTypedCity(a, words[:len(words)-1])
		return
	}
	// Часть без типа: номер дома после улицы или голое название города.
	if startsWithDigit(first) && a.Street != "" && a.House == "" {
		a.House = parseHouse(words)
		return
	}
	// OCR искажает «мкр» («мир», «мхр»): трёхбуквенное слово в одной правке
	// от «мкр», за которым номер микрорайона.
	if a.Street == "" && len(words) >= 2 && startsWithDigit(words[1]) && len([]rune(first)) == 3 && Levenshtein(first, "мкр") == 1 {
		setStreet(a, "мкр", words[1:])
		return
	}
	// «мкр 16-А, <незнакомый тип> 5»: слово и номер после улицы/микрорайона —
	// номер дома (типы зданий в ГАР бывают разные).
	if len(words) == 2 && startsWithDigit(words[1]) && !startsWithDigit(first) && a.Street != "" && a.House == "" {
		a.House = parseHouse(words[1:])
		return
	}
	if a.City == "" && a.Street == "" && !startsWithDigit(first) {
		setCity(a, words)
	}
}

func setCity(a *Address, words []string) {
	if a.City == "" {
		a.City = strings.Join(cityName(words), " ")
	}
}

// setTypedCity — город со словом-типом заменяет город без типа (обрывок
// соседнего текста или название района перед «г. …»).
func setTypedCity(a *Address, words []string) {
	if a.City != "" && !a.cityTyped {
		a.City = ""
	}
	if a.City == "" {
		setCity(a, words)
		a.cityTyped = a.City != ""
	}
}

// cityName убирает из названия населённого пункта слова-типы и хвосты:
// «Сургут г о» (г.о.), «городского типа Пробный», одиночные буквы.
func cityName(words []string) []string {
	var out []string
	for _, w := range words {
		if cityWords[w] || regionWords[w] || w == "городского" || w == "типа" || len([]rune(w)) == 1 {
			continue
		}
		out = append(out, w)
	}
	return out
}

func setStreet(a *Address, typ string, words []string) {
	isDistrict := typ == "мкр" || typ == "кв-л"
	if a.Street != "" {
		// «микрорайон Учебный, улица Вымышленная»: улица важнее микрорайона.
		if a.StreetType == "мкр" || a.StreetType == "кв-л" {
			if !isDistrict {
				a.Microdistrict = a.Street
				a.Street, a.StreetType = "", ""
			}
		} else {
			if isDistrict && a.Microdistrict == "" {
				a.Microdistrict = strings.Join(words, " ")
			}
			return
		}
		if a.Street != "" {
			return
		}
	}
	// «ул. Ленина д. 5» без запятых: номер дома мог прилипнуть к улице.
	for i, w := range words {
		if houseWords[w] && i+1 < len(words) && startsWithDigit(words[i+1]) {
			if a.House == "" {
				a.House = parseHouse(words[i+1:])
			}
			words = words[:i]
			break
		}
	}
	a.Street = strings.Join(words, " ")
	a.StreetType = typ
}

// parseHouse собирает номер дома с корпусом/строением: «12 корп 1» → «12к1».
// Корпус без номера («12 корп.», «12к», «12/») даёт метку потерянного корпуса —
// номер оканчивается на «к»/«с» (см. HouseCorpusLost).
func parseHouse(words []string) string {
	var b strings.Builder
	b.WriteString(normalizeNumber(words[0]))
	if strings.HasSuffix(words[0], "/") || strings.HasSuffix(words[0], `\`) {
		b.WriteString("к")
	}
	for i := 1; i < len(words); i++ {
		w := words[i]
		if suffix, ok := buildWords[w]; ok && suffix != "" {
			if i+1 < len(words) && startsWithDigit(normalizeNumber(words[i+1])) {
				b.WriteString(suffix + normalizeNumber(words[i+1]))
				i++
			} else if !strings.HasSuffix(b.String(), suffix) {
				b.WriteString(suffix)
			}
			continue
		}
		if flatWords[w] {
			break
		}
		// Номер корпуса отдельным словом после «1к.»: «1к. 2».
		if cur := b.String(); lostCorpusRe.MatchString(cur) && startsWithDigit(w) {
			b.WriteString(normalizeNumber(w))
			continue
		}
		// Буква дома отдельным словом: «12 а».
		if len([]rune(w)) == 1 && unicode.IsLetter([]rune(w)[0]) {
			b.WriteString(w)
		}
	}
	return b.String()
}

// lostCorpusRe — номер дома оканчивается на слово-тип корпуса/строения без номера.
var lostCorpusRe = regexp.MustCompile(`\d[кс]$`)

// HouseCorpusLost — в адресе указан корпус или строение, а его номер потерян
// («д. 1к», «д. 1 корп.», «д. 1/»): дом определить однозначно нельзя.
func HouseCorpusLost(house string) bool {
	return lostCorpusRe.MatchString(houseKey(house))
}

// HouseBase — номер дома без корпуса и строения: «1к2» → «1», «12а» → «12а».
func HouseBase(house string) string {
	k := houseKey(house)
	if m := houseBaseRe.FindStringSubmatch(k); m != nil {
		return m[1]
	}
	return k
}

var houseBaseRe = regexp.MustCompile(`^(\d+\p{L}?)[кс]\d*$`)

// parseFlat — номер квартиры: первое слово и буква отдельным словом («12 а»);
// дальше в OCR-тексте без запятых идёт уже не адрес.
func parseFlat(words []string) string {
	for len(words) > 1 && normalizeNumber(words[0]) == "" { // «кв. № 12»
		words = words[1:]
	}
	n := normalizeNumber(words[0])
	if len(words) > 1 && len([]rune(words[1])) == 1 && unicode.IsLetter([]rune(words[1])[0]) && startsWithDigit(words[0]) {
		n += normalizeNumber(words[1])
	}
	return n
}

// normalizeNumber — номер без пробелов и мусора: «12 А» → «12а», «№5» → «5».
func normalizeNumber(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsDigit(r) || unicode.IsLetter(r) || r == '/' || r == '-':
			b.WriteRune(foldRune(r))
		case r == '\\': // «14\2» в поле «№ дома» — то же, что «14/2»
			b.WriteRune('/')
		}
	}
	return strings.Trim(b.String(), "-/")
}

func startsWithDigit(s string) bool {
	for _, r := range s {
		return unicode.IsDigit(r)
	}
	return false
}

// AddressFromParts собирает адрес из отдельных полей заявки. Значения могут
// быть с типами («г. Екатеринбург», «ул. Ленина», «д. 5», «кв. 10») или без.
func AddressFromParts(city, street, house, flat string) Address {
	a := Address{Raw: strings.Join([]string{city, street, house, flat}, ", ")}
	stripTypes := func(s string, types func(string) bool) []string {
		var out []string
		for _, t := range tokenizeAddress(s) {
			if !types(t.text) {
				out = append(out, t.text)
			}
		}
		return out
	}
	a.City = strings.Join(cityName(stripTypes(city, func(string) bool { return false })), " ")
	for _, t := range tokenizeAddress(street) {
		if typ := streetWords[t.text]; typ != "" && a.StreetType == "" {
			a.StreetType = typ
		}
	}
	a.Street = strings.Join(stripTypes(street, func(w string) bool { return streetWords[w] != "" }), " ")
	if hw := stripTypes(house, func(w string) bool { return houseWords[w] }); len(hw) > 0 {
		a.House = parseHouse(hw)
	}
	a.Flat = normalizeNumber(strings.Join(stripTypes(flat, func(w string) bool { return flatWords[w] }), ""))
	return a
}

// AddressCheck — результат покомпонентной сверки.
type AddressCheck struct {
	City, Street, House, Flat ComponentMatch
}

// ComponentMatch — сверка одного компонента адреса.
type ComponentMatch int

const (
	CompSkipped  ComponentMatch = iota // в заявке компонент не заполнен — не сверяем
	CompMissing                        // в заявке есть, в документе не найден
	CompMismatch                       // оба есть и различаются
	CompMatch
)

func (c ComponentMatch) String() string {
	switch c {
	case CompMatch:
		return "совпадает"
	case CompMismatch:
		return "не совпадает"
	case CompMissing:
		return "нет в документе"
	}
	return "не сверялся"
}

// Matched — все сверяемые компоненты совпали и сверялись хотя бы дом и квартира.
func (c AddressCheck) Matched() bool {
	for _, m := range []ComponentMatch{c.City, c.Street, c.House, c.Flat} {
		if m == CompMismatch || m == CompMissing {
			return false
		}
	}
	return c.House == CompMatch && c.Flat == CompMatch
}

// Problems — какие компоненты не сошлись (для причин REVIEW).
func (c AddressCheck) Problems() []string {
	var out []string
	for _, x := range []struct {
		name string
		m    ComponentMatch
	}{{"город", c.City}, {"улица", c.Street}, {"дом", c.House}, {"квартира", c.Flat}} {
		if x.m == CompMismatch || x.m == CompMissing {
			out = append(out, x.name+": "+x.m.String())
		}
	}
	return out
}

// CompareAddress сверяет адрес из документа (doc) с адресом заявки (want).
// Компоненты, не заполненные в заявке, не сверяются. Название улицы и города —
// с допуском maxDist правок на слово; дом и квартира — точно.
func CompareAddress(doc, want Address, maxDist int) AddressCheck {
	// Улица без слова-типа на месте города («Ленина, д. 5, кв. 7» без «ул.»):
	// если улицы в документе нет, его «город» сверяется как улица.
	if doc.Street == "" && doc.City != "" && want.Street != "" && namesEqual(doc.City, want.Street, maxDist) {
		doc.Street, doc.City = doc.City, ""
	}
	c := AddressCheck{
		City:   compareComponent(doc.City, want.City, func(a, b string) bool { return cityEqual(a, b, maxDist) }),
		Street: compareStreet(doc, want, maxDist),
		House:  compareComponent(doc.House, want.House, func(a, b string) bool { return houseKey(a) == houseKey(b) }),
		Flat:   compareComponent(doc.Flat, want.Flat, func(a, b string) bool { return normalizeNumber(a) == normalizeNumber(b) }),
	}
	// Города нет в документе (в выписке — только микрорайон/улица), а улица
	// совпала: это не противоречие, город просто не сверяется.
	if c.City == CompMissing && c.Street == CompMatch {
		c.City = CompSkipped
	}
	return c
}

// SameCity — названия города совпадают с допуском maxDist правок на слово
// (в документе к городу могут прилипать слова соседних элементов адреса).
func SameCity(doc, want string, maxDist int) bool { return cityEqual(doc, want, maxDist) }

// cityEqual — названия города совпадают или все слова города заявки есть
// среди слов города документа (в документе к названию прилипают остатки
// соседних элементов: «Нефтеюганский район Нефтеюганск»).
func cityEqual(doc, want string, maxDist int) bool {
	if namesEqual(doc, want, maxDist) {
		return true
	}
	dw, ww := placeWords(doc), placeWords(want)
	if len(ww) == 0 || len(dw) <= len(ww) {
		return false
	}
	for _, w := range ww {
		found := false
		for _, d := range dw {
			if fuzzyEqual(d, w, maxDist) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// compareStreet — улица заявки совпадает с улицей или микрорайоном документа.
func compareStreet(doc, want Address, maxDist int) ComponentMatch {
	m := compareComponent(doc.Street, want.Street, func(a, b string) bool { return namesEqual(a, b, maxDist) })
	if m != CompMatch && want.Street != "" && doc.Microdistrict != "" && namesEqual(doc.Microdistrict, want.Street, maxDist) {
		return CompMatch
	}
	return m
}

func compareComponent(doc, want string, eq func(a, b string) bool) ComponentMatch {
	switch {
	case want == "":
		return CompSkipped
	case doc == "":
		return CompMissing
	case eq(doc, want):
		return CompMatch
	}
	return CompMismatch
}

// namesEqual сравнивает названия по словам; порядок слов не важен
// («Карла Маркса» и «Маркса Карла»), слова-типы отбрасываются.
func namesEqual(a, b string, maxDist int) bool {
	wa, wb := placeWords(a), placeWords(b)
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	if strings.Join(wa, "") == strings.Join(wb, "") {
		return true
	}
	if len(wa) != len(wb) {
		return false
	}
	used := make([]bool, len(wb))
	for _, x := range wa {
		found := false
		for j, y := range wb {
			if !used[j] && fuzzyEqual(x, y, maxDist) {
				used[j], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func placeWords(s string) []string {
	var out []string
	for _, t := range tokenizeAddress(s) {
		w := NormalizeWord(t.text)
		if w == "" || cityWords[t.text] || streetWords[t.text] != "" {
			continue
		}
		// «8-го Марта» и «8 Марта»: окончания порядковых числительных.
		w = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(w, "го"), "я"), "й")
		out = append(out, trimOrdinal(w))
	}
	return out
}

// HouseKey — ключ дома для справочника: город, улица и номер дома в
// нормализованном виде, без квартиры. Порядок слов в названиях не важен.
func HouseKey(a Address) string {
	words := func(s string) string {
		w := placeWords(s)
		sort.Strings(w)
		return strings.Join(w, " ")
	}
	return words(a.City) + "|" + words(a.Street) + "|" + houseKey(a.House)
}

// SameHouse — адрес doc относится к дому ref: номер дома совпадает точно,
// улица (или микрорайон документа) — с допуском maxDist правок на слово,
// город — если он есть в обоих адресах. Квартира не сравнивается.
func SameHouse(doc, ref Address, maxDist int) bool {
	if doc.House == "" || ref.House == "" || ref.Street == "" || houseKey(doc.House) != houseKey(ref.House) {
		return false
	}
	if compareStreet(doc, Address{Street: ref.Street}, maxDist) != CompMatch {
		return false
	}
	return doc.City == "" || ref.City == "" || namesEqual(doc.City, ref.City, maxDist)
}

// trimOrdinal — «17и» (NormalizeWord от «17-й», й→и), «17ыи», «3я» → «17», «3»;
// буква в номере («11б», «16а») остаётся.
func trimOrdinal(w string) string {
	i := strings.IndexFunc(w, func(r rune) bool { return !unicode.IsDigit(r) })
	if i <= 0 {
		return w
	}
	switch w[i:] {
	case "и", "ыи", "ои", "я", "ая", "го", "ого", "е", "ое":
		return w[:i]
	}
	return w
}

// houseDashRe — «11-1» в номере дома: корпус через дефис.
var houseDashRe = regexp.MustCompile(`(\d)-(\d)`)

// houseKey — номер дома для сравнения: «12 корп. 1», «12к1», «12/1», «12\1»,
// «12-1» → «12к1».
func houseKey(s string) string {
	s = normalizeNumber(strings.NewReplacer("корпус", "к", "корп", "к", "строение", "с", "стр", "с", " ", "").Replace(strings.ToLower(s)))
	s = houseDashRe.ReplaceAllString(s, "${1}к${2}")
	return strings.ReplaceAll(s, "/", "к")
}
