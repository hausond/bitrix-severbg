package workflow

import (
	"strings"

	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
)

// decisionInput — всё, что нужно для решения по заявке после проверки документов.
type decisionInput struct {
	Check       docs.CheckResult
	EGRNAddress docs.Address // адрес объекта из ЕГРН (нулевой — не найден)
	// EGRNAddresses — все объекты выписки (больше одного — «о правах
	// отдельного лица»); без адреса формы дом ищется по каждому.
	EGRNAddresses []docs.Address
	FormAddress   docs.Address // адрес из полей формы (нулевой — не заполнен)
	Account       string       // лицевой счёт
	// RequireAccount — без лицевого счёта заявка не проходит (service.forms[].require_account).
	RequireAccount bool
	HasContact     bool
	HasEmail       bool
	// EmailUnsupported — email контакта на домене из service.unsupported_email_domains.
	EmailUnsupported bool
	// LoginFromField — заполнено поле «Логин заявителя»: префикс дома и квартира
	// для логина не нужны.
	LoginFromField bool
	Houses         *houses.Directory
	MaxDist        int
}

// Источник адреса дома.
const (
	addrFromForm = "form"
	addrFromEGRN = "egrn"
)

// decision — вердикт, коды причин и дом.
type decision struct {
	Verdict    docs.Verdict
	Reasons    []string
	House      houses.House // House.ID == "" — дом не определён
	HouseAddr  docs.Address // ПДн — в лог только MaskAddress
	AddrSource string       // form | egrn | ""
	// Flat — квартира для логина: из формы, иначе из ЕГРН (ПДн — не логировать).
	Flat string
}

// decide принимает решение по заявке. PASS — только если документы прошли
// проверку (в т. ч. заявитель есть среди правообладателей), дом найден в
// справочнике, в нём есть камеры и группа IPEYE, известны префикс логина дома и
// квартира (или логин заполнен в сделке), есть лицевой счёт и email жильца.
// Всё остальное — REVIEW со всеми найденными причинами.
func decide(in decisionInput) decision {
	var d decision
	seen := map[string]bool{}
	add := func(code string) {
		if !seen[code] {
			seen[code] = true
			d.Reasons = append(d.Reasons, code)
		}
	}
	for _, r := range in.Check.Reasons {
		add(ReasonCode(r))
	}

	// Дом: адрес из формы, если в ней есть улица и дом; иначе — из ЕГРН.
	// Если адрес есть и там и там, их совпадение уже проверил docs.Check.
	// Выписки нет, приложен другой документ или выписку не удалось прочитать, а адреса
	// в форме нет: адреса из такого файла не берём и причин по дому не добавляем — жильцу
	// достаточно egrn_missing / egrn_wrong_document / egrn_not_recognized (в письме есть
	// просьба указать адрес).
	noEGRN := seen[ReasonEGRNMissing] || seen[ReasonEGRNWrongDocument] || seen[ReasonEGRNNotRecognized]
	formHasHouse := in.FormAddress.Street != "" && in.FormAddress.House != ""
	switch {
	case formHasHouse:
		d.HouseAddr, d.AddrSource = in.FormAddress, addrFromForm
	case noEGRN:
	case in.EGRNAddress.House != "":
		d.HouseAddr, d.AddrSource = in.EGRNAddress, addrFromEGRN
		if a, ok := singleKnownHouse(in.EGRNAddresses, in.Houses, in.MaxDist); ok {
			d.HouseAddr = a
		}
	}
	if d.AddrSource == "" {
		if !seen[ReasonAddressNotFound] && !noEGRN {
			add(ReasonHouseUnknown)
		}
	} else {
		h, res := in.Houses.Find(d.HouseAddr, in.MaxDist)
		switch res {
		case houses.NotFound:
			if d.AddrSource == addrFromEGRN && notServed(d.HouseAddr, in.Houses, in.MaxDist) {
				add(ReasonAddressNotServed)
			} else {
				add(ReasonHouseNotFound)
			}
		case houses.Ambiguous:
			add(ReasonHouseAmbiguous)
		case houses.CorpusUnknown:
			add(ReasonHouseAddressAmbiguous)
		case houses.Found:
			d.House = h
			switch {
			case !h.CamerasVerified:
				add(ReasonHouseCamerasUnverified)
			case !h.Cameras:
				add(ReasonHouseNoCameras)
			case strings.TrimSpace(h.IPEYEGroup) == "":
				add(ReasonHouseNoGroup)
			case len(h.IPEYEGroupIDs) == 0:
				add(ReasonHouseNoGroupID)
			}
			// Логин = префикс дома + _kv + квартира (один аккаунт на квартиру).
			d.Flat = docs.FlatToken(in.FormAddress.Flat)
			if d.Flat == "" {
				d.Flat = docs.FlatToken(d.HouseAddr.Flat)
			}
			if d.Flat == "" && in.EGRNAddress.House != "" {
				d.Flat = docs.FlatToken(in.EGRNAddress.Flat)
			}
			if !in.LoginFromField {
				if len(h.LoginTemplates()) == 0 {
					add(ReasonHouseNoLoginPrefix)
				}
				if d.Flat == "" && !seen[ReasonAddressNoFlat] {
					add(ReasonFlatUnknown)
				}
			}
		}
	}

	if in.Account == "" && in.RequireAccount {
		add(ReasonNoAccount)
	}
	switch {
	case !in.HasContact:
		add(ReasonNoContact)
	case !in.HasEmail:
		add(ReasonNoEmail)
	case in.EmailUnsupported:
		add(ReasonEmailDomainUnsupported)
	}

	d.Verdict = docs.VerdictPass
	if len(d.Reasons) > 0 {
		d.Verdict = docs.VerdictReview
	}
	return d
}

