package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/bitrixgw"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/ipeyegw"
	"bitrix-auto/services/video-access/internal/store"
)

// testdeals check и set-egrn (шаг 8): проверка результата живого прогона по
// тестовым сделкам и подготовка повторной обработки сделки C.
//
// ПДн: тексты писем не выводятся — только признаки (есть ли абзац причины, строка
// логина, название услуги); пароль — никогда. Адреса получателей — тестовые
// (+s8<метка>), логины — только из ipeye.test_logins.

// letterMarkers — признаки письма по тексту шаблонов (templates/*.txt).
var letterMarkers = []struct{ name, text string }{
	{"обращение «Добрый день»", "Добрый день"},
	{"доступ", "Данные для входа в IPEYE"},
	{"строка логина", "Логин:"},
	{"строка пароля", "Пароль:"},
	{"egrn_missing", "К заявке не приложена выписка из ЕГРН"},
	{"owner_mismatch", "заявитель не является собственником"},
	{"просьба прислать документы", "Пришлите, пожалуйста, нужные документы"},
}

// testDealIDs — неудалённые тестовые сделки (или только заданные, если они тестовые).
func testDealIDs(objs []store.TestObject, only app.DealsFlag) ([]int64, error) {
	want := only.IDs()
	var out []int64
	for _, o := range objs {
		if o.Kind == bitrix.TestKindDeal && (want == nil || want[o.ID]) {
			out = append(out, o.ID)
			delete(want, o.ID)
		}
	}
	for id := range want {
		return nil, fmt.Errorf("сделка %d не из test_objects", id)
	}
	return out, nil
}

func (td *testDeals) check(ctx context.Context, stderr io.Writer, only app.DealsFlag) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	objs, err := st.TestObjects(ctx, true)
	if err != nil {
		return err
	}
	ids, err := testDealIDs(objs, only)
	if err != nil {
		return err
	}
	logger, err := app.NewLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return err
	}
	ipc, err := app.NewIPEYEGateway(td.cfg, logger)
	if err != nil {
		return err
	}
	snap, err := ipc.Snapshot(ctx)
	if err != nil {
		return err
	}
	lkUsers, err := td.testUsersLK(ctx, ipc, snap)
	if err != nil {
		return err
	}
	dir, err := config.LoadHouses(td.cfg.Service.HousesFile)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := td.checkDeal(ctx, a.client, st, id, ipeyeState{snap: snap, lk: lkUsers, dir: dir}); err != nil {
			return err
		}
	}
	td.checkTestUsers(snap, lkUsers)
	return nil
}

type ipeyeState struct {
	snap *ipeye.Snapshot
	lk   map[string]ipeyegw.PseudoUser // тестовые логины (в нижнем регистре) → группа и спецправа
	dir  *houses.Directory
}

// testUsersLK — группа и специальные права тестовых логинов, которые есть в ЛК
// (по одному запросу к шлюзу на логин; логины жильцов не читаются).
func (td *testDeals) testUsersLK(ctx context.Context, c *ipeyegw.Client, snap *ipeye.Snapshot) (map[string]ipeyegw.PseudoUser, error) {
	out := map[string]ipeyegw.PseudoUser{}
	for _, l := range td.cfg.IPEYE.TestLogins {
		u, ok := snap.FindUser(l)
		if !ok {
			continue
		}
		pu, err := c.GetPseudoUser(ctx, u.Login)
		if err != nil {
			return nil, err
		}
		out[strings.ToLower(u.Login)] = pu
	}
	return out, nil
}

func (td *testDeals) isTestLogin(login string) bool {
	for _, l := range td.cfg.IPEYE.TestLogins {
		if strings.EqualFold(l, strings.TrimSpace(login)) {
			return true
		}
	}
	return false
}

