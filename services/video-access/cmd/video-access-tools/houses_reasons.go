package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/store"
)

// houses-reasons — таблица домов по причинам REVIEW, связанным со справочником
// (house_no_cameras, house_cameras_unverified, house_not_found, house_address_unknown)
// по базе состояния `run`. Выводит только адреса домов (город, улица, дом — без квартир
// и людей) и количества; портал только читается (адрес «как в заявке» — из полей формы).

// houseReasons — причины, по которым строится таблица.
var houseReasons = []string{"house_no_cameras", "house_cameras_unverified", "house_not_found", "house_address_unknown"}

// reasonRow — одна строка таблицы: причина + дом.
type reasonRow struct {
	reason  string
	address string         // дом без квартиры
	byForm  map[string]int // заявок по формам
	house   *houses.House  // дом справочника (nil — не определён)
	nearest string         // ближайший дом справочника (для house_not_found)
}

func (r reasonRow) total() int {
	n := 0
	for _, c := range r.byForm {
		n += c
	}
	return n
}

// reasonSource — заявка и её адрес из формы (пустой text — в заявке адреса нет).
type reasonSource struct {
	req  requests.State
	addr docs.Address // для ключа дома
	text string       // «Город, улица, дом» как записано в заявке
}

// buildReasonRows группирует заявки с целевыми причинами по (причина, дом).
func buildReasonRows(reqs []reasonSource, dir *houses.Directory) []reasonRow {
	rows := map[string]*reasonRow{}
	for _, s := range reqs {
		for _, code := range s.req.Reasons {
			if !contains(houseReasons, code) {
				continue
			}
			var key, address string
			var house *houses.House
			if h, ok := dir.ByID(s.req.HouseID); ok {
				key, address, house = "id:"+h.ID, houseText(h), &h
			} else if s.text != "" {
				key, address = "addr:"+docs.HouseKey(s.addr), s.text
			} else {
				key, address = "none", "в заявке адреса нет (дом по ЕГРН)"
			}
			k := code + "|" + key
			row := rows[k]
			if row == nil {
				row = &reasonRow{reason: code, address: address, house: house, byForm: map[string]int{}}
				if code == "house_not_found" && house == nil && s.text != "" {
					row.nearest = nearestHouse(dir, s.addr)
				}
				rows[k] = row
			}
			row.byForm[s.req.Form]++
		}
	}
	out := make([]reasonRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].reason != out[j].reason {
			return reasonOrder(out[i].reason) < reasonOrder(out[j].reason)
		}
		if out[i].total() != out[j].total() {
			return out[i].total() > out[j].total()
		}
		return out[i].address < out[j].address
	})
	return out
}