// DecideDocs — решение только по документам и дому, без лицевого счёта, контакта и
// email (для отчётов evaluate): итоговый набор причин по правилам рабочего цикла.
func DecideDocs(check docs.CheckResult, form docs.Address, egrn docs.Address, egrns []docs.Address, dir *houses.Directory, maxDist int) []string {
	return decide(decisionInput{Check: check, FormAddress: form, EGRNAddress: egrn, EGRNAddresses: egrns,
		Account: "-", HasContact: true, HasEmail: true, LoginFromField: true, Houses: dir, MaxDist: maxDist}).Reasons
}

// ResidentOnly — все причины из группы «исправляет жилец»: заявка уходит письмом жильцу,
// а не сотруднику.
func ResidentOnly(reasons []string, resident []string) bool {
	m := make(map[string]bool, len(resident))
	for _, c := range resident {
		m[c] = true
	}
	return residentOnly(reasons, m)
}

// notServed — адрес из ЕГРН распознан уверенно (есть населённый пункт, улица или
// микрорайон и дом), а его населённого пункта нет в справочнике домов.
func notServed(a docs.Address, dir *houses.Directory, maxDist int) bool {
	if a.City == "" || a.House == "" || (a.Street == "" && a.Microdistrict == "") {
		return false
	}
	return !dir.ServesCity(a.City, maxDist)
}

// singleKnownHouse — из нескольких объектов выписки ровно один в домах
// справочника: его адрес. Иначе (ни одного или несколько) — false, и дом
// ищется по основному адресу ЕГРН как обычно.
func singleKnownHouse(addrs []docs.Address, dir *houses.Directory, maxDist int) (docs.Address, bool) {
	if len(addrs) < 2 {
		return docs.Address{}, false
	}
	var found docs.Address
	ids := map[string]bool{}
	for _, a := range addrs {
		if h, res := dir.Find(a, maxDist); res == houses.Found {
			if !ids[h.ID] {
				ids[h.ID], found = true, a
			}
		}
	}
	return found, len(ids) == 1
}

// normalizeAccount — лицевой счёт для логина: без пробелов.
func normalizeAccount(s string) string {
	return strings.Join(strings.Fields(s), "")
}
