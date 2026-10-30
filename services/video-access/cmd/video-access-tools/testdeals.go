package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/bitrixgw"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/store"
)

// testdeals (шаг 7.11) — тестовые контакты и сделки для проверки живого режима.
// Это единственное место, где сервис пишет в CRM: только создание объектов и
// удаление тех, что записаны в test_objects (защита — в bitrix.TestWriter и
// в HTTP-транспорте клиента). Чужие сделки и контакты — только чтение.
//
// ПДн: ФИО, адреса с квартирами, документы и email в консоль не выводятся —
// только ID, метки A–D, числа файлов и адреса домов без квартир.

const testdealsUsage = `video-access-tools testdeals sources|create|show|check|set-egrn|set-email|send-letter|cleanup|verify-deleted

  sources --shadow-db <файл>      кандидаты в источники S1/S2 из теневого прогона (ID и дом без квартиры)
  create  --s1 N --s2 N --shadow-db <файл> --email <адрес> [--logins a,b,c] [--dry-run]
                                  создать тестовые контакты и сделки A–D (запись в CRM)
  show                            объекты из test_objects
  check [--deal N]...             шаг 8: стадия, письма (признаки текста), журнал и права IPEYE тестовых сделок (чтение)
  set-egrn --deal N --from S      шаг 8: выписка сделки S → поле «Выписка ЕГРН» тестовой сделки N, стадия — исходная
  set-email --deal N --email A    шаг 8.1: заменить email контакта тестовой сделки (старое значение удаляется)
  send-letter --deal N            шаг 8.1: повторно отправить письмо жильцу о документах (тем же кодом, что run)
  verify-deleted                  проверка (чтение): объектов из test_objects и тестовых псевдопользователей IPEYE нет
  cleanup                         удалить объекты из test_objects (сначала сделки, потом контакты) и псевдопользователей
                                  IPEYE из ipeye.test_logins, с подтверждением

Общие флаги: --config, --env, --db (база состояния, по умолчанию service.db_path)
`

func runTestDeals(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, testdealsUsage)
		return app.ErrUsage
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "sources", "create", "show", "check", "set-egrn", "set-email", "send-letter", "cleanup", "verify-deleted":
	default:
		fmt.Fprint(stderr, testdealsUsage)
		return app.ErrUsage
	}
	fs := flag.NewFlagSet("testdeals "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common   commonFlags
		dbPath   string
		shadowDB string
		email    string
		logins   string
		s1, s2   int64
		dryRun   bool
		deals    app.DealsFlag
		from     int64
	)
	common.register(fs)
	fs.StringVar(&dbPath, "db", "", "база состояния (по умолчанию service.db_path)")
	fs.StringVar(&shadowDB, "shadow-db", "", "база теневого прогона (только чтение)")
	fs.StringVar(&email, "email", "", "create: базовый email (у метки A — local+s8a@домен); set-email: новый адрес контакта")
	fs.StringVar(&logins, "logins", "test_s8_1,test_s8_2,test_s8_3", "логины сделок: A и B, C, D")
	fs.Int64Var(&s1, "s1", 0, "сделка-источник S1")
	fs.Int64Var(&s2, "s2", 0, "сделка-источник S2")
	fs.BoolVar(&dryRun, "dry-run", false, "только показать план, ничего не писать и не скачивать")
	fs.Var(&deals, "deal", "check, set-egrn: тестовая сделка (check — можно несколько раз)")
	fs.Int64Var(&from, "from", 0, "set-egrn: сделка-источник выписки (только чтение)")
	if err := app.ParseFlags(fs, rest); err != nil {
		return err
	}
	cfg, err := common.Load(fs)
	if err != nil {
		return err
	}
	if dbPath == "" {
		dbPath = cfg.Service.DBPath
	}
	td := &testDeals{cfg: cfg, out: stdout, dbPath: dbPath}
	switch sub {
	case "sources":
		return td.sources(shadowDB)
	case "show":
		return td.show(ctx)
	case "check":
		return td.check(ctx, stderr, deals)
	case "verify-deleted":
		return td.verifyDeleted(ctx, stderr)
	case "set-egrn":
		if len(deals) != 1 || from <= 0 {
			fmt.Fprintln(stderr, "set-egrn: нужны --deal N (одна тестовая сделка) и --from S")
			return app.ErrUsage
		}
		return td.setEGRN(ctx, stderr, deals[0], from)
	case "set-email":
		if len(deals) != 1 || strings.TrimSpace(email) == "" {
			fmt.Fprintln(stderr, "set-email: нужны --deal N (одна тестовая сделка) и --email")
			return app.ErrUsage
		}
		return td.setEmail(ctx, stderr, deals[0], email)
	case "send-letter":
		if len(deals) != 1 {
			fmt.Fprintln(stderr, "send-letter: нужен --deal N (одна тестовая сделка)")
			return app.ErrUsage
		}
		return td.sendLetter(ctx, stderr, deals[0])
	case "create":
		parts := strings.Split(logins, ",")
		if len(parts) != 3 || s1 <= 0 || s2 <= 0 || shadowDB == "" || (!dryRun && strings.TrimSpace(email) == "") {
			fmt.Fprintln(stderr, "create: нужны --s1, --s2, --shadow-db, --email (кроме --dry-run) и ровно три логина в --logins")
			return app.ErrUsage
		}
		return td.create(ctx, stderr, createParams{s1: s1, s2: s2, shadowDB: shadowDB, email: strings.TrimSpace(email),
			logins: [3]string{strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])}, dryRun: dryRun})
	default:
		return td.cleanup(ctx, stderr)
	}
}

