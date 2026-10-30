package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// houses-ipeye — камеры домов по уже выданным доступам: архивные IPEYE-заявки
// (логин из поля «Логин заявителя» и дом по адресу формы или из сводки evaluate)
// сопоставляются с псевдопользователями ЛК IPEYE и их правами. Для каждого дома —
// сколько жильцов сопоставлено, какие группы камер они видят, расхождения со
// справочником и предложение ipeye_group / ipeye_group_ids / cameras / cameras_verified.
//
// Персональные данные: логины жильцов не выводятся (только количества); в
// консоль и в файл предложения — только адреса домов и названия групп (не ПДн).

func runHousesIPEYE(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("houses-ipeye", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common    commonFlags
		path      string
		stagesArg string
		summaries app.StringsFlag
		outPath   string
		writePfx  bool
		proposed  bool
	)
	common.register(fs)
	fs.StringVar(&path, "houses", "", "справочник домов (по умолчанию service.houses_file)")
	fs.StringVar(&stagesArg, "stages", "C5:WON,C5:FINAL_INVOICE", "стадии архива выданных доступов (через запятую)")
	fs.Var(&summaries, "summary", "сводка evaluate out/summary-*.csv: дом по ЕГРН для сделок без адреса в форме (можно несколько раз)")
	fs.StringVar(&outPath, "out", "", "файл предложения (по умолчанию out/houses-ipeye-<дата>.yaml)")
	fs.BoolVar(&writePfx, "write-prefixes", false, "записать в справочник login_prefix, найденные по логинам, и login_patterns (с копией файла)")
	fs.BoolVar(&proposed, "with-proposed", false, "с --write-prefixes: записать и предложенные префиксы домов без логинов")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools houses-ipeye — камеры домов по выданным доступам IPEYE (только чтение портала и IPEYE)")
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
	ipc, err := app.NewIPEYEGateway(a.cfg, a.log)
	if err != nil {
		return err
	}
	fromSummary := map[int64]string{}
	for _, s := range summaries {
		if err := readSummaryHouses(s, fromSummary); err != nil {
			return err
		}
	}

	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	lk := requests.NewLookup(fields, nil)
	text := func(d bitrix.Deal, code string) string {
		raw, ok := d.Fields[code]
		if !ok || code == "" {
			return ""
		}
		meta, ok := lk.Fields[code]
		if !ok {
			meta = bitrix.FieldMeta{Code: code}
		}
		return strings.TrimSpace(requests.FormatValue(meta, raw, lk))
	}
	sc, dc := a.cfg.Service, a.cfg.Documents
	title := newFormsMatcher(sc.Forms)
	var deals []archiveDeal
	stat := archiveStat{byStage: map[string]int{}}
	for _, stage := range strings.Split(stagesArg, ",") {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			continue
		}
		cat := sc.CategoryID
		err := a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &cat, StageIDs: []string{stage}}, func(d bitrix.Deal) bool {
			if !title.Match(d.Title) {
				return true
			}
			stat.byStage[stage]++
			ad := archiveDeal{id: d.ID, login: text(d, sc.LoginField)}
			addr := formAddress(dc, func(code string) string { return text(d, code) }, false)
			if addr.Street != "" && addr.House != "" {
				if h, res := dir.Find(addr, dc.AddressMaxDistance); res == houses.Found {
					ad.house, ad.houseFrom = h.ID, "форма"
				}
			}
			if ad.house == "" && fromSummary[d.ID] != "" {
				ad.house, ad.houseFrom = fromSummary[d.ID], "ЕГРН"
			}
			deals = append(deals, ad)
			return true
		})
		if err != nil {
			return err
		}
	}
	snap, err := ipc.Snapshot(ctx)
	if err != nil {
		return err
	}
	rep := analyzeArchive(dir, deals, snap)
	printArchive(stdout, path, stat, rep, dir, snap)
	byLogin, other := residentsByLogin(snap, dir)
	printResidentsByLogin(stdout, snap, byLogin, other)
	prefixes := housePrefixes(snap, dir)
	printPrefixes(stdout, prefixes)
	templates := houseTemplates(snap, dir, prefixes)
	printTemplates(stdout, templates)
	if writePfx {
		if err := writeLoginPrefixes(stdout, path, dir, prefixes, templates, proposed); err != nil {
			return err
		}
	}

	if outPath == "" {
		outPath = filepath.Join("out", "houses-ipeye-"+time.Now().Format("2006-01-02")+".yaml")
	}
	props := buildProposals(rep, byLogin, snap)
	printProposals(stdout, props)
	if err := writeProposal(outPath, props); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nПредложение (только дома и группы, без ПДн): %s\n", outPath)
	fmt.Fprintln(stdout, "houses.yaml не изменён: правки — после подтверждения владельцем, с копией справочника.")
	return nil
}

