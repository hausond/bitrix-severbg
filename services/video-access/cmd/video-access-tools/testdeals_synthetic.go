package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/bitrixgw"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/store"
)

// Шаг 10.5b: тестовые сделки без настоящих данных. source — сделка-источник с
// выдуманным контактом и синтетическими документами (файлы с пометкой «ТЕСТ»,
// собираются вне репозитория); case — тестовая сделка формы, в которую шлюз сам
// копирует документы и ФИО контакта источника (источник должен быть в
// BITRIX_GW_TEST_SOURCE_DEALS шлюза). Все объекты — в test_objects и в реестре шлюза.

// sourceTitle — название сделки-источника: не похоже ни на одну CRM-форму, рабочий
// цикл её не берёт.
const sourceTitle = "Источник тестовых документов" + testTitleTag

// maxSyntheticFileBytes — синтетические файлы маленькие; больше — значит, перепутан файл.
const maxSyntheticFileBytes = 5 << 20

// syntheticFlags — флаги testdeals source и case.
type syntheticFlags struct {
	name, secondName, lastName string
	passportFiles, egrnFiles   app.StringsFlag
	source                     int64
	label, form, login         string
	withPassport, withEGRN     bool
	set                        app.StringsFlag
}

func (f *syntheticFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.name, "name", "", "source: имя выдуманного контакта")
	fs.StringVar(&f.secondName, "second-name", "", "source: отчество выдуманного контакта")
	fs.StringVar(&f.lastName, "last-name", "", "source: фамилия выдуманного контакта")
	fs.Var(&f.passportFiles, "passport-file", "source: синтетический файл в поле паспорта (можно несколько раз)")
	fs.Var(&f.egrnFiles, "egrn-file", "source: синтетический файл в поле выписки (можно несколько раз)")
	fs.Int64Var(&f.source, "source", 0, "case: сделка-источник (testdeals source)")
	fs.StringVar(&f.label, "label", "", "case: метка тестовой сделки (в test_objects и в адресе +s8<метка>)")
	fs.StringVar(&f.form, "form", "ipeye_access", "case: форма (id из service.forms)")
	fs.StringVar(&f.login, "login", "", "case: «Логин заявителя» (из ipeye.test_logins)")
	fs.BoolVar(&f.withPassport, "with-passport", false, "case: копия паспорта источника")
	fs.BoolVar(&f.withEGRN, "with-egrn", false, "case: копия выписки источника")
	fs.Var(&f.set, "set", "case: поле формы UF_CRM_…=значение (JSON или строка; можно несколько раз)")
}

// runSynthetic — testdeals source и case.
func (td *testDeals) runSynthetic(ctx context.Context, stderr io.Writer, sub string, f syntheticFlags, email string) error {
	if sub == "source" {
		if f.name == "" || f.lastName == "" || email == "" || len(f.passportFiles)+len(f.egrnFiles) == 0 {
			fmt.Fprintln(stderr, "source: нужны --name, --last-name, --email и хотя бы один --passport-file или --egrn-file")
			return app.ErrUsage
		}
		return td.createSource(ctx, stderr, sourceParams{name: f.name, secondName: f.secondName, lastName: f.lastName,
			email: email, passport: f.passportFiles, egrn: f.egrnFiles})
	}
	if f.source <= 0 || f.label == "" || f.login == "" || email == "" {
		fmt.Fprintln(stderr, "case: нужны --source, --label, --login и --email")
		return app.ErrUsage
	}
	return td.createCase(ctx, stderr, caseParams{source: f.source, label: f.label, form: f.form, login: f.login,
		email: email, passport: f.withPassport, egrn: f.withEGRN, set: f.set})
}

type sourceParams struct {
	name, secondName, lastName string
	email                      string
	passport, egrn             []string // пути к синтетическим файлам
}

