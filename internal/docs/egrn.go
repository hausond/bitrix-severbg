package docs

import (
	"regexp"
	"strings"
	"unicode"
)

// EGRN — сведения, извлечённые из выписки ЕГРН (или свидетельства о
// регистрации права). Все строки — ПДн, не выводить.
type EGRN struct {
	// Owners — ФИО правообладателей, как найдены в тексте.
	Owners []string
	// OwnerSections — тексты разделов «Правообладатель …» целиком: по ним
	// ищется ФИО из паспорта, если разбор на отдельные ФИО не удался.
	OwnerSections []string
	// OwnersHidden — правообладатель указан, но ФИО скрыто
	// («физическое лицо», «данные о правообладателе отсутствуют»).
	OwnersHidden bool
	// OwnersLegal — среди правообладателей есть организация или публичное
	// образование (муниципалитет, РФ, ООО): правообладатель найден, но не человек.
	OwnersLegal  bool
	Address      Address
	AddressFound bool
	// Addresses — все разные адреса объектов (первый — Address). Больше одного —
	// в выписке несколько объектов («о правах отдельного лица»): нужный
	// выбирается по адресу заявки (Check) или по справочнику домов.
	Addresses []Address
	// AddressByPattern — адрес найден по шаблону, а не по подписи поля.
	AddressByPattern bool
	// IsEGRN — документ — выписка ЕГРН/ЕГРП или свидетельство о регистрации права.
	IsEGRN bool
	// Kind — вид документа (у нескольких файлов — первого подходящего).
	Kind DocKind
	// Kinds — виды документов по файлам (для отчёта).
	Kinds []DocKind
	// WrongDocument — ни один файл не выписка, и среди них опознан другой
	// документ (договор, паспорт…): это не «адрес не найден», а не тот документ.
	WrongDocument bool
}

// Ключевые слова начала раздела правообладателя (основа слова, после NormalizeText).
var ownerKeywords = []string{"правообладател", "субъект права", "субъекты права", "субъект (субъекты) права"}

// Конец раздела правообладателя: следующий пункт выписки или реквизиты лица.
var ownerStops = []string{
	"вид, номер", "вид права", "вид зарегистрированного", "вид, номер и дата",
	"дата государственной регистрации", "номер государственной регистрации",
	"документы-основания", "документ-основание", "ограничение прав", "ограничения прав",
	"сведения о ", "основание государственной", "кадастровый номер", "дата рождения",
	"паспорт", "снилс", "страховой номер", "место рождения", "реквизиты", "доля в праве",
	"общая долевая", "общая совместная", "собственность", "существующие ограничения",
	"получатель", "заявленные в судебном", "правопритязания", "раздел ", "лист ",
	"дата, номер", "договоры участия", "объект права", "вид объекта", "адрес", "местоположение",
	"документы основания", "сведения об", "дата регистрации", "номер регистрации",
	// Колонтитулы новой формы: электронная подпись регистратора и дата актуальности.
	"данные актуальны", "сертификат", "владелец:", "действителен", "подпись",
}

// Ключевые слова адреса объекта.
var addressKeywords = []string{"адрес (местоположение)", "местоположение", "адрес объекта", "адрес"}

// Конец адреса: следующий атрибут объекта.
var addressStops = []string{
	"площадь", "назначение", "наименование", "номер, тип этажа", "номер этажа", "этаж",
	"вид жилого помещения", "кадастровая стоимость", "кадастровый", "сведения о", "особые отметки",
	"статус записи", "вид разрешенного", "раздел", "лист", "получатель", "правообладател",
	"дата присвоения", "основная характеристика", "условный номер", "субъект", "вид права",
	"существующие ограничения", "документы-основания", "ранее присвоенный", "номер кадастрового",
	"объект недвижимости", "материал", "год ввода", "кадастровые номера",
	"данные актуальны", "сертификат", "владелец:", "действителен",
}

// Признаки скрытого правообладателя.
var hiddenOwnerMarks = []string{
	"физическое лицо", "данные о правообладателе отсутствуют", "сведения о правообладателе отсутствуют",
	"правообладатель не указан", "информация скрыта",
}

// Признаки правообладателя-организации (в начале раздела правообладателя).
var legalOwnerMarks = []string{
	"муниципальное образование", "субъект российской федерации", "российская федерация",
	"городской округ", "городское поселение", "сельское поселение", "администрация",
	"общество с ограниченной", "акционерное общество", "ооо ", "ао ", "пао ", "фонд ", "учреждение",
	"общество", "компания", "корпорация", "банк", "кооператив", "товарищество", "предприятие",
	"организация", "министерство", "департамент", "комитет", "инн", "огрн",
	// Название организации в кавычках: «…», "…".
	"«", "\"",
}