// readSummaryHouses — дом сделки из сводки evaluate (колонки deal_id и house: «found:h0001»).
func readSummaryHouses(path string, out map[int64]string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = ';'
	rows, err := r.ReadAll()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if len(rows) == 0 {
		return nil
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[h] = i
	}
	di, ok1 := col["deal_id"]
	hi, ok2 := col["house"]
	if !ok1 || !ok2 {
		return fmt.Errorf("%s: нет колонок deal_id и house", path)
	}
	for _, row := range rows[1:] {
		id, err := strconv.ParseInt(row[di], 10, 64)
		if err != nil {
			continue
		}
		if h, ok := strings.CutPrefix(row[hi], "found:"); ok {
			out[id] = h
		}
	}
	return nil
}

type archiveDeal struct {
	id        int64
	login     string // ПДн — не выводить
	house     string
	houseFrom string // форма | ЕГРН
}

type archiveStat struct {
	byStage map[string]int
}

// houseEvidence — что видят жильцы дома по данным IPEYE.
type houseEvidence struct {
	house     houses.House
	deals     int            // архивных заявок с этим домом
	withLogin int            // из них с логином в сделке
	matched   int            // логин найден в ЛК
	noRights  int            // найден, но прав на камеры нет
	combos    map[string]int // набор групп (id через «,») → жильцов
	partial   int            // жильцов, видящих группу не целиком
	groups    map[int64]int  // группа → жильцов
}

type archiveReport struct {
	deals, withLogin, matched, noHouse, notFound int
	// byHow — как найден псевдопользователь: field (поле «Логин заявителя»).
	byHow   map[string]int
	byHouse map[string]*houseEvidence
}

// guessUser — псевдопользователь заявки по полю «Логин заявителя». (Логин
// «префикс_kvквартира» здесь не составить: квартиры архивных IPEYE-заявок есть
// только в ЕГРН — его проверяет теневой run.)
func guessUser(d archiveDeal, snap *ipeye.Snapshot) (ipeye.PseudoUser, string, bool) {
	if d.login == "" {
		return ipeye.PseudoUser{}, "", false
	}
	u, ok := snap.FindUser(d.login)
	return u, "field", ok
}

func analyzeArchive(dir *houses.Directory, deals []archiveDeal, snap *ipeye.Snapshot) archiveReport {
	rep := archiveReport{byHouse: map[string]*houseEvidence{}, byHow: map[string]int{}}
	for _, d := range deals {
		rep.deals++
		if d.login != "" {
			rep.withLogin++
		}
		u, how, ok := guessUser(d, snap)
		if ok {
			rep.matched++
			rep.byHow[how]++
		} else {
			rep.notFound++
		}
		if d.house == "" {
			rep.noHouse++
			continue
		}
		ev := rep.byHouse[d.house]
		if ev == nil {
			h, _ := dir.ByID(d.house)
			ev = &houseEvidence{house: h, combos: map[string]int{}, groups: map[int64]int{}}
			rep.byHouse[d.house] = ev
		}
		ev.deals++
		if d.login != "" {
			ev.withLogin++
		}
		if !ok {
			continue
		}
		ev.matched++
		cams := snap.UserCameras(u.ID)
		set := map[int64]int{}
		for dc, r := range cams {
			if !r.OnlinePlay {
				continue
			}
			dev, _ := snap.Device(dc)
			set[dev.GroupID]++
		}
		if len(set) == 0 {
			ev.noRights++
			continue
		}
		var ids []string
		for _, gid := range sortedIDs(set) {
			ids = append(ids, strconv.FormatInt(gid, 10))
			ev.groups[gid]++
			if set[gid] < len(snap.GroupCameras([]int64{gid})) {
				ev.partial++
			}
		}
		ev.combos[strings.Join(ids, ",")]++
	}
	return rep
}