func (td *testDeals) checkDeal(ctx context.Context, c *bitrixgw.Client, st *store.Store, id int64, ip ipeyeState) error {
	d, err := readDeal(ctx, c, id)
	if err != nil {
		return err
	}
	login := strings.Trim(strings.TrimSpace(string(d.Fields[td.cfg.Service.LoginField])), `"`)
	if !td.isTestLogin(login) {
		login = ipeye.MaskLogin(login)
	}
	fmt.Fprintf(td.out, "\n=== сделка %d: стадия %s, «Логин заявителя» %s, файлов выписки %d\n",
		id, d.StageID, login, len(bitrix.DealFiles(d, td.cfg.Documents.EGRNField)))
	if err := td.printRequest(ctx, st, id); err != nil {
		return err
	}
	acts, err := c.ListDealActivities(ctx, id)
	if err != nil {
		return err
	}
	td.printActivities(acts, login)
	if r, ok, err := st.Get(ctx, id); err == nil && ok && td.isTestLogin(login) {
		td.printAccess(login, r.HouseID, ip)
	}
	return nil
}

func (td *testDeals) printRequest(ctx context.Context, st *store.Store, id int64) error {
	r, ok, err := st.Get(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintln(td.out, "заявка: в базе нет")
		return nil
	}
	fmt.Fprintf(td.out, "заявка: режим %s, статус %s, вердикт %s, причины %s, маршрут %s, путь IPEYE %s, дом %s, попытка %d",
		r.Mode, r.Status, dash(r.Verdict), dash(strings.Join(r.Reasons, ",")), dash(r.Route), dash(r.UserResult), dash(r.HouseID), r.Attempt)
	if r.LastError != "" {
		fmt.Fprintf(td.out, ", ошибка: %s", r.LastError)
	}
	fmt.Fprintln(td.out)
	acts, err := st.Actions(ctx, id)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(td.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  журнал: шаг\tсостояние\tрежим\tначато\tзавершено\tрезультат")
	for _, a := range acts {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", a.Step, a.State, a.Mode, hm(a.StartedAt), hm(a.FinishedAt), dash(a.Result))
	}
	return tw.Flush()
}

func (td *testDeals) printActivities(acts []bitrix.DealActivity, login string) {
	emails, other := 0, map[string]int{}
	for _, a := range acts {
		if a.TypeID != bitrix.ActivityTypeEmail {
			other[fmt.Sprintf("тип %d %s", a.TypeID, a.ProviderID)]++
			continue
		}
		emails++
		dir := "исходящее"
		if a.Direction != bitrix.ActivityDirectionOut {
			dir = "входящее"
		}
		fmt.Fprintf(td.out, "письмо #%d (%s, завершено %t, %s): от %s, кому %s, тема «%s»\n",
			a.ID, dir, a.Completed, a.Created, dash(a.From), dash(strings.Join(a.To, ",")), a.Subject)
		var marks []string
		for _, m := range letterMarkers {
			if strings.Contains(a.Description, m.text) {
				marks = append(marks, m.name)
			}
		}
		for _, f := range td.cfg.Service.Forms {
			if strings.Contains(a.Description, f.ServiceName) {
				marks = append(marks, "услуга "+f.ID)
			}
			if n := strings.TrimSpace(f.ArchiveNotice); n != "" && strings.Contains(a.Description, firstWords(n, 6)) {
				marks = append(marks, "абзац archive_notice "+f.ID)
			}
		}
		if td.isTestLogin(login) && strings.Contains(a.Description, login) {
			marks = append(marks, "логин "+login)
		}
		fmt.Fprintf(td.out, "  в тексте: %s\n", dash(strings.Join(marks, "; ")))
	}
	fmt.Fprintf(td.out, "писем: %d; прочих дел: %v\n", emails, other)
}

// printAccess — права тестового логина по API (эфир и архив ровно на обязательные
// камеры дома) и специальные права по веб-ЛК (в API их нет).
func (td *testDeals) printAccess(login, houseID string, ip ipeyeState) {
	u, ok := ip.snap.FindUser(login)
	if !ok {
		fmt.Fprintf(td.out, "IPEYE: псевдопользователя %s нет\n", login)
		return
	}
	h, ok := ip.dir.ByID(houseID)
	if !ok {
		fmt.Fprintf(td.out, "IPEYE: %s есть (id %d), дом заявки %q не найден в справочнике\n", login, u.ID, houseID)
		return
	}
	required := ip.snap.GroupCameras(h.RequiredGroups())
	chk := ipeye.CheckAccess(ip.snap.UserCameras(u.ID), required)
	fmt.Fprintf(td.out, "IPEYE (API): %s id %d, дом %s (%s, группы %v): камер дома %d, с правами у пользователя %d; "+
		"нет эфира %d, нет архива %d, лишних %d, с правами администратора %d — %s\n",
		login, u.ID, h.ID, houseLabel(h), h.RequiredGroups(), len(required), len(ip.snap.UserCameras(u.ID)),
		len(chk.Missing), len(chk.NoArchive), len(chk.Extra), len(chk.Admin), okText(chk.Match()))
	if lu, ok := ip.lk[strings.ToLower(login)]; ok {
		fmt.Fprintf(td.out, "IPEYE (веб-ЛК): группа псевдопользователей %d, специальные права: %s\n", lu.UserGroupID, specialText(lu.Special))
	}
}

// checkTestUsers — какие тестовые логины есть в ЛК.
func (td *testDeals) checkTestUsers(snap *ipeye.Snapshot, lk map[string]ipeyegw.PseudoUser) {
	fmt.Fprintln(td.out)
	for _, l := range td.cfg.IPEYE.TestLogins {
		u, ok := snap.FindUser(l)
		if !ok {
			fmt.Fprintf(td.out, "IPEYE: %s — нет\n", l)
			continue
		}
		special := "?"
		if lu, ok := lk[strings.ToLower(u.Login)]; ok {
			special = specialText(lu.Special)
		}
		fmt.Fprintf(td.out, "IPEYE: %s — есть (id %d), камер с правами %d, специальные права: %s\n", l, u.ID, len(snap.UserCameras(u.ID)), special)
	}
}

func specialText(s ipeye.SpecialAccess) string {
	if !s.Any() {
		return "нет"
	}
	return s.String()
}

func okText(ok bool) string {
	if ok {
		return "СОВПАДАЕТ"
	}
	return "НЕ СОВПАДАЕТ"
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func hm(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("15:04:05")
}

func firstWords(s string, n int) string {
	w := strings.Fields(s)
	if len(w) > n {
		w = w[:n]
	}
	return strings.Join(w, " ")
}

// setEGRN (шаг 8, п. 8) загружает в поле «Выписка ЕГРН» тестовой сделки выписку
// сделки-источника (файлы — только в памяти, под нейтральными именами) и
// возвращает сделку на исходную стадию — сервис начнёт новую попытку.
func (td *testDeals) setEGRN(ctx context.Context, stderr io.Writer, dealID, from int64) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	objs, err := st.TestObjects(ctx, true)
	if err != nil {
		return err
	}
	if !hasTestObject(objs, bitrix.TestKindDeal, dealID) {
		return fmt.Errorf("сделка %d не из test_objects — запись запрещена", dealID)
	}
	logger, err := app.NewLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return err
	}
	src, err := readDeal(ctx, a.client, from)
	if err != nil {
		return err
	}
	field := td.cfg.Documents.EGRNField
	files, err := td.download(ctx, a.client, src, field)
	defer func() {
		for _, f := range files {
			clear(f.Data)
		}
	}()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("у сделки %d нет файлов выписки", from)
	}
	stage := td.cfg.Service.SourceStage
	if err := a.client.UpdateTestDeal(ctx, dealID, map[string]any{"stageId": stage},
		map[string][]bitrixgw.TestFile{field: testFiles(files, "egrn")}); err != nil {
		return fmt.Errorf("сделка %d: %w", dealID, err)
	}
	d, err := readDeal(ctx, a.client, dealID)
	if err != nil {
		return err
	}
	got := len(bitrix.DealFiles(d, field))
	fmt.Fprintf(td.out, "сделка %d: загружено файлов выписки %d (из сделки %d), стадия %s\n", dealID, got, from, d.StageID)
	if got != len(files) || d.StageID != stage {
		return errors.New("расхождение после записи — проверьте сделку в портале")
	}
	return nil
}

