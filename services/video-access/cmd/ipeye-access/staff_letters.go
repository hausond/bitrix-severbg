package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/requests"
)

// staff-letters — как сотрудники пишут жильцам о недостающих документах:
// исходящие письма (crm.activity.list, TYPE_ID=4, DIRECTION=2) в сделках воронки
// сервиса, которые за последние --days дней были на стадии --stage.
//
// Персональные данные: тексты писем — ПДн жильцов и сотрудников. В консоль идёт
// только обезличенный текст (letterAnonymizer): ФИО контактов и сотрудников,
// похожие на фамилии и отчества слова, адреса, телефоны, email, ссылки и все
// цифры заменены заглушками; цитаты переписки отрезаны. Сами письма нигде не
// сохраняются.

func runStaffLetters(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("staff-letters", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common  commonFlags
		stage   string
		days    int
		samples int
	)
	common.register(fs)
	fs.StringVar(&stage, "stage", "", "стадия (по умолчанию service.documents_stage; any — все сделки воронки)")
	fs.IntVar(&days, "days", 365, "за сколько последних дней")
	fs.IntVar(&samples, "samples", 12, "сколько последних писем показать целиком (обезличенно)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "ipeye-access staff-letters — обезличенные письма сотрудников жильцам в сделках, бывших на стадии")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	sc := a.cfg.Service
	if stage == "" {
		stage = sc.DocumentsStage
	}
	since := time.Now().AddDate(0, 0, -days)
	sinceStr := since.Format(time.RFC3339)

	dealSet := map[int64]bool{}
	var dealIDs []int64
	addDeal := func(id int64) {
		if !dealSet[id] {
			dealSet[id] = true
			dealIDs = append(dealIDs, id)
		}
	}
	if stage == "any" {
		catID := sc.CategoryID
		err = a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID, Select: []string{"id"}, NewestFirst: true},
			func(d bitrix.Deal) bool { addDeal(d.ID); return true })
	} else {
		err = a.client.ListStageHistory(ctx, sc.CategoryID, stage, sinceStr, func(m bitrix.StageMove) bool {
			addDeal(m.DealID)
			return true
		})
	}
	if err != nil {
		return err
	}
	a.log.Info("сделки выбраны", "stage", stage, "deals", len(dealIDs))

	col, err := collectLetters(ctx, a, dealIDs, since)
	if err != nil {
		return err
	}
	an := newLetterAnonymizer(col)
	printStaffLetters(stdout, stage, days, len(dealIDs), col, an, samples)
	return nil
}

// letter — исходящее письмо и что нужно для обезличивания.
type letter struct {
	deal    int64
	form    string // id формы сделки или «—»
	created time.Time
	author  int64
	subject string
	lines   []string // текст без цитат
}

// letterCollection — письма и ПДн, которые нужно вычистить (держатся только в памяти).
type letterCollection struct {
	letters []letter
	names   []string        // части ФИО контактов и сотрудников
	contact map[string]bool // email и телефоны контактов (нормализованы)
	authors map[int64]int
}