// proposal — предложение по дому.
type proposal struct {
	ID              string  `yaml:"id"`
	Address         string  `yaml:"address"`
	Residents       int     `yaml:"residents"`
	IPEYEGroup      string  `yaml:"ipeye_group"`
	IPEYEGroupIDs   []int64 `yaml:"ipeye_group_ids,flow"`
	Cameras         bool    `yaml:"cameras"`
	CamerasVerified bool    `yaml:"cameras_verified"`
	Note            string  `yaml:"note,omitempty"`
}

// topCombo — самый частый набор групп у жильцов дома и доля жильцов с ним.
func (ev *houseEvidence) topCombo() ([]int64, int) {
	best, n := "", 0
	for c, k := range ev.combos {
		if k > n || k == n && c < best {
			best, n = c, k
		}
	}
	var ids []int64
	for _, s := range strings.Split(best, ",") {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, n
}

func groupLabel(snap *ipeye.Snapshot, id int64) string {
	for _, g := range snap.Groups {
		if g.ID == id {
			return g.Name
		}
	}
	var cand []string
	for _, g := range snap.Groups {
		for _, c := range g.Candidates {
			if c == id {
				cand = append(cand, g.Name)
			}
		}
	}
	if len(cand) > 0 {
		return "одна из: " + strings.Join(cand, " | ")
	}
	return "?"
}

func printArchive(w io.Writer, path string, st archiveStat, rep archiveReport, dir *houses.Directory, snap *ipeye.Snapshot) {
	fmt.Fprintln(w, "== Камеры домов по выданным доступам IPEYE ==")
	var stages []string
	for s, n := range st.byStage {
		stages = append(stages, fmt.Sprintf("%s: %d", s, n))
	}
	sort.Strings(stages)
	fmt.Fprintf(w, "Архивных IPEYE-заявок: %d (%s); с логином в поле сделки: %d; псевдопользователь по нему найден: %d, не найден: %d; дом не определён: %d\n",
		rep.deals, strings.Join(stages, ", "), rep.withLogin, rep.byHow["field"], rep.withLogin-rep.byHow["field"], rep.noHouse)
	fmt.Fprintf(w, "ЛК IPEYE: псевдопользователей %d, камер %d, групп %d\n\n", len(snap.Users), len(snap.Devices), len(snap.Groups))

	ids := make([]string, 0, len(rep.byHouse))
	for id := range rep.byHouse {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ev := rep.byHouse[id]
		h := ev.house
		fmt.Fprintf(w, "%s %s: заявок %d, с логином %d, жильцов найдено в ЛК %d", id, houseLabel(h), ev.deals, ev.withLogin, ev.matched)
		if ev.noRights > 0 {
			fmt.Fprintf(w, " (без прав: %d)", ev.noRights)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "    справочник: cameras=%v cameras_verified=%v ipeye_group=%q ipeye_group_ids=%v\n",
			h.Cameras, h.CamerasVerified, h.IPEYEGroup, h.IPEYEGroupIDs)
		var combos []string
		for c := range ev.combos {
			combos = append(combos, c)
		}
		sort.Slice(combos, func(i, j int) bool { return ev.combos[combos[i]] > ev.combos[combos[j]] })
		for _, c := range combos {
			var names []string
			for _, s := range strings.Split(c, ",") {
				gid, _ := strconv.ParseInt(s, 10, 64)
				names = append(names, fmt.Sprintf("%d «%s» (%d кам.)", gid, groupLabel(snap, gid), len(snap.GroupCameras([]int64{gid}))))
			}
			fmt.Fprintf(w, "    %d жил.: %s\n", ev.combos[c], strings.Join(names, " + "))
		}
		if ev.partial > 0 {
			fmt.Fprintf(w, "    видят группу не целиком: %d раз(а)\n", ev.partial)
		}
		for _, d := range ev.discrepancies(snap) {
			fmt.Fprintf(w, "    ! %s\n", d)
		}
	}
	// Наборы групп у всех псевдопользователей ЛК (без логинов).
	combos := map[string]int{}
	noRights := 0
	for _, u := range snap.Users {
		set := map[int64]int{}
		for dc, r := range snap.UserCameras(u.ID) {
			if r.OnlinePlay {
				dev, _ := snap.Device(dc)
				set[dev.GroupID]++
			}
		}
		if len(set) == 0 {
			noRights++
			continue
		}
		var key []string
		for _, gid := range sortedIDs(set) {
			mark := ""
			if set[gid] < len(snap.GroupCameras([]int64{gid})) {
				mark = "~" // группа видна не целиком
			}
			key = append(key, strconv.FormatInt(gid, 10)+mark)
		}
		combos[strings.Join(key, ",")]++
	}
	var keys []string
	for k := range combos {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return combos[keys[i]] > combos[keys[j]] || combos[keys[i]] == combos[keys[j]] && keys[i] < keys[j]
	})
	fmt.Fprintf(w, "\nНаборы групп у всех псевдопользователей ЛК (%d, без прав: %d; «~» — группа видна не целиком):\n", len(snap.Users), noRights)
	for _, k := range keys {
		var names []string
		for _, s := range strings.Split(k, ",") {
			gid, _ := strconv.ParseInt(strings.TrimSuffix(s, "~"), 10, 64)
			names = append(names, fmt.Sprintf("%s «%s»", s, groupLabel(snap, gid)))
		}
		fmt.Fprintf(w, "  %3d × %s\n", combos[k], strings.Join(names, " + "))
	}

	// Группы IPEYE, которых никто из архива не видит, — по названию.
	fmt.Fprintln(w, "\nГруппы IPEYE и дома справочника по названию группы:")
	tw := newTable(w)
	for _, g := range snap.Groups {
		seen := 0
		for _, ev := range rep.byHouse {
			if g.ID != 0 {
				seen += ev.groups[g.ID]
			}
		}
		var hs []string
		for _, h := range housesByGroupName(g.Name, dir) {
			hs = append(hs, h.ID+" "+houseLabel(h))
		}
		id := "?"
		if g.ID != 0 {
			id = strconv.FormatInt(g.ID, 10)
		}
		fmt.Fprintf(tw, "  %s\t%s\tжильцов архива: %d\t%s\n", id, g.Name, seen, orDash(strings.Join(hs, "; ")))
	}
	tw.Flush()
}