// cleanupIPEYE — тестовые псевдопользователи (только ipeye.test_logins), которые есть в ЛК.
func (td *testDeals) testUsersInIPEYE(ctx context.Context, c *ipeyegw.Client) ([]string, error) {
	users, err := pseudoUsers(ctx, c)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range td.cfg.IPEYE.TestLogins {
		for _, u := range users {
			if strings.EqualFold(u.Login, l) {
				out = append(out, u.Login)
			}
		}
	}
	return out, nil
}

// senderShown — отправитель для вывода: как в конфиге — целиком, иначе с
// маскированным именем (имя может быть именем сотрудника).
func senderShown(raw, configured string) string {
	if raw == "" || raw == configured || !strings.Contains(raw, "<") {
		return raw
	}
	return maskSender(raw)
}

// verifyDeleted (только чтение) — сделок и контактов из test_objects в портале нет,
// псевдопользователей из ipeye.test_logins в ЛК нет.
func (td *testDeals) verifyDeleted(ctx context.Context, stderr io.Writer) error {
	st, err := store.OpenExisting(td.dbPath)
	if err != nil {
		return fmt.Errorf("база %s: %w", td.dbPath, err)
	}
	defer st.Close()
	objs, err := st.TestObjects(ctx, false)
	if err != nil {
		return err
	}
	logger, err := app.NewLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return err
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return err
	}
	left := 0
	for _, o := range objs {
		var err error
		if o.Kind == bitrix.TestKindDeal {
			_, err = readDeal(ctx, a.client, o.ID)
		} else {
			_, err = a.client.GetContact(ctx, o.ID)
		}
		state := "нет в портале"
		switch {
		case err == nil:
			state, left = "ЕСТЬ в портале", left+1
		case !errors.Is(err, bitrix.ErrNotFound) && !strings.Contains(err.Error(), "не найдена"):
			return fmt.Errorf("%s %d: %w", o.Kind, o.ID, err)
		}
		deleted := "не отмечен удалённым"
		if !o.DeletedAt.IsZero() {
			deleted = "отмечен удалённым " + o.DeletedAt.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(td.out, "%s %d (%s): %s; в test_objects %s\n", o.Kind, o.ID, o.Label, state, deleted)
	}
	ipc, err := app.NewIPEYEGateway(td.cfg, logger)
	if err != nil {
		return err
	}
	users, err := td.testUsersInIPEYE(ctx, ipc)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "псевдопользователей IPEYE из test_logins в ЛК: %d %v\n", len(users), users)
	if left > 0 || len(users) > 0 {
		return errors.New("остались тестовые объекты")
	}
	return nil
}

