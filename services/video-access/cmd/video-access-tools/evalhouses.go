package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
)

// houseCheck — сверка адресов набора со справочником домов (как в decide):
// дом по адресу формы (если есть улица и дом), иначе по адресу ЕГРН. Плюс
// подсказки синонимов: адрес ЕГРН (без квартиры), который не нашёл дом, —
// в файл в out/ (адреса домов; в консоль — только количества).
type houseCheck struct {
	dir     *houses.Directory
	maxDist int
	stats   map[string]int
	// suggestions — ключ: id дома + ключ адреса.
	suggestions map[string]*aliasSuggestion
}

type aliasSuggestion struct {
	HouseID string `yaml:"house_id,omitempty"` // пусто — дом по адресу формы не известен
	Alias   string `yaml:"alias"`
	Deals   int    `yaml:"deals"`
}

func newHouseCheck(dir *houses.Directory, maxDist int) *houseCheck {
	return &houseCheck{dir: dir, maxDist: maxDist, stats: map[string]int{}, suggestions: map[string]*aliasSuggestion{}}
}

func findLabel(r houses.Result) string {
	switch r {
	case houses.Found:
		return "найден"
	case houses.Ambiguous:
		return "несколько совпадений"
	case houses.CorpusUnknown:
		return "корпус не определён"
	}
	return "не найден"
}

func (hc *houseCheck) add(row evalRow) {
	dh, dres := hc.decideHouse(row)
	if row.ipeye {
		hc.stats["IPEYE-заявок"]++
		hc.stats["IPEYE: дом "+findLabel(dres)]++
		// Как decide, кроме email (evaluate его не читает): документы, дом с
		// камерами, лицевой счёт; группа IPEYE — как если бы была заполнена.
		if dres == houses.Found && !dh.Cameras {
			hc.stats["IPEYE: дом найден, но в нём нет камер"]++
		}
		if dres == houses.Found && dh.Cameras && !dh.CamerasVerified {
			hc.stats["IPEYE: дом с камерами, не подтверждёнными"]++
		}
		if dres == houses.Found && dh.Cameras && row.result.Verdict == docs.VerdictPass && row.hasAccount {
			hc.stats["IPEYE: PASS, если у всех домов с камерами есть группа IPEYE (в т. ч. неподтверждённые)"]++
			if dh.CamerasVerified {
				hc.stats["IPEYE: PASS, если у всех домов с камерами есть группа IPEYE (камеры подтверждены)"]++
			}
			if strings.TrimSpace(dh.IPEYEGroup) != "" {
				hc.stats["IPEYE: PASS с текущими группами"]++
			}
		}
	}
	form := row.dealAddress
	var egrn docs.Address
	if row.egrn.AddressFound && row.result.EGRNAddress.House != "" {
		egrn = row.result.EGRNAddress // из нескольких объектов — ближайший к адресу формы
		egrn.Flat = ""
	}
	var formHouse houses.House
	formRes := houses.NotFound
	switch {
	case form.Street != "" && form.House != "":
		formHouse, formRes = hc.dir.Find(form, hc.maxDist)
		hc.stats["дом по адресу формы: "+findLabel(formRes)]++
	case egrn.House != "":
		h, res := hc.dir.Find(egrn, hc.maxDist)
		hc.stats["дом по адресу ЕГРН (в форме адреса нет): "+findLabel(res)]++
		if res == houses.Found && strings.TrimSpace(h.IPEYEGroup) == "" {
			hc.stats["  из найденных без группы IPEYE"]++
		}
		if res == houses.NotFound {
			hc.suggest("", egrn)
		}
		return
	default:
		hc.stats["адреса нет ни в форме, ни в ЕГРН"]++
		return
	}
	if egrn.House == "" {
		return
	}
	// Есть оба адреса: находит ли адрес ЕГРН тот же дом.
	h, res := hc.dir.Find(egrn, hc.maxDist)
	switch {
	case formRes != houses.Found:
	case res == houses.Found && h.ID == formHouse.ID:
		hc.stats["адрес ЕГРН находит тот же дом, что форма"]++
	case docs.CompareAddress(egrn, form, hc.maxDist).House == docs.CompMatch:
		// Номер дома тот же, а дом не найден — другое написание улицы: синоним.
		hc.stats["адрес ЕГРН не находит дом формы (кандидат в синонимы)"]++
		hc.suggest(formHouse.ID, egrn)
	default:
		hc.stats["адрес ЕГРН — другой дом (номер дома не совпал)"]++
	}
}

// decideHouse — дом заявки, как в рабочем цикле (service.decide): по адресу
// формы, если в нём есть улица и дом, иначе по адресу ЕГРН.
func (hc *houseCheck) decideHouse(row evalRow) (houses.House, houses.Result) {
	switch {
	case row.dealAddress.Street != "" && row.dealAddress.House != "":
		return hc.dir.Find(row.dealAddress, hc.maxDist)
	case row.egrn.AddressFound && row.result.EGRNAddress.House != "":
		return hc.dir.Find(row.result.EGRNAddress, hc.maxDist)
	}
	return houses.House{}, houses.NotFound
}

func (hc *houseCheck) suggest(id string, a docs.Address) {
	key := id + "|" + docs.HouseKey(a)
	if s := hc.suggestions[key]; s != nil {
		s.Deals++
		return
	}
	hc.suggestions[key] = &aliasSuggestion{HouseID: id, Alias: a.String(), Deals: 1}
}

func (hc *houseCheck) print(w io.Writer) {
	fmt.Fprintln(w, "\nСправочник домов (как в рабочем цикле):")
	var ks []string
	for k := range hc.stats {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	tw := newTable(w)
	for _, k := range ks {
		fmt.Fprintf(tw, "  %s\t%d\n", k, hc.stats[k])
	}
	tw.Flush()
}

// save записывает подсказки синонимов (адреса домов без квартир) и
// возвращает их число.
func (hc *houseCheck) save(path string) (int, error) {
	var list []*aliasSuggestion
	for _, s := range hc.suggestions {
		list = append(list, s)
	}
	if len(list) == 0 {
		return 0, nil
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Deals != list[j].Deals {
			return list[i].Deals > list[j].Deals
		}
		return list[i].HouseID+list[i].Alias < list[j].HouseID+list[j].Alias
	})
	data, err := yaml.Marshal(map[string]any{"suggestions": list})
	if err != nil {
		return 0, err
	}
	head := "# Подсказки синонимов для houses.yaml (aliases): адреса домов из выписок ЕГРН,\n" +
		"# которые не нашли дом в справочнике. house_id — дом по адресу формы той же заявки\n" +
		"# (пусто — в форме адреса не было). Проверьте и перенесите в aliases нужного дома.\n"
	return len(list), os.WriteFile(path, append([]byte(head), data...), 0o600)
}
