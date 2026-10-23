package docs

import "strings"

// Verdict — итог автоматической проверки заявки.
type Verdict string

const (
	VerdictPass   Verdict = "PASS"   // всё уверенно совпало
	VerdictReview Verdict = "REVIEW" // нужна проверка сотрудником
)

// Причины REVIEW — постоянные строки, по ним считаются метрики.
const (
	ReasonPassportMissing     = "нет файла паспорта"
	ReasonPassportUnsupported = "паспорт: неподдерживаемый формат файла"
	ReasonPassportError       = "паспорт: ошибка скачивания или распознавания"
	ReasonPassportNotFound    = "паспорт не распознан"
	ReasonContactMissing      = "у контакта нет ФИО"
	ReasonContactMismatch     = "ФИО контакта не совпадает с паспортом"
	ReasonEGRNMissing         = "нет файла выписки ЕГРН"
	ReasonEGRNUnsupported     = "ЕГРН: неподдерживаемый формат файла"
	ReasonEGRNError           = "ЕГРН: ошибка скачивания или распознавания"
	ReasonEGRNNotRecognized   = "ЕГРН: текст не похож на выписку"
	ReasonEGRNWrongDocument   = "ЕГРН: приложен другой документ (не выписка)"
	ReasonOwnersHidden        = "ЕГРН: ФИО правообладателя скрыто"
	ReasonOwnersNotFound      = "ЕГРН: правообладатели не найдены"
	ReasonOwnerInitials       = "ЕГРН: правообладатель совпал только по инициалам"
	ReasonOwnerPartial        = "ЕГРН: правообладатель совпал частично (нет отчества)"
	ReasonOwnerMismatch       = "ФИО паспорта нет среди правообладателей"
	// ReasonOwnerUncertain — не совпало, но ФИО распознаны неуверенно или похожи
	// (опечатка, ошибка OCR, смена фамилии): решает сотрудник (см. CompareOwners).
	ReasonOwnerUncertain = "ФИО паспорта не совпало с правообладателями, но похоже или распознано неуверенно"
	// ReasonOwnerLegal — правообладатель — организация (муниципалитет, ООО).
	ReasonOwnerLegal        = "ЕГРН: правообладатель — организация"
	ReasonAddressNotFound   = "ЕГРН: адрес объекта не найден"
	ReasonAddressNoFlat     = "ЕГРН: в адресе нет номера квартиры"
	ReasonAddressIncomplete = "в заявке адрес заполнен не полностью"
	ReasonAddressMismatch   = "адрес ЕГРН не совпадает с заявкой"
)

// CheckConfig — допуски сверки.
type CheckConfig struct {
	NameMaxDistance     int  // правок на слово ФИО (ошибки OCR)
	AddressMaxDistance  int  // правок на слово в названиях города и улицы
	RequireContactMatch bool // несовпадение ФИО контакта — причина REVIEW
}

// DefaultCheckConfig — значения по умолчанию.
func DefaultCheckConfig() CheckConfig {
	return CheckConfig{NameMaxDistance: 2, AddressMaxDistance: 2, RequireContactMatch: true}
}

// CheckInput — всё, что известно о заявке после распознавания.
type CheckInput struct {
	PassportProblem string           // причина, если паспорт не получен (Reason…), иначе ""
	Passports       []PassportResult // все документы со всех файлов паспорта

	EGRNProblem string // причина, если выписка не получена
	EGRN        EGRN

	ContactName  string  // ФИО контакта сделки («» — нет контакта или имени)
	CheckContact bool    // сверять ли с контактом
	DealAddress  Address // адрес в заявке; нулевой — не заполнен
}

// CheckResult — вердикт и подробности (подробности — ПДн, только в отчёт-файл).
type CheckResult struct {
	Verdict Verdict
	Reasons []string

	PassportRecognized bool
	Passport           Person
	PassportDocType    string
	MRZConfirms        bool // ФИО из MRZ совпало с напечатанным

	ContactChecked bool
	ContactMatch   NameMatch

	OwnersFound  bool
	OwnerMatch   NameMatch
	MatchedOwner string
	// OwnerFromSection — совпадение найдено поиском по тексту раздела
	// правообладателя, а не среди разобранных ФИО.
	OwnerFromSection bool
	// OwnerSimilarity — при несовпадении: насколько заявитель похож на ближайшего
	// правообладателя и уверенно ли распознаны ФИО (owner_mismatch ↔ owner_uncertain).
	OwnerSimilarity OwnerSimilarity

	AddressFound   bool
	AddressChecked bool
	Address        AddressCheck
	// EGRNAddress — адрес объекта ЕГРН, по которому шла сверка (из нескольких
	// объектов выписки — ближайший к адресу заявки). ПДн — не выводить.
	EGRNAddress Address
}

