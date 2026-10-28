package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/requests"
)

// fetchChunk — сколько сделок запрашивать за раз по списку ID (размер страницы портала).
const fetchChunk = 50

func runRequests(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("requests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common   commonFlags
		stages   stringsFlag
		contains stringsFlag
		limit    int
		asJSON   bool
	)
	common.register(fs)
	fs.Var(&stages, "stage", "STATUS_ID стадии (можно несколько раз); фильтр на стороне Битрикс24")
	fs.Var(&contains, "title-contains", "подстрока названия сделки (можно несколько раз, нужны ВСЕ; без учёта регистра и вида кавычек)")
	fs.IntVar(&limit, "limit", 0, "максимум заявок (0 — без ограничения); сначала самые новые")
	fs.BoolVar(&asJSON, "json", false, "вывести сырые данные в JSON (для отладки)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "ipeye-access requests — заявки воронки, отфильтрованные по стадии и названию")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if limit < 0 {
		fmt.Fprintln(stderr, "--limit не может быть отрицательным")
		return errUsage
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}

	// Справочники: воронка, её стадии, поля сделки.
	cats, err := a.client.ListCategories(ctx)
	if err != nil {
		return err
	}
	cat, err := a.resolveCategory(cats, common.category)
	if err != nil {
		return err
	}
	stageList, err := a.client.ListStages(ctx, cat.ID)
	if err != nil {
		return err
	}
	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	lk := requests.NewLookup(fields, stageList)
	for _, s := range stages {
		if _, ok := lk.Stages[s]; !ok {
			a.log.Warn("стадии нет в справочнике воронки — проверьте STATUS_ID через discover", "stage", s)
		}
	}

	// Шаг 1: лёгкий проход по воронке (только id и название), фильтр по названию у нас.
	matcher := requests.NewTitleMatcher(contains)
	catID := cat.ID
	var ids []int64
	scanned := 0
	err = a.client.ListDeals(ctx, bitrix.DealQuery{
		CategoryID:  &catID,
		StageIDs:    stages,
		Select:      []string{"id", "title"},
		NewestFirst: true,
	}, func(d bitrix.Deal) bool {
		scanned++
		if matcher.Match(d.Title) {
			ids = append(ids, d.ID)
		}
		return limit == 0 || len(ids) < limit
	})
	if err != nil {
		return err
	}
	a.log.Info("поиск заявок", "воронка", cat.ID, "просмотрено", scanned, "подходит", len(ids))

	// Шаг 2: полные данные найденных сделок.
	deals, err := fetchDeals(ctx, a.client, ids)
	if err != nil {
		return err
	}
	warnIfNoUserFields(a, fields, deals)

	// Шаг 3: ответственные и контакты.
	people := newPeopleCache(a)
	var out []requestView
	for _, d := range deals {
		r := requests.Build(d, lk)
		view := requestView{Request: r, Deal: d}
		if d.AssignedByID != 0 {
			if u, ok := people.user(ctx, d.AssignedByID); ok {
				view.Request.AssignedName = u.FullName()
				view.User = &u
			}
		}
		for _, cid := range d.ContactIDs {
			c, err := people.contact(ctx, cid)
			if err != nil {
				view.ContactErrs = append(view.ContactErrs, fmt.Sprintf("контакт %d: %v", cid, err))
				continue
			}
			view.Request.Contacts = append(view.Request.Contacts, toContact(c))
			view.RawContacts = append(view.RawContacts, c.Raw)
		}
		out = append(out, view)
	}

	if asJSON {
		return printRequestsJSON(stdout, out)
	}
	printRequestsText(stdout, cat, out)
	return nil
}

