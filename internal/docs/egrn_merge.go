package docs

import "strings"

// addressScore — насколько полон адрес: без номера дома — 0 (это не адрес
// объекта, а обрывок текста), квартира весит больше всего.
func addressScore(a Address) int {
	if a.House == "" {
		return 0
	}
	score := 0
	for i, v := range []string{a.City, a.Street, a.House, a.Flat} {
		if v != "" {
			score += []int{1, 1, 2, 3}[i]
		}
	}
	return score
}

// ParseEGRNFiles разбирает все файлы поля выписки: каждый файл
// классифицируется и разбирается отдельно (договор рядом с выпиской не должен
// подмешивать свои ФИО и адреса), затем результаты объединяются. Если выписка
// разложена по нескольким файлам (страница 1 — адрес, страница 2 —
// правообладатели), недостающее добирается из их общего текста.
func ParseEGRNFiles(texts []string) EGRN {
	var parts []EGRN
	var egrnTexts []string
	for _, t := range texts {
		e := ParseEGRN(t)
		parts = append(parts, e)
		if e.IsEGRN {
			egrnTexts = append(egrnTexts, t)
		}
	}
	m := MergeEGRN(parts)
	if len(egrnTexts) > 1 && (len(m.Owners) == 0 || !m.AddressFound) {
		joined := ParseEGRN(strings.Join(egrnTexts, "\n"))
		if len(m.Owners) == 0 {
			m.Owners, m.OwnerSections = joined.Owners, append(m.OwnerSections, joined.OwnerSections...)
		}
		if !m.AddressFound && joined.AddressFound {
			m.Address, m.AddressFound = joined.Address, true
		}
		m.OwnersHidden = m.OwnersHidden || joined.OwnersHidden
	}
	return m
}

// MergeEGRN объединяет разбор нескольких файлов. Учитываются только файлы-
// выписки; если выписок нет — результат помечается как «не тот документ»,
// когда среди файлов опознан другой документ.
func MergeEGRN(parts []EGRN) EGRN {
	var m EGRN
	m.Kind = KindUnknown
	for _, p := range parts {
		m.Kinds = append(m.Kinds, p.Kind)
	}
	var egrn []EGRN
	for _, p := range parts {
		if p.IsEGRN {
			egrn = append(egrn, p)
		}
	}
	if len(egrn) == 0 {
		for _, p := range parts {
			if p.Kind.Wrong() {
				m.Kind, m.WrongDocument = p.Kind, true
				break
			}
		}
		return m
	}
	m.IsEGRN, m.Kind = true, egrn[0].Kind
	seen := map[string]bool{}
	bestScore := 0
	for _, p := range egrn {
		for _, o := range p.Owners {
			key := strings.Join(nameTokens(o), " ")
			if !seen[key] {
				seen[key] = true
				m.Owners = append(m.Owners, o)
			}
		}
		m.OwnerSections = append(m.OwnerSections, p.OwnerSections...)
		m.OwnersHidden = m.OwnersHidden || p.OwnersHidden
		m.OwnersLegal = m.OwnersLegal || p.OwnersLegal
		if p.AddressFound {
			if s := addressScore(p.Address); s > bestScore {
				m.Address, m.AddressFound, bestScore = p.Address, true, s
			}
			m.Addresses = append(m.Addresses, p.Addresses...)
		}
		// Конкретная разновидность важнее «вид не определён».
		if m.Kind == KindEGRN && p.Kind != KindEGRN {
			m.Kind = p.Kind
		}
	}
	if m.AddressFound {
		m.Addresses = distinctAddresses(append([]Address{m.Address}, m.Addresses...))
	}
	return m
}

// distinctAddresses — адреса без повторов (дом + квартира); адрес без квартиры
// отбрасывается, если тот же дом есть с квартирой. Порядок сохраняется.
func distinctAddresses(as []Address) []Address {
	withFlat := map[string]bool{}
	for _, a := range as {
		if a.Flat != "" {
			withFlat[HouseKey(a)] = true
		}
	}
	seen := map[string]bool{}
	var out []Address
	for _, a := range as {
		hk := HouseKey(a)
		if a.Flat == "" && withFlat[hk] {
			continue
		}
		key := hk + "|" + normalizeNumber(a.Flat)
		if !seen[key] {
			seen[key] = true
			out = append(out, a)
		}
	}
	return out
}

// SelectAddress — из нескольких адресов объектов выписки выбирает тот, что
// лучше всего сходится с адресом заявки (меньше всего расхождений по
// компонентам). Без адреса заявки или с одним адресом — e.Address.
func (e EGRN) SelectAddress(want Address, maxDist int) Address {
	if want.IsZero() || len(e.Addresses) < 2 {
		return e.Address
	}
	// Оценка: расхождения по компонентам весят больше, чем неполная сверка.
	best, bestCost := e.Address, -1
	for _, a := range e.Addresses {
		c := CompareAddress(a, want, maxDist)
		cost := 2 * len(c.Problems())
		if !c.Matched() {
			cost++
		}
		if bestCost < 0 || cost < bestCost {
			best, bestCost = a, cost
		}
	}
	return best
}