// Слова, которых не бывает в ФИО: ими отсекаются не-люди и мусор.
var notNameWords = map[string]bool{
	"правообладатель": true, "правообладатели": true, "субъект": true, "субъекты": true, "права": true,
	"физическое": true, "лицо": true, "сведения": true, "отсутствуют": true, "данные": true,
	"российская": true, "федерация": true, "муниципальное": true, "образование": true,
	"общество": true, "ограниченной": true, "ответственностью": true, "ооо": true, "ао": true,
	"пао": true, "зао": true, "город": true, "администрация": true, "собственность": true,
	"общая": true, "долевая": true, "совместная": true, "доля": true, "праве": true, "вид": true,
	"номер": true, "дата": true, "регистрации": true, "государственной": true, "о": true, "об": true,
	"правообладателе": true, "правообладателях": true, "не": true, "указан": true, "лица": true,
	"и": true, "в": true, "на": true, "по": true, "от": true, "года": true, "г": true, "рождения": true,
	"гражданин": true, "гражданка": true, "рф": true, "россии": true, "свердловской": true, "области": true,
	"объекта": true, "недвижимости": true, "выписка": true, "лист": true, "раздел": true, "всего": true,
	"листов": true, "листа": true, "разделов": true, "фамилия": true, "имя": true, "отчество": true,
	"полное": true, "наименование": true, "юридического": true, "кадастровый": true,
}

var (
	ownerWordRe = regexp.MustCompile(`[\p{L}-]+\.?`)
	numberingRe = regexp.MustCompile(`\d+(?:\.\d+)*\.?`)
)

// ParseEGRN извлекает правообладателей и адрес объекта из текста выписки.
// Устойчив к OCR: ключевые слова ищутся по основе, порядок строк не важен.
func ParseEGRN(text string) EGRN {
	t := NormalizeText(text)
	e := EGRN{Kind: ClassifyDocument(text)}
	e.Kinds = []DocKind{e.Kind}
	e.IsEGRN = e.Kind.IsEGRN()
	e.WrongDocument = e.Kind.Wrong()

	// Правообладатели.
	seen := map[string]bool{}
	for _, kw := range ownerKeywords {
		for _, start := range findAll(t, kw) {
			rest := skipLabel(t[start+len(kw):])
			head := cutAtStops(rest, nil, 300) // байты: ~150 символов кириллицы
			for _, m := range hiddenOwnerMarks {
				if strings.Contains(head, m) {
					e.OwnersHidden = true
				}
			}
			for _, m := range legalOwnerMarks {
				if strings.Contains(head, m) {
					e.OwnersLegal = true
				}
			}
			section := cutAtStops(rest, ownerStops, 400)
			if section == "" {
				continue
			}
			e.OwnerSections = append(e.OwnerSections, section)
			for _, name := range extractNames(section) {
				key := strings.Join(nameTokens(name), " ")
				if !seen[key] {
					seen[key] = true
					e.Owners = append(e.Owners, name)
				}
			}
		}
	}

	// Новые выписки: «Фамилия Имя Отчество, дд.мм.гггг, СНИЛС …» — каждый
	// правообладатель с датой рождения, второй и следующие без подписи и номера.
	// Ищем такой шаблон во всём блоке правообладателей (до «Вид, номер …»),
	// а если подписи раздела нет (OCR её потерял) — во всём тексте.
	// Вне блока (на фото OCR теряет подпись или ставит ФИО раньше неё)
	// «ФИО, дата» засчитывается, только если следом идут СНИЛС или паспорт —
	// так пишут реквизиты правообладателя-человека.
	block := t
	if first := firstIndex(t, ownerKeywords); first >= 0 {
		block = cutAtStops(t[first:], ownerBlockStops, 4000)
	}
	var birthMatches [][]string
	for _, m := range ownerWithBirthRe.FindAllStringSubmatch(block, -1) {
		birthMatches = append(birthMatches, m)
	}
	if block != t {
		for _, loc := range ownerWithBirthRe.FindAllStringSubmatchIndex(t, -1) {
			tail := t[loc[1]:min(len(t), loc[1]+60)]
			if strings.Contains(tail, "снилс") || strings.Contains(tail, "паспорт") || strings.Contains(tail, "страховой номер") {
				birthMatches = append(birthMatches, []string{t[loc[0]:loc[1]], t[loc[2]:loc[3]]})
			}
		}
	}
	for _, m := range birthMatches {
		name, ok := trimToName(m[1])
		if !ok {
			continue
		}
		key := strings.Join(nameTokens(name), " ")
		if !seen[key] {
			seen[key] = true
			e.Owners = append(e.Owners, name)
			e.OwnerSections = append(e.OwnerSections, name)
		}
	}

	// Долевая собственность: следующие правообладатели («1.2.», «1.3.») идут
	// после пункта «2. Вид права» без повторения подписи — ищем их по нумерации
	// пункта 1 после первого раздела правообладателя.
	if first := firstIndex(t, ownerKeywords); first >= 0 {
		for _, loc := range ownerNumberRe.FindAllStringIndex(t[first:], -1) {
			seg := cutAtStops(t[first+loc[1]:], ownerStops, 120)
			names := extractNames(seg)
			if len(names) == 0 {
				continue
			}
			name := names[0]
			key := strings.Join(nameTokens(name), " ")
			if !seen[key] {
				seen[key] = true
				e.Owners = append(e.Owners, name)
				e.OwnerSections = append(e.OwnerSections, seg)
			}
		}
	}

	e.Owners = keepCapitalized(e.Owners, capitalizedWords(text))

	// Адрес: из всех кандидатов берём самый полный (с домом и квартирой).
	best, bestScore := Address{}, 0
	var all []Address
	for _, kw := range addressKeywords {
		for _, start := range findAll(t, kw) {
			cand := cutAtStops(skipLabel(t[start+len(kw):]), addressStops, 300)
			a := ParseAddress(cand)
			// Без номера дома это не адрес объекта, а обрывок текста.
			score := addressScore(a)
			if score > 0 {
				all = append(all, a)
			}
			if score > bestScore {
				best, bestScore = a, score
			}
		}
	}
	// Без опоры на подпись: по шаблону адреса во всём тексте. Нужен, когда
	// подпись поля потеряна OCR или стоит не рядом со значением (таблица на
	// фото читается колонками). Берётся, только если полнее найденного по подписи.
	if a, score := findAddressByPattern(t); score > bestScore {
		best, bestScore = a, score
		e.AddressByPattern = true
		all = append(all, a)
	}
	if bestScore > 0 {
		e.Address, e.AddressFound = best, true
		e.Addresses = distinctAddresses(append([]Address{best}, all...))
	}
	return e
}