// Check сверяет документы по бизнес-правилу: ФИО паспорта есть среди
// правообладателей, адрес ЕГРН совпадает с заявкой (если адрес в заявке есть),
// ФИО контакта совпадает с паспортом (если включено).
func Check(in CheckInput, cfg CheckConfig) CheckResult {
	var r CheckResult
	reason := func(s string) { r.Reasons = append(r.Reasons, s) }

	// Паспорт.
	best, ok := choosePassport(in.Passports, cfg)
	switch {
	case in.PassportProblem != "":
		reason(in.PassportProblem)
	case !ok:
		reason(ReasonPassportNotFound)
	default:
		r.PassportRecognized = true
		r.Passport = best.Person
		r.PassportDocType = best.DocType
		r.MRZConfirms = !best.MRZ.IsZero() && MatchPerson(best.Person, best.MRZ.String(), cfg.NameMaxDistance) == NameFull
	}
	// Варианты написания ФИО из паспорта: напечатанное и из MRZ.
	var spellings []Person
	if r.PassportRecognized {
		spellings = append(spellings, best.Person)
		if !best.MRZ.IsZero() {
			spellings = append(spellings, best.MRZ)
		}
	}

	// Контакт.
	if in.CheckContact && r.PassportRecognized {
		r.ContactChecked = true
		if strings.TrimSpace(in.ContactName) == "" {
			if cfg.RequireContactMatch {
				reason(ReasonContactMissing)
			}
		} else {
			r.ContactMatch = bestMatch(spellings, []string{in.ContactName}, cfg.NameMaxDistance)
			// Контакт жилец заполняет сам и часто пишет только имя:
			// частичное совпадение без противоречий считаем совпадением.
			if r.ContactMatch == NameMismatch && cfg.RequireContactMatch {
				reason(ReasonContactMismatch)
			}
		}
	}

	// ЕГРН: правообладатели.
	e := in.EGRN
	switch {
	case in.EGRNProblem != "":
		reason(in.EGRNProblem)
	case e.WrongDocument:
		reason(ReasonEGRNWrongDocument)
	case !e.IsEGRN:
		reason(ReasonEGRNNotRecognized)
	default:
		r.OwnersFound = len(e.Owners) > 0
		if r.PassportRecognized {
			r.OwnerMatch, r.MatchedOwner = bestOwner(spellings, e.Owners, cfg.NameMaxDistance)
			if r.OwnerMatch != NameFull {
				if m := matchInSections(spellings, e.OwnerSections, cfg.NameMaxDistance); m == NameFull {
					r.OwnerMatch, r.OwnerFromSection = m, true
				}
			}
		}
		switch {
		case r.OwnerMatch == NameFull:
		case !r.OwnersFound && e.OwnersHidden:
			reason(ReasonOwnersHidden)
		case !r.OwnersFound && e.OwnersLegal:
			// Правообладатель есть, но это организация (муниципалитет, ООО).
			reason(ReasonOwnerLegal)
		case !r.OwnersFound:
			reason(ReasonOwnersNotFound)
		case !r.PassportRecognized:
			// причина уже есть: паспорт не распознан
		case r.OwnerMatch == NameInitials:
			reason(ReasonOwnerInitials)
		case r.OwnerMatch == NamePartial:
			reason(ReasonOwnerPartial)
		default:
			// Жильцу «заявку подаёт собственник» — только если ошибка распознавания
			// исключена: паспорт подтверждён MRZ или контактом, ФИО явно разные.
			confident := r.MRZConfirms || r.ContactChecked && r.ContactMatch == NameFull
			r.OwnerSimilarity = CompareOwners(spellings, e.Owners, confident)
			if r.OwnerSimilarity.Certain() {
				reason(ReasonOwnerMismatch)
			} else {
				reason(ReasonOwnerUncertain)
			}
		}

		// ЕГРН: адрес.
		r.AddressFound = e.AddressFound
		addr := e.SelectAddress(in.DealAddress, cfg.AddressMaxDistance)
		if e.AddressFound {
			r.EGRNAddress = addr
		}
		switch {
		case !e.AddressFound || addr.House == "":
			reason(ReasonAddressNotFound)
		case addr.Flat == "":
			reason(ReasonAddressNoFlat)
		}
		if !in.DealAddress.IsZero() && e.AddressFound {
			r.AddressChecked = true
			r.Address = CompareAddress(addr, in.DealAddress, cfg.AddressMaxDistance)
			if len(r.Address.Problems()) > 0 {
				reason(ReasonAddressMismatch)
			} else if !r.Address.Matched() {
				reason(ReasonAddressIncomplete)
			}
		}
	}

	r.Verdict = VerdictPass
	if len(r.Reasons) > 0 {
		r.Verdict = VerdictReview
	}
	return r
}

// choosePassport выбирает лучший распознанный документ: внутренний паспорт
// с ФИО, подтверждённым MRZ, затем просто с ФИО.
func choosePassport(docs []PassportResult, cfg CheckConfig) (PassportResult, bool) {
	bestScore, best := -1, PassportResult{}
	for _, d := range docs {
		if !d.Recognized() {
			continue
		}
		score := 1
		if strings.HasPrefix(d.DocType, "INTPASSPORT") && !strings.HasPrefix(d.DocType, "INTPASSPORTADDR") {
			score += 2
		}
		if d.Person.Middle != "" {
			score++
		}
		if !d.MRZ.IsZero() && MatchPerson(d.Person, d.MRZ.String(), cfg.NameMaxDistance) == NameFull {
			score += 4
		}
		if score > bestScore {
			bestScore, best = score, d
		}
	}
	return best, bestScore >= 0
}

func bestMatch(spellings []Person, others []string, maxDist int) NameMatch {
	m, _ := bestOwner(spellings, others, maxDist)
	return m
}

func bestOwner(spellings []Person, owners []string, maxDist int) (NameMatch, string) {
	best, who := NameMismatch, ""
	for _, p := range spellings {
		for _, o := range owners {
			if m := MatchPerson(p, o, maxDist); m > best {
				best, who = m, o
			}
		}
	}
	return best, who
}

// matchInSections ищет ФИО паспорта подряд идущими словами в тексте разделов
// правообладателя (на случай, если разбор на ФИО не справился с OCR-мусором).
func matchInSections(spellings []Person, sections []string, maxDist int) NameMatch {
	best := NameMismatch
	for _, sec := range sections {
		words := nameTokens(sec)
		for _, p := range spellings {
			n := len(p.tokens())
			if n < 2 {
				continue
			}
			for i := 0; i+n <= len(words); i++ {
				if m := MatchPerson(p, strings.Join(words[i:i+n], " "), maxDist); m > best {
					best = m
				}
			}
		}
	}
	return best
}