type testDeals struct {
	cfg    config.Config
	out    io.Writer
	dbPath string
}

type createParams struct {
	s1, s2   int64
	shadowDB string
	email    string
	logins   [3]string
	dryRun   bool
}

// ---------- sources / show ----------

// shadowRow — строка requests теневой базы (без ПДн).
type shadowRow struct {
	DealID     int64
	Form       string
	Verdict    string
	HouseID    string
	UserResult string
}

// readShadow читает теневую базу только на чтение, не изменяя её.
func readShadow(path string) ([]shadowRow, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+strings.ReplaceAll(path, `\`, "/")+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT deal_id, form, verdict, house_id, user_result FROM requests ORDER BY deal_id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shadowRow
	for rows.Next() {
		var r shadowRow
		if err := rows.Scan(&r.DealID, &r.Form, &r.Verdict, &r.HouseID, &r.UserResult); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sourceHouse проверяет, что сделка — PASS формы form в доме с подтверждёнными камерами.
func sourceHouse(rows []shadowRow, dir *houses.Directory, id int64, form string) (houses.House, error) {
	for _, r := range rows {
		if r.DealID != id {
			continue
		}
		h, ok := dir.ByID(r.HouseID)
		switch {
		case r.Form != form || r.Verdict != "PASS":
			return h, fmt.Errorf("сделка %d: в теневом прогоне форма %q, вердикт %q — нужна форма %q с PASS", id, r.Form, r.Verdict, form)
		case !ok || !h.Cameras || !h.CamerasVerified:
			return h, fmt.Errorf("сделка %d: у дома нет подтверждённых камер", id)
		}
		return h, nil
	}
	return houses.House{}, fmt.Errorf("сделки %d нет в теневой базе", id)
}

func (td *testDeals) sources(shadowDB string) error {
	if shadowDB == "" {
		return errors.New("sources: нужен --shadow-db")
	}
	rows, err := readShadow(shadowDB)
	if err != nil {
		return err
	}
	dir, err := config.LoadHouses(td.cfg.Service.HousesFile)
	if err != nil {
		return err
	}
	byHouse := map[string][]shadowRow{}
	for _, r := range rows {
		if r.Form == "ipeye_access" && r.Verdict == "PASS" {
			if h, ok := dir.ByID(r.HouseID); ok && h.Cameras && h.CamerasVerified {
				byHouse[r.HouseID] = append(byHouse[r.HouseID], r)
			}
		}
	}
	ids := make([]string, 0, len(byHouse))
	for id := range byHouse {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tw := tabwriter.NewWriter(td.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "дом\tсделка\tпуть выдачи")
	for _, id := range ids {
		h, _ := dir.ByID(id)
		for _, r := range byHouse[id] {
			fmt.Fprintf(tw, "%s\t%d\t%s\n", houseLabel(h), r.DealID, r.UserResult)
		}
	}
	return tw.Flush()
}

func (td *testDeals) show(ctx context.Context) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	objs, err := st.TestObjects(ctx, false)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(td.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "вид\tID\tметка\tсоздан\tудалён")
	for _, o := range objs {
		deleted := "-"
		if !o.DeletedAt.IsZero() {
			deleted = o.DeletedAt.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", o.Kind, o.ID, o.Label, o.CreatedAt.Format("2006-01-02 15:04"), deleted)
	}
	return tw.Flush()
}

// ---------- create ----------

// testSource — сделка-источник: поля читаются, документы держатся только в памяти.
type testSource struct {
	deal     bitrix.Deal
	contact  bitrix.Contact
	passport []bitrix.File
	egrn     []bitrix.File
}

func (s *testSource) wipe() {
	for _, f := range append(append([]bitrix.File{}, s.passport...), s.egrn...) {
		clear(f.Data)
	}
}

func readDeal(ctx context.Context, c *bitrixgw.Client, id int64) (bitrix.Deal, error) {
	var found *bitrix.Deal
	err := c.ListDeals(ctx, bitrix.DealQuery{IDs: []int64{id}}, func(d bitrix.Deal) bool {
		found = &d
		return false
	})
	if err != nil {
		return bitrix.Deal{}, err
	}
	if found == nil {
		return bitrix.Deal{}, fmt.Errorf("сделка %d не найдена", id)
	}
	return *found, nil
}

func (td *testDeals) download(ctx context.Context, c *bitrixgw.Client, d bitrix.Deal, field string) ([]bitrix.File, error) {
	var out []bitrix.File
	for _, ref := range bitrix.DealFiles(d, field) {
		f, err := c.DownloadFile(ctx, ref, int64(td.cfg.Documents.MaxFileMB)<<20)
		if err != nil {
			return nil, fmt.Errorf("сделка %d: %s: %w", d.ID, ref, err)
		}
		out = append(out, f)
	}
	return out, nil
}

func (td *testDeals) create(ctx context.Context, stderr io.Writer, p createParams) error {
	cfg := td.cfg
	plans := testDealPlans(p.logins)
	if err := checkTestLogins(plans, cfg.IPEYE.TestLogins); err != nil {
		return err
	}
	rows, err := readShadow(p.shadowDB)
	if err != nil {
		return err
	}
	dir, err := config.LoadHouses(cfg.Service.HousesFile)
	if err != nil {
		return err
	}
	h1, err := sourceHouse(rows, dir, p.s1, "ipeye_access")
	if err != nil {
		return err
	}
	h2, err := sourceHouse(rows, dir, p.s2, "ipeye_access")
	if err != nil {
		return err
	}
	if h1.ID == h2.ID {
		return errors.New("S1 и S2 должны быть из разных домов")
	}
	logger, err := app.NewLogger(cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	a, err := newApp(cfg, logger)
	if err != nil {
		return err
	}
	st, err := store.Open(td.dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	live, err := st.TestObjects(ctx, true)
	if err != nil {
		return err
	}
	if len(live) > 0 {
		return fmt.Errorf("в test_objects уже %d неудалённых объектов — сначала testdeals cleanup", len(live))
	}
	titles, err := td.formTitles(ctx, a.client, p.s1, rows)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "S1: сделка %d, дом %s\nS2: сделка %d, дом %s\n", p.s1, houseLabel(h1), p.s2, houseLabel(h2))
	return td.createAll(ctx, a, st, plans, titles, p)
}

// formTitles — названия форм для тестовых сделок: ЕПД-форма — как у S1,
// форма фрагмента — как у любой сделки этой формы из теневой базы.
func (td *testDeals) formTitles(ctx context.Context, c *bitrixgw.Client, s1 int64, rows []shadowRow) (map[string]string, error) {
	d, err := readDeal(ctx, c, s1)
	if err != nil {
		return nil, err
	}
	epd, ok := formTitleBase(d.Title)
	if !ok {
		return nil, errors.New("название сделки S1 не похоже на CRM-форму")
	}
	titles := map[string]string{"ipeye_access": epd}
	for _, r := range rows {
		if r.Form != "video_fragment" {
			continue
		}
		fd, err := readDeal(ctx, c, r.DealID)
		if err != nil {
			return nil, err
		}
		if base, ok := formTitleBase(fd.Title); ok {
			titles["video_fragment"] = base
			break
		}
	}
	if titles["video_fragment"] == "" {
		return nil, errors.New("в теневой базе нет сделки формы video_fragment — название формы не взять")
	}
	return titles, nil
}

// fieldMultiple сообщает, множественное ли UF-поле.
func fieldMultiple(fields []bitrix.FieldMeta, code string) bool {
	for _, f := range fields {
		if f.Code == code {
			return f.IsMultiple
		}
	}
	return false
}

func (td *testDeals) addressFields() []string {
	dc := td.cfg.Documents
	codes := append([]string{dc.CityField, dc.HouseField, dc.FlatField, entranceField}, dc.StreetFields...)
	return append(codes, dc.DistrictFields...)
}

func (td *testDeals) createAll(ctx context.Context, a *cli, st *store.Store, plans []testDealPlan,
	titles map[string]string, p createParams) error {
	dc := td.cfg.Documents
	d1, err := readDeal(ctx, a.client, p.s1)
	if err != nil {
		return err
	}
	d2, err := readDeal(ctx, a.client, p.s2)
	if err != nil {
		return err
	}
	if len(d1.ContactIDs) == 0 {
		return errors.New("у S1 нет контакта: ФИО для тестового контакта взять негде")
	}
	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "файлов: S1 паспорт %d, S1 выписка %d, S2 выписка %d\n",
		len(bitrix.DealFiles(d1, dc.PassportField)), len(bitrix.DealFiles(d1, dc.EGRNField)), len(bitrix.DealFiles(d2, dc.EGRNField)))
	td.printPlan(plans, titles)
	if p.dryRun {
		fmt.Fprintln(td.out, "--dry-run: в CRM ничего не записано")
		return nil
	}

	owner, err := a.client.CurrentUser(ctx)
	if err != nil {
		return err
	}
	s1, s2 := &testSource{deal: d1}, &testSource{deal: d2}
	defer s1.wipe()
	defer s2.wipe()
	if s1.contact, err = a.client.GetContact(ctx, d1.ContactIDs[0]); err != nil {
		return err
	}
	if s1.passport, err = td.download(ctx, a.client, d1, dc.PassportField); err != nil {
		return err
	}
	if s1.egrn, err = td.download(ctx, a.client, d1, dc.EGRNField); err != nil {
		return err
	}
	if s2.egrn, err = td.download(ctx, a.client, d2, dc.EGRNField); err != nil {
		return err
	}
	src := map[string]*testSource{"s1": s1, "s2": s2}
	built := map[string]int64{}
	for _, pl := range plans {
		id, err := td.createOne(ctx, a.client, st, createInput{
			plan: pl, title: testDealTitle(titles[pl.Form]), owner: owner.ID, email: p.email,
			addr: src[pl.Address], s1: s1, egrn: src[pl.EGRN], fields: fields,
		})
		if err != nil {
			return fmt.Errorf("сделка %s: %w (созданное записано в test_objects; убрать — testdeals cleanup)", pl.Label, err)
		}
		built[pl.Label] = id
	}
	if err := td.fixAssignee(ctx, a.client, built, owner.ID); err != nil {
		return err
	}
	return td.verify(ctx, a.client, plans, built, owner.ID)
}

// fixAssignee возвращает ответственным владельца вебхука: портал при создании
// сделки воронки 5 сам назначает ответственного (автоматизация), поле assignedById
// из crm.item.add перезаписывается (проверено 2026-10-28).
func (td *testDeals) fixAssignee(ctx context.Context, c *bitrixgw.Client, built map[string]int64, owner int64) error {
	for _, id := range built {
		d, err := readDeal(ctx, c, id)
		if err != nil {
			return err
		}
		if d.AssignedByID == owner {
			continue
		}
		if err := c.UpdateTestDeal(ctx, id, map[string]any{"assignedById": owner}, nil); err != nil {
			return fmt.Errorf("сделка %d: возврат ответственного: %w", id, err)
		}
	}
	return nil
}

func (td *testDeals) printPlan(plans []testDealPlan, titles map[string]string) {
	tw := tabwriter.NewWriter(td.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "метка\tформа\tадрес\tпаспорт\tвыписка\tлогин\tназвание формы\tчто проверяет")
	for _, pl := range plans {
		egrn := pl.EGRN
		if egrn == "" {
			egrn = "нет"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\tS1\t%s\t%s\t%s\t%s\n", pl.Label, pl.Form, pl.Address, egrn, pl.Login, titles[pl.Form], pl.Purpose)
	}
	tw.Flush()
}

type createInput struct {
	plan   testDealPlan
	title  string
	owner  int64
	email  string
	addr   *testSource // откуда адрес
	s1     *testSource // контакт и паспорт
	egrn   *testSource // откуда выписка (nil — нет)
	fields []bitrix.FieldMeta
}

// createOne создаёт контакт и сделку одной метки через тестовые методы
// bitrix-gateway; каждый созданный объект сразу записывается в test_objects.
func (td *testDeals) createOne(ctx context.Context, c *bitrixgw.Client, st *store.Store, in createInput) (int64, error) {
	cfg, dc := td.cfg, td.cfg.Documents
	cid, err := c.CreateTestContact(ctx, bitrixgw.TestContact{
		Name: in.s1.contact.Name, SecondName: in.s1.contact.SecondName, LastName: in.s1.contact.LastName,
		Email: testEmail(in.email, in.plan.Label), Comment: testContactComment, AssigneeID: in.owner,
	})
	if err != nil {
		return 0, fmt.Errorf("контакт: %w", err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindContact, cid, "контакт "+in.plan.Label); err != nil {
		return 0, err
	}
	f := map[string]any{
		"title": in.title, "stageId": cfg.Service.SourceStage, "assignedById": in.owner,
		"contactIds": []int64{cid}, cfg.Service.AccountField: testAccount, cfg.Service.LoginField: in.plan.Login,
	}
	for _, code := range td.addressFields() {
		if raw := in.addr.deal.Fields[code]; len(raw) > 0 && !bitrix.IsEmpty(raw) {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				f[code] = v
			}
		}
	}
	files := map[string][]bitrixgw.TestFile{}
	if in.plan.Passport {
		files[dc.PassportField] = testFiles(in.s1.passport, "passport")
	}
	if in.egrn != nil {
		files[dc.EGRNField] = testFiles(in.egrn.egrn, "egrn")
	}
	did, err := c.CreateTestDeal(ctx, f, files)
	if err != nil {
		return 0, fmt.Errorf("сделка: %w", err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindDeal, did, in.plan.Label); err != nil {
		return 0, err
	}
	fmt.Fprintf(td.out, "создано: %s — сделка %d, контакт %d\n", in.plan.Label, did, cid)
	return did, nil
}

// testFiles — файлы под нейтральными именами (настоящие могут содержать ФИО);
// одиночное или множественное поле — решает шлюз по описанию поля.
func testFiles(files []bitrix.File, prefix string) []bitrixgw.TestFile {
	up := make([]bitrixgw.TestFile, 0, len(files))
	for i, f := range files {
		up = append(up, bitrixgw.TestFile{Name: prefix + "-" + strconv.Itoa(i+1) + fileExt(f.Name, f.ContentType), Data: f.Data})
	}
	return up
}

// verify перечитывает созданные сделки и сверяет стадию, ответственного, контакт и число файлов.
func (td *testDeals) verify(ctx context.Context, c *bitrixgw.Client, plans []testDealPlan, built map[string]int64, owner int64) error {
	dc := td.cfg.Documents
	bad := 0
	for _, pl := range plans {
		d, err := readDeal(ctx, c, built[pl.Label])
		if err != nil {
			return err
		}
		gotP, gotE := len(bitrix.DealFiles(d, dc.PassportField)), len(bitrix.DealFiles(d, dc.EGRNField))
		ok := d.StageID == td.cfg.Service.SourceStage && d.CategoryID == td.cfg.Service.CategoryID &&
			d.AssignedByID == owner && len(d.ContactIDs) == 1 && gotP > 0 && (gotE > 0) == (pl.EGRN != "")
		status := "ок"
		if !ok {
			bad++
			status = "РАСХОЖДЕНИЕ"
		}
		fmt.Fprintf(td.out, "проверка %s (сделка %d): стадия %s, ответственный %t, контактов %d, файлов: паспорт %d, выписка %d — %s\n",
			pl.Label, d.ID, d.StageID, d.AssignedByID == owner, len(d.ContactIDs), gotP, gotE, status)
	}
	if bad > 0 {
		return fmt.Errorf("расхождений: %d", bad)
	}
	return nil
}

// ---------- cleanup ----------

func (td *testDeals) cleanup(ctx context.Context, stderr io.Writer) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	objs, err := st.TestObjects(ctx, true)
	if err != nil {
		return err
	}
	logger, err := app.NewLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	// IPEYE: удаляются только логины из ipeye.test_logins (их же пропускает режим
	// записи ipeye-gateway test_logins).
	ipc, err := app.NewIPEYEGateway(td.cfg, logger)
	if err != nil {
		return err
	}
	ipUsers, err := td.testUsersInIPEYE(ctx, ipc)
	if err != nil {
		return err
	}
	if len(objs) == 0 && len(ipUsers) == 0 {
		fmt.Fprintln(td.out, "в test_objects нет неудалённых объектов, тестовых псевдопользователей IPEYE нет")
		return nil
	}
	// Сделки раньше контактов.
	sort.SliceStable(objs, func(i, j int) bool { return objs[i].Kind == bitrix.TestKindDeal && objs[j].Kind != bitrix.TestKindDeal })
	fmt.Fprintln(td.out, "Будут удалены ТОЛЬКО эти объекты из test_objects:")
	for _, o := range objs {
		fmt.Fprintf(td.out, "  %s %d (%s)\n", o.Kind, o.ID, o.Label)
	}
	fmt.Fprintln(td.out, "и псевдопользователи IPEYE (только из ipeye.test_logins):")
	for _, l := range ipUsers {
		fmt.Fprintf(td.out, "  %s\n", l)
	}
	fmt.Fprint(td.out, "Введите «да» для подтверждения: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.ToLower(strings.TrimSpace(line)) != "да" {
		return errors.New("не подтверждено — ничего не удалено")
	}
	if err := td.deleteCRM(ctx, st, logger, objs); err != nil {
		return err
	}
	for _, l := range ipUsers {
		if err := ipc.DeletePseudoUser(ctx, l); err != nil && !errors.Is(err, ipeye.ErrUserNotFound) {
			return fmt.Errorf("IPEYE: удаление %s: %w", l, err)
		}
		fmt.Fprintf(td.out, "удалён псевдопользователь IPEYE: %s\n", l)
	}
	return nil
}

// deleteCRM удаляет объекты из test_objects (сначала сделки) и отмечает их в базе.
func (td *testDeals) deleteCRM(ctx context.Context, st *store.Store, logger *slog.Logger, objs []store.TestObject) error {
	if len(objs) == 0 {
		return nil
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return err
	}
	for _, o := range objs {
		del := a.client.DeleteTestDeal
		if o.Kind == bitrix.TestKindContact {
			del = a.client.DeleteTestContact
		}
		if err := del(ctx, o.ID); err != nil && !errors.Is(err, bitrix.ErrNotFound) {
			return fmt.Errorf("удаление %s %d: %w", o.Kind, o.ID, err)
		}
		if err := st.MarkTestObjectDeleted(ctx, o.Kind, o.ID); err != nil {
			return err
		}
		fmt.Fprintf(td.out, "удалено: %s %d\n", o.Kind, o.ID)
	}
	return nil
}