// capitalizedWords — слова, которые в исходном тексте хоть раз написаны с
// заглавной буквы (или капсом); ключ — NormalizeWord.
func capitalizedWords(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range ownerWordRe.FindAllString(text, -1) {
		r := []rune(w)
		if len(r) > 0 && unicode.IsUpper(r[0]) {
			out[NormalizeWord(w)] = true
		}
	}
	return out
}

// nameParticles — части восточных отчеств и фамилий, которые пишутся строчными
// («Мамедов Рашад Ильхам оглы»): по ним ФИО не отбрасывается.
var nameParticles = map[string]bool{
	"оглы": true, "кызы": true, "угли": true, "улы": true, "кизи": true, "гызы": true,
	"ибн": true, "бен": true, "фон": true, "де": true, "ван": true, "дер": true, "эль": true, "аль": true,
}

// keepCapitalized отбрасывает «ФИО», слова которых в тексте только строчные:
// так отсекается мусор OCR и обычные слова выписки. Инициалы и частицы
// (оглы, кызы…) не проверяются.
func keepCapitalized(names []string, caps map[string]bool) []string {
	var out []string
	for _, n := range names {
		ok := true
		for _, w := range strings.Fields(n) {
			nw := NormalizeWord(w)
			if nameParticles[nw] {
				continue
			}
			if len([]rune(nw)) >= 2 && !caps[nw] {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, n)
		}
	}
	return out
}

// ownerWithBirthRe — «ФИО, дд.мм.гггг»: правообладатель-человек с датой рождения.
var ownerWithBirthRe = regexp.MustCompile(`((?:[\p{Cyrillic}-]+\.?\s+){1,4}[\p{Cyrillic}-]+\.?)\s*,\s*\d{2}\.\d{2}\.\d{4}`)

// ownerBlockStops — конец всего блока правообладателей (пункт 1 раздела 2).
var ownerBlockStops = []string{
	"вид, номер", "вид права", "вид зарегистрированного", "документы-основания", "документы основания",
	"ограничение прав", "заявленные в судебном", "получатель выписки",
}

