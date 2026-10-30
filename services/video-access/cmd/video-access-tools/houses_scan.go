package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// formAddress — адрес заявки из полей формы (улица или микрорайон, см. docs.FormAddress).
func formAddress(dc config.Documents, text func(code string) string, withFlat bool) docs.Address {
	p := docs.FormParts{City: text(dc.CityField), House: text(dc.HouseField)}
	if withFlat {
		p.Flat = text(dc.FlatField)
	}
	for _, f := range dc.StreetFields {
		p.Streets = append(p.Streets, text(f))
	}
	for _, f := range dc.DistrictFields {
		p.Districts = append(p.Districts, text(f))
	}
	return docs.FormAddress(p, dc.DistrictCities, dc.AddressMaxDistance)
}

// houseFromAddress — запись справочника по адресу формы в исходном написании
// (не нормализованном): город, улица или «мкр N», номер дома; латинские
// буквы-двойники в номерах — кириллицей.
func houseFromAddress(dc config.Documents, text func(code string) string) houses.House {
	a := formAddress(dc, text, false)
	h := houses.House{House: docs.CyrillicNumber(strings.TrimSpace(text(dc.HouseField)))}
	if a.City != "" {
		h.City = strings.TrimSpace(text(dc.CityField))
	}
	h.Street = firstText(text, dc.StreetFields)
	if a.StreetType == "мкр" {
		h.Street = "мкр " + docs.CyrillicNumber(firstText(text, dc.DistrictFields))
	}
	return h
}

// firstText — первое непустое значение из полей (без списков-заглушек).
func firstText(text func(code string) string, codes []string) string {
	for _, c := range codes {
		if v := text(c); v != "" && !docs.IsFormPlaceholder(v) {
			return v
		}
	}
	return ""
}

// houses-scan собирает адреса домов (город, улица, дом — без квартир и людей)
// из сделок всех воронок. В консоль — только количества: адреса пишутся в файл.

func runHousesScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("houses-scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common  commonFlags
		outPath string
	)
	common.register(fs)
	fs.StringVar(&outPath, "out", "", "куда записать справочник (по умолчанию service.houses_file)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools houses-scan — заготовка справочника домов из адресов в сделках (только чтение портала)")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	if outPath == "" {
		outPath = a.cfg.Service.HousesFile
	}
	existingDir, err := config.LoadHousesOrEmpty(outPath)
	if err != nil {
		return err
	}

	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	lk := requests.NewLookup(fields, nil)
	dc := a.cfg.Documents
	text := func(d bitrix.Deal, code string) string {
		raw, ok := d.Fields[code]
		if !ok || code == "" {
			return ""
		}
		meta, ok := lk.Fields[code]
		if !ok {
			meta = bitrix.FieldMeta{Code: code}
		}
		return strings.Join(strings.Fields(requests.FormatValue(meta, raw, lk)), " ")
	}

	type entry struct {
		house houses.House
		order int
	}
	byKey := map[string]*entry{}
	scanned, withAddr, incomplete, ignored := 0, 0, 0, 0
	// Все воронки: фильтра по categoryId нет. select ["*"] — иначе портал
	// не отдаёт UF-поля под именами UF_CRM_*.
	err = a.client.ListDeals(ctx, bitrix.DealQuery{}, func(d bitrix.Deal) bool {
		scanned++
		if scanned%500 == 0 {
			a.log.Info("houses-scan: просмотрено сделок", "n", scanned)
		}
		addr := formAddress(dc, func(code string) string { return text(d, code) }, false)
		if addr.City == "" && addr.Street == "" && addr.House == "" {
			return true
		}
		withAddr++
		// «Парковка» и т. п. вместо номера — не дом.
		if addr.Street == "" || addr.House == "" || !unicode.IsDigit([]rune(addr.House)[0]) {
			incomplete++
			return true
		}
		if existingDir.IsIgnored(addr) {
			ignored++
			return true
		}
		key := docs.HouseKey(addr)
		if e, ok := byKey[key]; ok {
			e.house.Deals++
			return true
		}
		h := houseFromAddress(dc, func(code string) string { return text(d, code) })
		h.Deals = 1
		byKey[key] = &entry{house: h, order: len(byKey)}
		return true
	})
	if err != nil {
		return err
	}

	entries := make([]*entry, 0, len(byKey))
	for _, e := range byKey {
		entries = append(entries, e)
	}
	// Сначала дома с большим числом сделок — их группы IPEYE заполнять в первую очередь.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].house.Deals != entries[j].house.Deals {
			return entries[i].house.Deals > entries[j].house.Deals
		}
		return entries[i].order < entries[j].order
	})
	scannedHouses := make([]houses.House, 0, len(entries))
	for _, e := range entries {
		scannedHouses = append(scannedHouses, e.house)
	}
	existing := existingDir.Houses
	merged, added := houses.Merge(existing, scannedHouses)
	if err := config.SaveHouses(outPath, merged, existingDir.Ignored); err != nil {
		return err
	}
	withGroup := 0
	for _, h := range merged {
		if strings.TrimSpace(h.IPEYEGroup) != "" {
			withGroup++
		}
	}

	fmt.Fprintf(stdout, "Просмотрено сделок (все воронки): %d\n", scanned)
	fmt.Fprintf(stdout, "  с адресом: %d, из них без улицы или № дома (пропущены): %d, из списка ignored: %d\n", withAddr, incomplete, ignored)
	fmt.Fprintf(stdout, "Уникальных домов найдено: %d\n", len(scannedHouses))
	fmt.Fprintf(stdout, "Справочник %s: домов %d (новых %d, было %d), с группой IPEYE: %d\n",
		outPath, len(merged), added, len(existing), withGroup)

	// Проверка сопоставления: адрес каждого дома из сделок (без квартиры) должен
	// находить ровно один дом справочника — с учётом синонимов (aliases).
	dir := houses.New(merged)
	byRes := map[houses.Result]int{}
	aliases := 0
	for _, h := range merged {
		aliases += len(h.Aliases)
	}
	for _, h := range scannedHouses {
		_, res := dir.Find(h.Address(), a.cfg.Documents.AddressMaxDistance)
		byRes[res]++
	}
	fmt.Fprintf(stdout, "Сопоставление адресов из сделок со справочником (синонимов: %d): найден однозначно %d, несколько совпадений %d, не найден %d\n",
		aliases, byRes[houses.Found], byRes[houses.Ambiguous], byRes[houses.NotFound])
	return nil
}