func collectLetters(ctx context.Context, a *app, dealIDs []int64, since time.Time) (*letterCollection, error) {
	sc := a.cfg.Service
	col := &letterCollection{contact: map[string]bool{}, authors: map[int64]int{}}
	matchers := make([]requests.TitleMatcher, len(sc.Forms))
	for i, f := range sc.Forms {
		matchers[i] = requests.NewTitleMatcher(f.TitleContains)
	}
	deals := map[int64]bitrix.Deal{}
	for i := 0; i < len(dealIDs); i += 50 {
		batch := dealIDs[i:min(i+50, len(dealIDs))]
		err := a.client.ListDeals(ctx, bitrix.DealQuery{IDs: batch, Select: []string{"id", "title", "contactIds"}}, func(d bitrix.Deal) bool {
			deals[d.ID] = d
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	contacts := map[int64]bool{}
	users := map[int64]bool{}
	for _, id := range dealIDs {
		acts, err := a.client.ListDealEmails(ctx, id)
		if err != nil {
			return nil, err
		}
		d := deals[id]
		form := "—"
		for i, m := range matchers {
			if m.Match(d.Title) {
				form = sc.Forms[i].ID
				break
			}
		}
		for _, act := range acts {
			created, _ := time.Parse(time.RFC3339, act.Created)
			if created.Before(since) {
				continue
			}
			col.letters = append(col.letters, letter{deal: id, form: form, created: created, author: act.AuthorID,
				subject: act.Subject, lines: letterLines(act.Description, act.DescriptionType)})
			col.authors[act.AuthorID]++
			users[act.AuthorID], users[act.ResponsibleID] = true, true
		}
		if len(acts) > 0 {
			for _, c := range d.ContactIDs {
				contacts[c] = true
			}
		}
	}
	for id := range contacts {
		c, err := a.client.GetContact(ctx, id)
		if errors.Is(err, bitrix.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		col.names = append(col.names, c.Name, c.SecondName, c.LastName)
		for _, m := range append(append([]bitrix.Multifield(nil), c.Emails...), c.Phones...) {
			col.contact[contactKey(m.Value)] = true
		}
	}
	for id := range users {
		if id == 0 {
			continue
		}
		u, err := a.client.GetUser(ctx, id)
		if errors.Is(err, bitrix.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		col.names = append(col.names, u.Name, u.SecondName, u.LastName)
		col.contact[contactKey(u.Email)] = true
	}
	sort.Slice(col.letters, func(i, j int) bool { return col.letters[i].created.After(col.letters[j].created) })
	return col, nil
}

func printStaffLetters(w io.Writer, stage string, days, deals int, col *letterCollection, an *letterAnonymizer, samples int) {
	withLetters := map[int64]bool{}
	byForm := map[string]int{}
	for _, l := range col.letters {
		withLetters[l.deal] = true
		byForm[l.form]++
	}
	fmt.Fprintf(w, "== Письма сотрудников: сделки, бывшие на %s за %d дн. ==\n", stage, days)
	fmt.Fprintf(w, "Сделок: %d, с исходящими письмами: %d, писем: %d\n", deals, len(withLetters), len(col.letters))
	for _, f := range sortedKeys(byForm) {
		fmt.Fprintf(w, "  форма %s: писем %d\n", f, byForm[f])
	}
	// Сотрудники — только метками.
	labels := map[int64]string{}
	ids := make([]int64, 0, len(col.authors))
	for id := range col.authors {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return col.authors[ids[i]] > col.authors[ids[j]] })
	for i, id := range ids {
		labels[id] = fmt.Sprintf("сотрудник %c", 'A'+rune(i%26))
		fmt.Fprintf(w, "  %s: писем %d\n", labels[id], col.authors[id])
	}

	fmt.Fprintln(w, "\n== Темы писем (обезличены) ==")
	subjects := map[string]map[int64]bool{}
	for _, l := range col.letters {
		s := an.mask(l.subject, false)
		if subjects[s] == nil {
			subjects[s] = map[int64]bool{}
		}
		subjects[s][l.deal] = true
	}
	printFrequent(w, subjects, 1, 40)

	fmt.Fprintln(w, "\n== Строки, повторяющиеся в письмах разных сделок (≥ 3), обезличены ==")
	lines := map[string]map[int64]bool{}
	for _, l := range col.letters {
		for _, s := range l.lines {
			m := an.mask(s, false)
			if lines[m] == nil {
				lines[m] = map[int64]bool{}
			}
			lines[m][l.deal] = true
		}
	}
	printFrequent(w, lines, 3, 120)

	fmt.Fprintf(w, "\n== Последние %d писем целиком (обезличены; редкие строки — строже) ==\n", min(samples, len(col.letters)))
	for i, l := range col.letters {
		if i >= samples {
			break
		}
		fmt.Fprintf(w, "\n--- письмо %d: %s, %s, форма %s ---\n", i+1, l.created.Format("2006-01"), labels[l.author], l.form)
		fmt.Fprintf(w, "Тема: %s\n", an.mask(l.subject, len(subjects[an.mask(l.subject, false)]) < 3))
		for _, s := range l.lines {
			fmt.Fprintln(w, an.mask(s, len(lines[an.mask(s, false)]) < 3))
		}
	}
}

func printFrequent(w io.Writer, m map[string]map[int64]bool, minDeals, limit int) {
	type kv struct {
		k string
		v int
	}
	var rows []kv
	for k, v := range m {
		if len(v) >= minDeals && strings.TrimSpace(k) != "" {
			rows = append(rows, kv{k, len(v)})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].v > rows[j].v || rows[i].v == rows[j].v && rows[i].k < rows[j].k })
	for i, r := range rows {
		if i >= limit {
			fmt.Fprintf(w, "  … ещё %d\n", len(rows)-limit)
			break
		}
		fmt.Fprintf(w, "  %4d  %s\n", r.v, r.k)
	}
	if len(rows) == 0 {
		fmt.Fprintln(w, "  —")
	}
}