// createSource создаёт выдуманный контакт и сделку-источник с синтетическими файлами.
func (td *testDeals) createSource(ctx context.Context, stderr io.Writer, p sourceParams) error {
	dc := td.cfg.Documents
	files := map[string][]bitrixgw.TestFile{}
	for field, paths := range map[string][]string{dc.PassportField: p.passport, dc.EGRNField: p.egrn} {
		for _, path := range paths {
			f, err := readSyntheticFile(path)
			if err != nil {
				return err
			}
			files[field] = append(files[field], f)
		}
	}
	a, st, closeFn, err := td.openWriters(stderr)
	if err != nil {
		return err
	}
	defer closeFn()
	owner, err := a.client.CurrentUser(ctx)
	if err != nil {
		return err
	}
	cid, err := a.client.CreateTestContact(ctx, bitrixgw.TestContact{Name: p.name, SecondName: p.secondName,
		LastName: p.lastName, Email: p.email, Comment: testContactComment, AssigneeID: owner.ID})
	if err != nil {
		return fmt.Errorf("контакт источника: %w", err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindContact, cid, "контакт источника"); err != nil {
		return err
	}
	did, err := a.client.CreateTestDeal(ctx, map[string]any{"title": sourceTitle, "assignedById": owner.ID,
		"contactIds": []int64{cid}}, nil, files)
	if err != nil {
		return fmt.Errorf("сделка-источник: %w (созданное записано в test_objects; убрать — testdeals cleanup)", err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindDeal, did, "источник"); err != nil {
		return err
	}
	if err := td.fixAssignee(ctx, a.client, map[string]int64{"источник": did}, owner.ID); err != nil {
		return err
	}
	d, err := readDeal(ctx, a.client, did)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "источник: сделка %d, контакт %d, файлов: паспорт %d, выписка %d\n", did, cid,
		len(bitrix.DealFiles(d, dc.PassportField)), len(bitrix.DealFiles(d, dc.EGRNField)))
	fmt.Fprintf(td.out, "дальше: запустить bitrix-gateway с BITRIX_GW_TEST_SOURCE_DEALS=%d и создать сделки testdeals case\n", did)
	return nil
}

// readSyntheticFile читает синтетический файл; в сделку он уходит под нейтральным
// именем test-<N>.<расширение>.
func readSyntheticFile(path string) (bitrixgw.TestFile, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return bitrixgw.TestFile{}, err
	}
	if fi.Size() > maxSyntheticFileBytes {
		return bitrixgw.TestFile{}, fmt.Errorf("%s: больше %d МБ — это не синтетический файл", filepath.Base(path), maxSyntheticFileBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return bitrixgw.TestFile{}, err
	}
	return bitrixgw.TestFile{Name: "test-" + strings.ToLower(filepath.Base(path)), Data: data}, nil
}

type caseParams struct {
	source         int64
	label          string
	form           string
	login          string
	email          string
	passport, egrn bool
	set            []string // CODE=VALUE: поля формы (адрес)
}

// createCase создаёт тестовую сделку формы из сделки-источника: ФИО контакта и
// документы копирует шлюз.
func (td *testDeals) createCase(ctx context.Context, stderr io.Writer, p caseParams) error {
	sc, dc := td.cfg.Service, td.cfg.Documents
	title, err := syntheticFormTitle(sc, p.form)
	if err != nil {
		return err
	}
	if err := checkTestLogins([]testDealPlan{{Label: p.label, Login: p.login}}, td.cfg.IPEYE.TestLogins); err != nil {
		return err
	}
	extra, err := parseSetFields(p.set)
	if err != nil {
		return err
	}
	a, st, closeFn, err := td.openWriters(stderr)
	if err != nil {
		return err
	}
	defer closeFn()
	objs, err := st.TestObjects(ctx, true)
	if err != nil {
		return err
	}
	if !hasTestObject(objs, bitrix.TestKindDeal, p.source) {
		return fmt.Errorf("сделка %d не из test_objects — источник создаётся testdeals source", p.source)
	}
	owner, err := a.client.CurrentUser(ctx)
	if err != nil {
		return err
	}
	cid, err := a.client.CreateTestContact(ctx, bitrixgw.TestContact{CopyNameFromDealID: p.source,
		Email: testEmail(p.email, p.label), Comment: testContactComment, AssigneeID: owner.ID})
	if err != nil {
		return fmt.Errorf("контакт: %w", err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindContact, cid, "контакт "+p.label); err != nil {
		return err
	}
	fields := map[string]any{"title": title, "stageId": sc.SourceStage, "assignedById": owner.ID,
		"contactIds": []int64{cid}, sc.AccountField: testAccount, sc.LoginField: p.login}
	for k, v := range extra {
		fields[k] = v
	}
	var copies []bitrixgw.TestFileCopy
	if p.passport {
		copies = append(copies, bitrixgw.TestFileCopy{Field: dc.PassportField, SourceDealID: p.source, NamePrefix: "passport"})
	}
	if p.egrn {
		copies = append(copies, bitrixgw.TestFileCopy{Field: dc.EGRNField, SourceDealID: p.source, NamePrefix: "egrn"})
	}
	did, err := a.client.CreateTestDeal(ctx, fields, copies, nil)
	if err != nil {
		return fmt.Errorf("сделка %s: %w (созданное записано в test_objects; убрать — testdeals cleanup)", p.label, err)
	}
	if err := st.AddTestObject(ctx, bitrix.TestKindDeal, did, p.label); err != nil {
		return err
	}
	if err := td.fixAssignee(ctx, a.client, map[string]int64{p.label: did}, owner.ID); err != nil {
		return err
	}
	d, err := readDeal(ctx, a.client, did)
	if err != nil {
		return err
	}
	fmt.Fprintf(td.out, "%s: сделка %d, контакт %d, форма %s, стадия %s, файлов: паспорт %d, выписка %d\n", p.label, did, cid,
		p.form, d.StageID, len(bitrix.DealFiles(d, dc.PassportField)), len(bitrix.DealFiles(d, dc.EGRNField)))
	return nil
}

// openWriters — клиент шлюза и база состояния (test_objects).
func (td *testDeals) openWriters(stderr io.Writer) (*cli, *store.Store, func(), error) {
	logger, err := app.NewLogger(td.cfg.Log.Level, stderr)
	if err != nil {
		return nil, nil, nil, err
	}
	a, err := newApp(td.cfg, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(td.dbPath)
	if err != nil {
		return nil, nil, nil, err
	}
	return a, st, func() { st.Close() }, nil
}

// syntheticFormTitle — выдуманное название формы: «Заполнение CRM-формы "<подстроки
// формы>"» с меткой теста. Проверяется, что рабочий цикл отнесёт его именно к этой форме.
func syntheticFormTitle(sc config.Service, id string) (string, error) {
	var parts []string
	found := false
	for _, f := range sc.Forms {
		if f.ID != id {
			continue
		}
		found = true
		for _, sub := range f.TitleContains {
			if !strings.EqualFold(strings.TrimSpace(sub), "Заполнение CRM-формы") {
				parts = append(parts, strings.TrimSpace(sub))
			}
		}
	}
	if !found {
		return "", fmt.Errorf("формы %q нет в service.forms", id)
	}
	title := testDealTitle(`Заполнение CRM-формы "` + strings.Join(parts, " ") + `"`)
	for _, f := range app.ServiceForms(sc) {
		if f.Title.Match(title) {
			if f.ID == id {
				return title, nil
			}
			break
		}
	}
	return "", fmt.Errorf("форма %s: выдуманное название не узнаётся фильтром форм как эта форма", id)
}

// parseSetFields разбирает CODE=VALUE; значение — JSON (число, список) или строка.
func parseSetFields(set []string) (map[string]any, error) {
	out := map[string]any{}
	for _, kv := range set {
		code, raw, ok := strings.Cut(kv, "=")
		code = strings.TrimSpace(code)
		if !ok || !strings.HasPrefix(code, "UF_CRM_") {
			return nil, errors.New("--set: ожидается UF_CRM_…=значение")
		}
		var v any
		if json.Unmarshal([]byte(raw), &v) != nil {
			v = raw
		}
		out[code] = v
	}
	return out, nil
}