// maskSender — «Имя <адрес>» с маскированным именем: первая буква слова и «***»;
// кавычки и адрес остаются, чтобы был виден формат.
func maskSender(raw string) string {
	name, addr := raw, ""
	if i := strings.LastIndex(raw, "<"); i >= 0 {
		name, addr = raw[:i], raw[i:]
	}
	words := strings.Fields(name)
	local := strings.Trim(addr, "<>")
	if i := strings.Index(local, "@"); i > 0 && len(words) == 1 && strings.EqualFold(strings.Trim(words[0], `"'«»`), local[:i]) {
		// Имя — сама часть адреса до «@» (не имя сотрудника): показываем как есть.
		return raw + " (имя = часть адреса до «@»)"
	}
	for i, w := range words {
		r := []rune(w)
		lead := ""
		for len(r) > 0 && strings.ContainsRune(`"'«`, r[0]) {
			lead += string(r[0])
			r = r[1:]
		}
		if len(r) > 0 {
			words[i] = lead + string(r[0]) + "***"
		}
	}
	out := strings.Join(words, " ")
	if addr != "" {
		if out != "" {
			out += " "
		}
		out += addr
	}
	return fmt.Sprintf("%s (слов в имени: %d)", out, len(words))
}

// hasTestObject — есть ли неудалённый объект kind/id в test_objects.
func hasTestObject(objs []store.TestObject, kind string, id int64) bool {
	for _, o := range objs {
		if o.Kind == kind && o.ID == id {
			return true
		}
	}
	return false
}
