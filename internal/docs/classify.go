package docs

import (
	"regexp"
	"strings"
	"unicode"
)

// DocKind — что за документ приложен в поле выписки ЕГРН.
type DocKind string

const (
	// Выписки ЕГРН (с 2017 г.) по разновидностям.
	KindEGRNObject       DocKind = "egrn_object"        // «… об объекте недвижимости»
	KindEGRNMain         DocKind = "egrn_main"          // «… об основных характеристиках и зарегистрированных правах …»
	KindEGRNPersonRights DocKind = "egrn_person_rights" // «… о правах отдельного лица на имевшиеся (имеющиеся) у него объекты …»
	KindEGRNTransfer     DocKind = "egrn_transfer"      // «… о переходе прав на объект недвижимости»
	KindEGRNSvedenia     DocKind = "egrn_svedenia"      // новая форма «Сведения из ЕГРН» (подписи без двоеточий)
	KindEGRN             DocKind = "egrn"               // выписка, разновидность не определена (или страница без шапки)
	// KindEGRP — выписка из ЕГРП (реестра прав на недвижимое имущество и сделок с ним, до 2017 г.).
	KindEGRP DocKind = "egrp"
	// KindCertificate — свидетельство о государственной регистрации права (старого образца).
	KindCertificate DocKind = "certificate"

	KindContractRent DocKind = "contract_rent" // договор найма (в т. ч. социального)
	KindContractSale DocKind = "contract_sale" // договор купли-продажи, дарения, мены
	KindContract     DocKind = "contract"      // прочие договоры: передачи (приватизации), участия в долевом строительстве, акт
	KindPassport     DocKind = "passport"      // паспорт вместо выписки
	KindOther        DocKind = "other"         // другой опознанный документ (справка, квитанция, техпаспорт)
	KindUnknown      DocKind = "unknown"       // текста нет или он не читается
)

// IsEGRN — документ подтверждает право: выписка ЕГРН/ЕГРП или свидетельство.
func (k DocKind) IsEGRN() bool {
	switch k {
	case KindEGRNObject, KindEGRNMain, KindEGRNPersonRights, KindEGRNTransfer, KindEGRNSvedenia, KindEGRN, KindEGRP, KindCertificate:
		return true
	}
	return false
}

// Wrong — опознан документ, который выпиской не является (договор, паспорт…).
func (k DocKind) Wrong() bool {
	switch k {
	case KindContractRent, KindContractSale, KindContract, KindPassport, KindOther:
		return true
	}
	return false
}

// Label — название разновидности для отчётов.
func (k DocKind) Label() string {
	switch k {
	case KindEGRNObject:
		return "выписка ЕГРН об объекте"
	case KindEGRNMain:
		return "выписка ЕГРН об основных характеристиках и правах"
	case KindEGRNPersonRights:
		return "выписка ЕГРН о правах отдельного лица"
	case KindEGRNTransfer:
		return "выписка ЕГРН о переходе прав"
	case KindEGRNSvedenia:
		return "сведения из ЕГРН (новая форма)"
	case KindEGRN:
		return "выписка ЕГРН (вид не определён)"
	case KindEGRP:
		return "выписка ЕГРП (до 2017 г.)"
	case KindCertificate:
		return "свидетельство о регистрации права"
	case KindContractRent:
		return "договор найма"
	case KindContractSale:
		return "договор купли-продажи/дарения"
	case KindContract:
		return "другой договор/акт"
	case KindPassport:
		return "паспорт"
	case KindOther:
		return "другой документ"
	}
	return "не распознан"
}

// title — заголовок документа и вид, который он задаёт.
type title struct {
	re   *regexp.Regexp
	kind DocKind
}

// Заголовки ищутся в «сжатом» тексте: нижний регистр, ё→е, без пробелов и
// дефисов — OCR часто рвёт и склеивает слова. Порядок не важен: побеждает
// заголовок, стоящий раньше всех в тексте.
var titles = []title{
	{regexp.MustCompile(`выпискаизединогогосударственногореестра(?:недвижимости|прав)`), KindEGRN},
	{regexp.MustCompile(`выпискаизегр[нп]`), KindEGRN},
	{regexp.MustCompile(`сведенияизединогогосударственногореестранедвижимости`), KindEGRNSvedenia},
	{regexp.MustCompile(`свидетельствоогосударственнойрегистрацииправа`), KindCertificate},
	{regexp.MustCompile(`договор(?:социального|коммерческого)?найма`), KindContractRent},
	{regexp.MustCompile(`договор(?:купли)?продажи`), KindContractSale},
	{regexp.MustCompile(`договор(?:дарения|мены)`), KindContractSale},
	{regexp.MustCompile(`договор(?:передачи|напередачу|приватизации|участиявдолевом|уступки|аренды|безвозмездной)`), KindContract},
	{regexp.MustCompile(`актприема(?:передачи)?`), KindContract},
	{regexp.MustCompile(`выпискаизединогогосударственногореестра(?:налогоплательщиков|юридических|индивидуальных|записей)`), KindOther},
	{regexp.MustCompile(`техническийпаспорт|справка(?:о|с)|единыйплатежныйдокумент|квитанция|счетизвещение`), KindOther},
}