// trimToName отрезает от группы слов служебные слова в начале и оставляет
// не больше четырёх слов перед датой рождения.
func trimToName(s string) (string, bool) {
	words := strings.Fields(s)
	for len(words) > 0 && notNameWords[strings.Trim(words[0], ".-")] {
		words = words[1:]
	}
	if len(words) > 4 {
		words = words[len(words)-3:]
	}
	for _, w := range words {
		if notNameWords[strings.Trim(w, ".-")] {
			return "", false
		}
	}
	if !isPersonName(words) {
		return "", false
	}
	return strings.Join(words, " "), true
}

// ownerNumberRe — нумерация правообладателей в пункте 1: «1.2.», «1.3».
var ownerNumberRe = regexp.MustCompile(`(?:^|[\s|])1\.\d{1,2}\.?\s`)

// firstIndex — первая позиция любой из подстрок, -1 — нет ни одной.
func firstIndex(s string, subs []string) int {
	best := -1
	for _, sub := range subs {
		if i := strings.Index(s, sub); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

// findAll — все позиции подстроки (по байтам).
func findAll(s, sub string) []int {
	var out []int
	for i := 0; ; {
		j := strings.Index(s[i:], sub)
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + len(sub)
	}
}

// skipLabel пропускает хвост подписи поля: окончание слова («-ь», «-и (правообладатели)»),
// скобки, двоеточие.
func skipLabel(s string) string {
	// Подпись до двоеточия: «Адрес (местоположение) объекта: …».
	// Цифр до двоеточия быть не должно: иначе это уже значение и следующее поле.
	if j := strings.Index(s[:min(len(s), 80)], ":"); j >= 0 && !strings.ContainsAny(s[:j], "0123456789") {
		return strings.TrimLeft(s[j+1:], " :.-—")
	}
	// Окончание ключевого слова: «правообладатель», «правообладатели», «правообладателя».
	s = strings.TrimLeftFunc(s, unicode.IsLetter)
	s = strings.TrimLeft(s, " ")
	if strings.HasPrefix(s, "(") {
		if j := strings.Index(s, ")"); j >= 0 && j < 80 {
			s = s[j+1:]
		}
	}
	return strings.TrimLeft(s, " :.-—")
}

// cutAtStops обрезает текст по первому стоп-слову и по длине.
func cutAtStops(s string, stops []string, maxLen int) string {
	end := len(s)
	for _, st := range stops {
		if j := strings.Index(s, st); j >= 0 && j < end {
			end = j
		}
	}
	s = s[:end]
	if len(s) > maxLen {
		// не резать посреди руны
		r := []rune(s)
		n := 0
		for i := range r {
			n += len(string(r[i]))
			if n > maxLen {
				s = string(r[:i])
				break
			}
		}
	}
	return strings.TrimSpace(s)
}

// extractNames находит ФИО в тексте раздела правообладателя: группы из
// 2–4 слов кириллицей между нумерацией («1.1.»), запятыми и служебными словами.
func extractNames(section string) []string {
	segments := numberingRe.Split(section, -1)
	var out []string
	for _, seg := range segments {
		for _, piece := range strings.FieldsFunc(seg, func(r rune) bool { return r == ',' || r == ';' || r == ':' }) {
			var words []string
			flush := func() {
				if isPersonName(words) {
					out = append(out, strings.Join(words, " "))
				}
				words = nil
			}
			for _, w := range ownerWordRe.FindAllString(piece, -1) {
				bare := strings.Trim(w, ".-")
				if bare == "" {
					continue
				}
				if notNameWords[bare] || !isCyrillicWord(bare) {
					flush()
					continue
				}
				words = append(words, w)
			}
			flush()
		}
	}
	return out
}

func isCyrillicWord(w string) bool {
	n := 0
	for _, r := range w {
		if r == '-' || r == '.' {
			continue
		}
		if !isCyrillic(r) {
			return false
		}
		n++
	}
	return n > 0
}

// isPersonName — похоже на ФИО: 2–4 слова, фамилия не короче 2 букв,
// инициалы допустимы только после фамилии.
func isPersonName(words []string) bool {
	if len(words) < 2 || len(words) > 4 {
		return false
	}
	if len([]rune(strings.Trim(words[0], ".-"))) < 2 {
		return false
	}
	full := 0
	for _, w := range words {
		if len([]rune(strings.Trim(w, ".-"))) >= 2 {
			full++
		}
	}
	return full >= 1
}
