package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// houses-check — состояние справочника домов: дома с камерами без группы IPEYE, дома без
// сделок за период, адреса из недавних сделок, не нашедшие дом. Выводит только
// адреса домов (без квартир и людей) и количества.

func runHousesCheck(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("houses-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common     commonFlags
		path       string
		recentDays int
		idleDays   int
	)
	common.register(fs)
	fs.StringVar(&path, "houses", "", "справочник домов (по умолчанию service.houses_file)")
	fs.IntVar(&recentDays, "recent", 90, "за сколько дней искать адреса из сделок, не нашедшие дом")
	fs.IntVar(&idleDays, "idle", 365, "дом без единой сделки за столько дней — в список «без заявок»")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools houses-check — проверка справочника домов по сделкам всех воронок (только чтение портала)")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	if path == "" {
		path = a.cfg.Service.HousesFile
	}
	dir, err := config.LoadHouses(path)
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

	now := time.Now()
	idleSince := now.AddDate(0, 0, -idleDays)
	var deals []dealHouseAddr
	scanned, badTime := 0, 0
	err = a.client.ListDeals(ctx, bitrix.DealQuery{}, func(d bitrix.Deal) bool {
		scanned++
		created, err := time.Parse(time.RFC3339, d.CreatedTime)
		if err != nil {
			badTime++
			return true
		}
		if created.Before(idleSince) {
			return true
		}
		deals = append(deals, dealHouseAddr{
			created: created,
			addr:    formAddress(dc, func(code string) string { return text(d, code) }, false),
		})
		return true
	})
	if err != nil {
		return err
	}
	rep := checkHouses(dir, deals, now.AddDate(0, 0, -recentDays), dc.AddressMaxDistance)

	withCameras := len(dir.Houses) - rep.noCameras
	fmt.Fprintf(stdout, "Справочник %s: домов %d, с камерами %d, из них с группой IPEYE %d\n",
		path, len(dir.Houses), withCameras, withCameras-len(rep.noGroup))
	fmt.Fprintf(stdout, "Просмотрено сделок (все воронки): %d, из них за %d дн.: %d", scanned, idleDays, len(deals))
	if badTime > 0 {
		fmt.Fprintf(stdout, " (без даты создания: %d)", badTime)
	}
	fmt.Fprintln(stdout)

	tw := newTable(stdout)
	fmt.Fprintf(stdout, "\nДома с камерами без группы IPEYE: %d (по числу сделок за %d дн.)\n", len(rep.noGroup), idleDays)
	for _, hs := range rep.noGroup {
		fmt.Fprintf(tw, "  %s\t%s\tсделок: %d\n", hs.house.ID, houseLabel(hs.house), hs.deals)
	}
	tw.Flush()

	fmt.Fprintf(stdout, "\nДома, где камеры не подтверждены (cameras_verified: false): %d — их заявки уходят сотруднику\n", len(rep.unverified))
	for _, hs := range rep.unverified {
		fmt.Fprintf(tw, "  %s\t%s\tкамеры: %s\tсделок: %d\n", hs.house.ID, houseLabel(hs.house), yesNo(hs.house.Cameras), hs.deals)
	}
	tw.Flush()

	fmt.Fprintf(stdout, "\nДома без единой сделки за %d дн.: %d\n", idleDays, len(rep.idle))
	for _, h := range rep.idle {
		fmt.Fprintf(tw, "  %s\t%s\tкамеры: %s\tгруппа: %s\n", h.ID, houseLabel(h), yesNo(h.Cameras), orDash(h.IPEYEGroup))
	}
	tw.Flush()

	fmt.Fprintf(stdout, "\nСделки за %d дн.: %d — дом найден %d, несколько совпадений %d, не найден %d, без улицы/микрорайона или № дома %d\n",
		recentDays, rep.recent, rep.recentFound, rep.recentAmbiguous, rep.recentNotFound, rep.recentNoAddr)
	if len(rep.unmatched) > 0 {
		fmt.Fprintln(stdout, "Адреса, не нашедшие дом (добавьте дом или синоним в houses.yaml):")
		for _, u := range rep.unmatched {
			fmt.Fprintf(tw, "  %s\t%s\tсделок: %d\n", u.addr, findLabel(u.res), u.deals)
		}
		tw.Flush()
	}

	// Сверка с ЛК IPEYE (только чтение).
	if err := a.cfg.RequireIPEYE(); err != nil {
		fmt.Fprintln(stdout, "\nСверка с IPEYE пропущена:", err)
		return nil
	}
	ipc, err := app.NewIPEYEGateway(a.cfg, a.log)
	if err != nil {
		return err
	}
	snap, err := ipc.Snapshot(ctx)
	if err != nil {
		return err
	}
	printIPEYECheck(stdout, snap, compareIPEYE(dir, snap))
	return nil
}