// discrepancies — расхождения данных IPEYE со справочником.
func (ev *houseEvidence) discrepancies(snap *ipeye.Snapshot) []string {
	var out []string
	h := ev.house
	if ev.matched-ev.noRights > 0 {
		if !h.Cameras {
			out = append(out, "у жильцов есть доступ к камерам, а в справочнике cameras: false")
		}
		if !h.CamerasVerified {
			out = append(out, "камеры подтверждены выданными доступами, а в справочнике cameras_verified: false")
		}
		top, n := ev.topCombo()
		if len(h.IPEYEGroupIDs) > 0 && fmt.Sprint(top) != fmt.Sprint(h.IPEYEGroupIDs) {
			out = append(out, fmt.Sprintf("ipeye_group_ids %v ≠ самому частому набору у жильцов %v (%d жил.)", h.IPEYEGroupIDs, top, n))
		}
		if len(ev.combos) > 1 {
			out = append(out, fmt.Sprintf("у жильцов %d разных наборов групп — проверьте, какой правильный", len(ev.combos)))
		}
	}
	return out
}

// writeProposal пишет предложение по домам с данными IPEYE.
// buildProposals — предложение по домам: группы — самый частый набор у жильцов
// (по архивным заявкам, иначе по логинам); камеры подтверждены, если у жильцов
// есть доступ. Дома без данных IPEYE не предлагаются.
func buildProposals(rep archiveReport, byLogin map[string]*loginEvidence, snap *ipeye.Snapshot) []proposal {
	seen := map[string]houses.House{}
	for id, ev := range rep.byHouse {
		seen[id] = ev.house
	}
	for id, ev := range byLogin {
		seen[id] = ev.house
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []proposal
	for _, id := range ids {
		h := seen[id]
		p := proposal{ID: id, Address: houseLabel(h), IPEYEGroup: h.IPEYEGroup, IPEYEGroupIDs: h.IPEYEGroupIDs,
			Cameras: h.Cameras, CamerasVerified: h.CamerasVerified}
		var combos map[string]int
		users, noRights, src := 0, 0, ""
		if ev := rep.byHouse[id]; ev != nil && ev.matched-ev.noRights > 0 {
			combos, users, noRights, src = ev.combos, ev.matched, ev.noRights, "архивные заявки"
		} else if ev := byLogin[id]; ev != nil {
			combos, users, noRights, src = ev.combos, ev.users, ev.noRights, "логины"
		}
		p.Residents = users - noRights
		if len(h.RequiredGroupIDs) > 0 {
			// Обязательный набор групп задан владельцем (подъезд и этаж назначает сотрудник) — не трогаем.
			p.Note = fmt.Sprintf("обязательные группы заданы в справочнике; жильцов с правами %d (%s)", p.Residents, src)
			out = append(out, p)
			continue
		}
		if p.Residents == 0 {
			if users > 0 {
				p.Note = fmt.Sprintf("жильцов по логинам %d, прав на камеры ни у кого нет — уточнить", users)
				out = append(out, p)
			}
			continue
		}
		if 2*p.Residents < users {
			// Доступ лишь у меньшинства жильцов (например, паркинг) — не свидетельство о камерах дома.
			p.Note = fmt.Sprintf("доступ к камерам лишь у %d из %d жильцов (%s) — не предлагаю, уточнить", p.Residents, users, src)
			out = append(out, p)
			continue
		}
		top, n := (&houseEvidence{combos: combos}).topCombo()
		var names []string
		for _, gid := range top {
			names = append(names, groupLabel(snap, gid))
		}
		p.IPEYEGroupIDs, p.IPEYEGroup, p.Cameras, p.CamerasVerified = top, strings.Join(names, "; "), true, true
		p.Note = fmt.Sprintf("набор групп у %d из %d жильцов с правами (%s); разных наборов: %d", n, p.Residents, src, len(combos))
		out = append(out, p)
	}
	return out
}

func printProposals(w io.Writer, props []proposal) {
	fmt.Fprintln(w, "\n== Предложение для houses.yaml (по данным IPEYE) ==")
	tw := newTable(w)
	for _, p := range props {
		fmt.Fprintf(tw, "  %s\t%s\tcameras=%v verified=%v\tipeye_group=%q ipeye_group_ids=%v\t%s\n",
			p.ID, p.Address, p.Cameras, p.CamerasVerified, p.IPEYEGroup, p.IPEYEGroupIDs, p.Note)
	}
	tw.Flush()
}

func writeProposal(path string, out []proposal) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(map[string]any{"proposals": out})
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// housesByGroupName — дома справочника, на которые похоже название группы
// IPEYE: слово улицы (от 3 букв, по началу) и номер дома; для микрорайона —
// номер микрорайона и номер дома («МКД 17.1/2» → мкр 17, д. 1/2).
func housesByGroupName(name string, dir *houses.Directory) []houses.House {
	words, nums := groupWordsAndNumbers(name)
	if len(nums) == 0 {
		return nil
	}
	var out []houses.House
	for _, h := range dir.Houses {
		num := strings.ToLower(strings.TrimSpace(h.House))
		if !nums[num] {
			continue
		}
		street := strings.ToLower(h.Street)
		if d, ok := strings.CutPrefix(street, "мкр "); ok {
			if nums[strings.TrimSpace(d)] {
				out = append(out, h)
			}
			continue
		}
		for _, sw := range strings.FieldsFunc(street, func(r rune) bool { return !unicode.IsLetter(r) }) {
			matched := false
			for w := range words {
				wr, sr := []rune(w), []rune(sw)
				k := min(4, len(wr))
				if len(sr) >= k && string(sr[:k]) == string(wr[:k]) {
					matched = true
				}
			}
			if matched {
				out = append(out, h)
				break
			}
		}
	}
	return out
}

// groupWordsAndNumbers — слова (от 3 букв) и номера названия группы; «17.1/2» —
// номера «17» и «1/2», «КУГ2» — слово «куг» и номер «2».
func groupWordsAndNumbers(name string) (map[string]bool, map[string]bool) {
	words, nums := map[string]bool{}, map[string]bool{}
	s := strings.ToLower(name)
	var cur []rune
	flush := func() {
		t := strings.Trim(string(cur), "/")
		cur = cur[:0]
		if t == "" {
			return
		}
		if strings.IndexFunc(t, unicode.IsDigit) >= 0 {
			nums[t] = true
			return
		}
		if len([]rune(t)) >= 3 && t != "мкд" {
			words[t] = true
		}
	}
	prevDigit := false
	for _, r := range s {
		isDigit := unicode.IsDigit(r)
		switch {
		case unicode.IsLetter(r):
			if prevDigit && len(cur) > 0 {
				flush()
			}
			cur = append(cur, r)
		case isDigit, r == '/':
			if len(cur) > 0 && unicode.IsLetter(cur[len(cur)-1]) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
		prevDigit = isDigit || r == '/'
	}
	flush()
	return words, nums
}