func reasonOrder(code string) int {
	for i, c := range houseReasons {
		if c == code {
			return i
		}
	}
	return len(houseReasons)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// houseText — «Город, улица, д. N» дома справочника в исходном написании.
func houseText(h houses.House) string {
	var out []string
	for _, p := range []string{h.City, h.Street} {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if h.House != "" {
		out = append(out, "д. "+h.House)
	}
	return strings.Join(out, ", ")
}

// nearestHouse — ближайший по написанию дом справочника (основной адрес и синонимы):
// расстояние правок по улице (вдвое весомее) и по номеру дома, штраф за другой город.
func nearestHouse(dir *houses.Directory, a docs.Address) string {
	parts := func(x docs.Address) (city, street, house string) {
		f := strings.Split(docs.HouseKey(x), "|")
		return f[0], f[1], f[2]
	}
	city, street, house := parts(a)
	best, bestScore := "", -1
	for _, h := range dir.Houses {
		for _, ha := range append([]docs.Address{h.Address()}, h.AliasAddresses()...) {
			c, s, hn := parts(ha)
			score := docs.Levenshtein(street, s)*2 + docs.Levenshtein(house, hn)
			if city != "" && c != "" && city != c {
				score += 3
			}
			if bestScore < 0 || score < bestScore {
				best, bestScore = houseText(h), score
			}
		}
	}
	if best == "" {
		return "—"
	}
	return fmt.Sprintf("%s (расхождение %d)", best, bestScore)
}

func printHouseReasonRows(w io.Writer, rows []reasonRow, forms []string) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "Заявок с этими причинами нет.")
		return
	}
	cur := ""
	var tw *tabwriter.Writer
	for _, r := range rows {
		if r.reason != cur {
			if tw != nil {
				tw.Flush()
			}
			cur = r.reason
			fmt.Fprintf(w, "\n== %s ==\n", cur)
			tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			head := "адрес дома\tвсего"
			for _, f := range forms {
				head += "\t" + f
			}
			head += "\tпрефикс логина\tгруппа IPEYE"
			if cur == "house_not_found" {
				head += "\tближайший дом справочника"
			}
			fmt.Fprintln(tw, head)
		}
		line := fmt.Sprintf("%s\t%d", r.address, r.total())
		for _, f := range forms {
			line += fmt.Sprintf("\t%d", r.byForm[f])
		}
		if r.house != nil {
			line += "\t" + yesNo(len(r.house.LoginTemplates()) > 0) + "\t" + yesNo(strings.TrimSpace(r.house.IPEYEGroup) != "")
		} else {
			line += "\t—\t—"
		}
		if cur == "house_not_found" {
			line += "\t" + r.nearest
		}
		fmt.Fprintln(tw, line)
	}
	tw.Flush()
}

func runHousesReasons(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("houses-reasons", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common commonFlags
		dbPath string
		path   string
	)
	common.register(fs)
	fs.StringVar(&dbPath, "db", "", "база состояния run (по умолчанию service.db_path)")
	fs.StringVar(&path, "houses", "", "справочник домов (по умолчанию service.houses_file)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools houses-reasons — дома по причинам house_no_cameras, house_cameras_unverified, "+
			"house_not_found, house_address_unknown (база run + чтение адресов из сделок)")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	if dbPath == "" {
		dbPath = a.cfg.Service.DBPath
	}
	if path == "" {
		path = a.cfg.Service.HousesFile
	}
	dir, err := config.LoadHouses(path)
	if err != nil {
		return err
	}
	st, err := store.OpenExisting(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	all, err := st.All(ctx)
	if err != nil {
		return err
	}
	var want []requests.State
	var ids []int64
	for _, r := range all {
		for _, c := range r.Reasons {
			if contains(houseReasons, c) {
				want = append(want, r)
				// Адрес из формы нужен там, где дом не определён.
				if r.HouseID == "" {
					ids = append(ids, r.DealID)
				}
				break
			}
		}
	}

	dc := a.cfg.Documents
	texts := map[int64]reasonSource{}
	if len(ids) > 0 {
		fields, err := a.client.DealFields(ctx)
		if err != nil {
			return err
		}
		lk := requests.NewLookup(fields, nil)
		for start := 0; start < len(ids); start += 50 {
			end := min(start+50, len(ids))
			err = a.client.ListDeals(ctx, bitrix.DealQuery{IDs: ids[start:end]}, func(d bitrix.Deal) bool {
				text := func(code string) string {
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
				s := reasonSource{addr: formAddress(dc, text, false)}
				if s.addr.Street != "" && s.addr.House != "" {
					s.text = houseText(houseFromAddress(dc, text))
				}
				texts[d.ID] = s
				return true
			})
			if err != nil {
				return err
			}
		}
	}
	srcs := make([]reasonSource, 0, len(want))
	for _, r := range want {
		s := texts[r.DealID]
		s.req = r
		srcs = append(srcs, s)
	}
	forms := make([]string, 0, len(a.cfg.Service.Forms))
	for _, f := range a.cfg.Service.Forms {
		forms = append(forms, f.ID)
	}
	fmt.Fprintf(stdout, "База %s: заявок %d, из них с причинами по справочнику домов %d\n", dbPath, len(all), len(want))
	printHouseReasonRows(stdout, buildReasonRows(srcs, dir), forms)
	return nil
}