// dealHouseAddr — дата сделки и адрес дома из её формы (без квартиры).
type dealHouseAddr struct {
	created time.Time
	addr    docs.Address
}

type houseDeals struct {
	house houses.House
	deals int
}

type unmatchedAddr struct {
	addr  string
	res   houses.Result
	deals int
}

type housesReport struct {
	noGroup   []houseDeals // с камерами, но без группы, по убыванию сделок за период
	noCameras int          // домов без камер
	// unverified — камеры не подтверждены (cameras_verified: false), по убыванию сделок.
	unverified []houseDeals
	idle       []houses.House // без сделок за период
	recent     int
	// Итоги поиска дома по сделкам последних дней.
	recentFound, recentAmbiguous, recentNotFound, recentNoAddr int
	unmatched                                                  []unmatchedAddr
}

// checkHouses — сделки deals (уже отобранные за период «без заявок»)
// сопоставляются со справочником; recentSince — начало периода для списка
// адресов, не нашедших дом.
func checkHouses(dir *houses.Directory, deals []dealHouseAddr, recentSince time.Time, maxDist int) housesReport {
	var rep housesReport
	count := map[string]int{}
	unmatched := map[string]*unmatchedAddr{}
	for _, d := range deals {
		complete := d.addr.Street != "" && d.addr.House != ""
		var h houses.House
		res := houses.NotFound
		if complete {
			h, res = dir.Find(d.addr, maxDist)
			if res == houses.Found {
				count[h.ID]++
			}
		}
		if d.created.Before(recentSince) {
			continue
		}
		rep.recent++
		switch {
		case !complete:
			rep.recentNoAddr++
		case res == houses.Found:
			rep.recentFound++
		default:
			if res == houses.Ambiguous {
				rep.recentAmbiguous++
			} else {
				rep.recentNotFound++
			}
			key := docs.HouseKey(d.addr)
			if u := unmatched[key]; u != nil {
				u.deals++
			} else {
				unmatched[key] = &unmatchedAddr{addr: d.addr.String(), res: res, deals: 1}
			}
		}
	}
	for _, h := range dir.Houses {
		if !h.CamerasVerified {
			rep.unverified = append(rep.unverified, houseDeals{h, count[h.ID]})
		}
		switch {
		case !h.Cameras:
			rep.noCameras++
		case strings.TrimSpace(h.IPEYEGroup) == "":
			rep.noGroup = append(rep.noGroup, houseDeals{h, count[h.ID]})
		}
		if count[h.ID] == 0 {
			rep.idle = append(rep.idle, h)
		}
	}
	sort.SliceStable(rep.noGroup, func(i, j int) bool { return rep.noGroup[i].deals > rep.noGroup[j].deals })
	sort.SliceStable(rep.unverified, func(i, j int) bool { return rep.unverified[i].deals > rep.unverified[j].deals })
	for _, u := range unmatched {
		rep.unmatched = append(rep.unmatched, *u)
	}
	sort.Slice(rep.unmatched, func(i, j int) bool {
		if rep.unmatched[i].deals != rep.unmatched[j].deals {
			return rep.unmatched[i].deals > rep.unmatched[j].deals
		}
		return rep.unmatched[i].addr < rep.unmatched[j].addr
	})
	return rep
}

// houseLabel — адрес дома из справочника в исходном написании.
func houseLabel(h houses.House) string {
	var parts []string
	for _, s := range []string{h.City, h.Street} {
		if s = strings.TrimSpace(s); s != "" && !docs.IsFormPlaceholder(s) {
			parts = append(parts, s)
		}
	}
	parts = append(parts, "д. "+h.House)
	s := strings.Join(parts, ", ")
	if len(h.Aliases) > 0 {
		s += fmt.Sprintf(" (синонимов: %d)", len(h.Aliases))
	}
	return s
}