// Признаки выписки и других документов по содержанию (когда шапка не
// прочиталась). Считается число разных найденных признаков.
var (
	egrnMarks = []string{
		"правообладател", "субъект(субъекты)права", "субъектправа", "кадастровыйномер",
		"номеркадастровогоквартала", "датаприсвоениякадастровогономера", "всеголистоввыписки",
		"всегоразделов", "сведенияозарегистрированныхправах", "сведенияохарактеристикахобъекта",
		"видномердатаивремягосударственнойрегистрацииправа", "видправа", "документыоснования",
		"ограничениеправиобременение", "заявленныевсудебномпорядке", "получательвыписки",
		"росреестр", "роскадастр", "реестрнедвижимости", "кадастровойпалаты", "объектправа",
	}
	contractMarks = []string{
		"продавец", "покупател", "наниматель", "наймодатель", "именуем", "предметдоговора",
		"настоящийдоговор", "обязуется", "подписисторон", "реквизитысторон", "даритель", "одаряем",
		"сторонымилисовместно", "передаетвсобственность", "принимаетвсобственность",
	}
	passportMarks = []string{
		"кодподразделения", "месторождения", "паспортвыдан", "датавыдачи", "личныйкод",
		"фамилия", "отчество", "мвдроссии", "уфмс", "гумвд", "<<<",
	}
)

// egrnVariants — разновидность выписки по словам после заголовка.
var egrnVariants = []struct {
	marker string
	kind   DocKind
}{
	{"реестраправнанедвижимоеимущество", KindEGRP},
	{"оправахотдельноголица", KindEGRNPersonRights},
	{"опереходеправ", KindEGRNTransfer},
	{"обосновныххарактеристикахизарегистрированныхправах", KindEGRNMain},
	{"обосновныххарактеристиках", KindEGRNMain},
	{"обобъектенедвижимости", KindEGRNObject},
}

// compactText — текст для поиска заголовков: только буквы, цифры, скобки и «<»,
// нижний регистр, ё→е.
func compactText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == 'ё':
			b.WriteRune('е')
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '(' || r == ')' || r == '<':
			b.WriteRune(r)
		}
	}
	return b.String()
}

func countMarks(c string, marks []string) int {
	n := 0
	for _, m := range marks {
		if strings.Contains(c, m) {
			n++
		}
	}
	return n
}

// ClassifyDocument определяет вид документа по тексту (из PDF или OCR).
func ClassifyDocument(text string) DocKind {
	c := compactText(text)
	letters := 0
	for _, r := range c {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	if letters < 40 {
		return KindUnknown
	}
	egrn, contract, passport := countMarks(c, egrnMarks), countMarks(c, contractMarks), countMarks(c, passportMarks)

	// Самый ранний заголовок.
	best, bestPos := KindUnknown, -1
	for _, t := range titles {
		if loc := t.re.FindStringIndex(c); loc != nil && (bestPos < 0 || loc[0] < bestPos) {
			best, bestPos = t.kind, loc[0]
		}
	}
	if bestPos >= 0 && best.Wrong() && bestPos > titleHead {
		// «Договор» не в начале — это ссылка внутри документа («документы-
		// основания: договор купли-продажи»), а не заголовок. Ищем заголовок
		// выписки дальше (испорченный текстовый слой PDF перед текстом OCR).
		best, bestPos = KindUnknown, -1
		for _, t := range titles {
			if t.kind.IsEGRN() {
				if loc := t.re.FindStringIndex(c); loc != nil && (bestPos < 0 || loc[0] < bestPos) {
					best, bestPos = t.kind, loc[0]
				}
			}
		}
	}
	if bestPos >= 0 {
		// «Документы-основания: договор купли-продажи» в выписке без
		// прочитанной шапки — это не договор: у договора есть стороны.
		if best.Wrong() && egrn >= 3 && contract <= 1 {
			best = KindEGRN
		}
		if best == KindEGRN {
			best = egrnVariant(c[bestPos:])
		}
		return best
	}
	switch {
	case egrn >= 2 && egrn >= contract:
		return egrnVariant(c)
	case contract >= 2:
		return KindContract
	case passport >= 3:
		return KindPassport
	case egrn == 1:
		return KindEGRN
	}
	return KindUnknown
}

// titleHead — в пределах скольких символов «сжатого» текста от начала
// заголовок договора считается заголовком документа.
const titleHead = 600

// egrnVariant — разновидность выписки по тексту, начиная с заголовка.
func egrnVariant(c string) DocKind {
	head := c
	if len(head) > 600 {
		head = head[:600]
	}
	for _, v := range egrnVariants {
		if strings.Contains(head, v.marker) {
			return v.kind
		}
	}
	// Шапка не прочиталась целиком — ищем по всему тексту.
	for _, v := range egrnVariants {
		if strings.Contains(c, v.marker) {
			return v.kind
		}
	}
	return KindEGRN
}