// fetchDeals запрашивает сделки по ID пачками и сохраняет исходный порядок.
func fetchDeals(ctx context.Context, c *bitrix.Client, ids []int64) ([]bitrix.Deal, error) {
	byID := make(map[int64]bitrix.Deal, len(ids))
	for start := 0; start < len(ids); start += fetchChunk {
		end := min(start+fetchChunk, len(ids))
		err := c.ListDeals(ctx, bitrix.DealQuery{IDs: ids[start:end]}, func(d bitrix.Deal) bool {
			byID[d.ID] = d
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	deals := make([]bitrix.Deal, 0, len(ids))
	for _, id := range ids {
		if d, ok := byID[id]; ok {
			deals = append(deals, d)
		}
	}
	return deals, nil
}

// warnIfNoUserFields предупреждает, если портал описывает UF-поля, но в сделках
// их нет ни одного ключа — значит select ["*"] их не вернул, и это надо чинить.
func warnIfNoUserFields(a *app, fields []bitrix.FieldMeta, deals []bitrix.Deal) {
	if len(deals) == 0 {
		return
	}
	var ufCodes []string
	for _, f := range fields {
		if f.IsUserField() {
			ufCodes = append(ufCodes, f.Code)
		}
	}
	if len(ufCodes) == 0 {
		return
	}
	for _, d := range deals {
		for _, code := range ufCodes {
			if _, ok := d.Fields[code]; ok {
				return
			}
		}
	}
	a.log.Warn("в ответе crm.item.list нет ни одного UF-поля, хотя crm.item.fields их описывает", "uf_полей", len(ufCodes))
}

// peopleCache кэширует ответственных и контакты, чтобы не запрашивать их повторно.
type peopleCache struct {
	a          *app
	users      map[int64]bitrix.User
	contacts   map[int64]bitrix.Contact
	usersOff   bool // нет права user — больше не пытаемся
	userFailed map[int64]bool
}

func newPeopleCache(a *app) *peopleCache {
	return &peopleCache{a: a, users: map[int64]bitrix.User{}, contacts: map[int64]bitrix.Contact{}, userFailed: map[int64]bool{}}
}

func (p *peopleCache) user(ctx context.Context, id int64) (bitrix.User, bool) {
	if u, ok := p.users[id]; ok {
		return u, true
	}
	if p.usersOff || p.userFailed[id] {
		return bitrix.User{}, false
	}
	u, err := p.a.client.GetUser(ctx, id)
	if err != nil {
		if errors.Is(err, bitrix.ErrInsufficientScope) {
			p.usersOff = true
			p.a.log.Warn("имена ответственных не получены: у вебхука нет права user (или user_brief)")
		} else {
			p.userFailed[id] = true
			p.a.log.Warn("ответственный не получен", "id", id, "err", err.Error())
		}
		return bitrix.User{}, false
	}
	p.users[id] = u
	return u, true
}

func (p *peopleCache) contact(ctx context.Context, id int64) (bitrix.Contact, error) {
	if c, ok := p.contacts[id]; ok {
		return c, nil
	}
	c, err := p.a.client.GetContact(ctx, id)
	if err != nil {
		return bitrix.Contact{}, err
	}
	p.contacts[id] = c
	return c, nil
}

func toContact(c bitrix.Contact) requests.Contact {
	rc := requests.Contact{ID: c.ID, Name: c.FullName()}
	for _, e := range c.Emails {
		rc.Emails = append(rc.Emails, withType(e))
	}
	for _, ph := range c.Phones {
		rc.Phones = append(rc.Phones, withType(ph))
	}
	return rc
}

func withType(m bitrix.Multifield) string {
	if m.ValueType == "" {
		return m.Value
	}
	return m.Value + " (" + m.ValueType + ")"
}

// requestView — заявка вместе с сырыми данными для --json.
type requestView struct {
	Request     requests.Request
	Deal        bitrix.Deal
	User        *bitrix.User
	RawContacts []json.RawMessage
	ContactErrs []string
}

func printRequestsJSON(w io.Writer, views []requestView) error {
	type jsonView struct {
		Deal          json.RawMessage   `json:"deal"`
		StageName     string            `json:"stageName,omitempty"`
		AssignedBy    *bitrix.User      `json:"assignedBy,omitempty"`
		Contacts      []json.RawMessage `json:"contacts"`
		ContactErrors []string          `json:"contactErrors,omitempty"`
	}
	out := make([]jsonView, 0, len(views))
	for _, v := range views {
		contacts := v.RawContacts
		if contacts == nil {
			contacts = []json.RawMessage{}
		}
		out = append(out, jsonView{
			Deal:          v.Deal.Raw,
			StageName:     v.Request.StageName,
			AssignedBy:    v.User,
			Contacts:      contacts,
			ContactErrors: v.ContactErrs,
		})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}

func printRequestsText(w io.Writer, cat bitrix.Category, views []requestView) {
	fmt.Fprintf(w, "Найдено заявок: %d (воронка %d «%s»)\n", len(views), cat.ID, cat.Name)
	for _, v := range views {
		r := v.Request
		fmt.Fprintf(w, "\n==================== Сделка #%d ====================\n", r.ID)
		fmt.Fprintf(w, "Название:       %s\n", r.Title)
		fmt.Fprintf(w, "Создана:        %s\n", formatTime(r.CreatedTime))
		fmt.Fprintf(w, "Стадия:         %s\n", labelled(r.StageID, r.StageName))
		fmt.Fprintf(w, "Ответственный:  %s\n", labelled(idOrEmpty(r.AssignedByID), r.AssignedName))
		fmt.Fprintf(w, "Сумма:          %.2f %s\n", r.Opportunity, r.CurrencyID)

		fmt.Fprintln(w, "Контакты:")
		if len(r.Contacts) == 0 && len(v.ContactErrs) == 0 {
			fmt.Fprintln(w, "  (контакт не привязан)")
		}
		for _, c := range r.Contacts {
			fmt.Fprintf(w, "  #%d %s\n", c.ID, orDash(c.Name))
			fmt.Fprintf(w, "      email:   %s\n", orDash(strings.Join(c.Emails, "; ")))
			fmt.Fprintf(w, "      телефон: %s\n", orDash(strings.Join(c.Phones, "; ")))
		}
		for _, e := range v.ContactErrs {
			fmt.Fprintf(w, "  ! %s\n", e)
		}

		fmt.Fprintln(w, "Непустые поля:")
		tw := newTable(w)
		ufHeader := false
		for _, f := range r.Fields {
			if f.IsUserField && !ufHeader {
				tw.Flush()
				fmt.Fprintln(w, "  -- пользовательские (UF) --")
				ufHeader = true
			}
			fmt.Fprintf(tw, "  %s\t[%s]\t%s\n", f.Label, f.Code, oneLine(f.Value))
		}
		tw.Flush()
	}
}

func formatTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return orDash(s)
	}
	return t.Format("2006-01-02 15:04:05 -07:00")
}

func labelled(code, name string) string {
	switch {
	case code == "":
		return "—"
	case name == "":
		return code
	}
	return code + " (" + name + ")"
}

func idOrEmpty(id int64) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprint(id)
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
