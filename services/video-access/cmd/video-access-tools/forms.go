package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// forms — сколько сделок воронки сервиса подходит под каждую форму из
// service.forms, по стадиям. Названия CRM-форм («Заполнение CRM-формы "…"») —
// не ПДн и выводятся; прочие названия сделок (их пишут вручную, там бывают ФИО)
// только считаются.

// crmFormPrefix — начало названия сделки, созданной CRM-формой.
const crmFormPrefix = "заполнение crm-формы"

func runForms(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forms", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var common commonFlags
	common.register(fs)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools forms — сделки воронки сервиса по формам из service.forms и по стадиям")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	sc := a.cfg.Service
	stages, err := a.client.ListStages(ctx, sc.CategoryID)
	if err != nil {
		return err
	}
	stageName := map[string]string{}
	for _, s := range stages {
		stageName[s.StatusID] = s.Name
	}
	matchers := make([]requests.TitleMatcher, len(sc.Forms))
	for i, f := range sc.Forms {
		matchers[i] = requests.NewTitleMatcher(f.TitleContains)
	}

	byForm := map[string]map[string]int{} // форма → стадия → сделок
	crmTitles := map[string]int{}         // название CRM-формы → сделок
	filled := map[string]map[string]int{} // форма → поле → сделок, где оно заполнено (только счётчики)
	dc := a.cfg.Documents
	fieldNames := []struct{ name, code string }{
		{"паспорт", dc.PassportField}, {"выписка ЕГРН", dc.EGRNField}, {"лицевой счёт", sc.AccountField},
		{"№ дома", dc.HouseField}, {"№ квартиры", dc.FlatField}, {"логин заявителя", sc.LoginField},
	}
	total, other, moved := 0, 0, 0
	catID := sc.CategoryID
	err = a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID},
		func(d bitrix.Deal) bool {
			total++
			if d.MovedTime != "" {
				moved++
			}
			form := ""
			for i, m := range matchers {
				if m.Match(d.Title) {
					form = sc.Forms[i].ID
					break
				}
			}
			if form == "" {
				form = "—"
			}
			if byForm[form] == nil {
				byForm[form] = map[string]int{}
			}
			byForm[form][d.StageID]++
			if filled[form] == nil {
				filled[form] = map[string]int{}
			}
			for _, f := range fieldNames {
				if fieldFilled(d, f.code) {
					filled[form][f.name]++
				}
			}
			if t := requests.NormalizeTitle(d.Title); strings.HasPrefix(t, crmFormPrefix) {
				crmTitles[form+"  "+crmFormName(t)]++
			} else {
				other++
			}
			return true
		})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "== Воронка %d: сделок %d (movedTime заполнено у %d) ==\n\n", catID, total, moved)
	fmt.Fprintln(stdout, "По формам service.forms («—» — не подходит ни под одну) и стадиям:")
	tw := newTable(stdout)
	ids := make([]string, 0, len(byForm))
	for id := range byForm {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := 0
		for _, c := range byForm[id] {
			n += c
		}
		fmt.Fprintf(tw, "%s\t\t%d\n", id, n)
		for _, st := range sortedKeys(byForm[id]) {
			fmt.Fprintf(tw, "  %s\t%s\t%d\n", st, stageName[st], byForm[id][st])
		}
	}
	tw.Flush()

	fmt.Fprintln(stdout, "\nЗаполненность полей заявки (сделок, где поле не пустое):")
	tw = newTable(stdout)
	for _, id := range ids {
		var parts []string
		for _, f := range fieldNames {
			parts = append(parts, fmt.Sprintf("%s %d", f.name, filled[id][f.name]))
		}
		fmt.Fprintf(tw, "  %s\t%s\n", id, strings.Join(parts, ", "))
	}
	tw.Flush()

	fmt.Fprintln(stdout, "\nНазвания CRM-форм (нормализованы; слева — форма service.forms; приписки сотрудников не выводятся):")
	type kv struct {
		k string
		v int
	}
	var rows []kv
	for k, v := range crmTitles {
		rows = append(rows, kv{k, v})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].v > rows[j].v || rows[i].v == rows[j].v && rows[i].k < rows[j].k })
	for _, r := range rows {
		fmt.Fprintf(stdout, "  %4d  %s\n", r.v, r.k)
	}
	fmt.Fprintf(stdout, "Прочих названий (не CRM-форма, не выводятся): %d\n", other)
	return nil
}

// fieldFilled — поле сделки заполнено (файлы — есть хотя бы один). Значение не читается.
func fieldFilled(d bitrix.Deal, code string) bool {
	if code == "" {
		return false
	}
	if len(bitrix.DealFiles(d, code)) > 0 {
		return true
	}
	raw := strings.TrimSpace(string(d.Fields[code]))
	switch raw {
	case "", "null", `""`, "[]", "false", "0", `"0"`:
		return false
	}
	return true
}

// formsMatcher — сделка подходит под одну из форм service.forms.
type formsMatcher []requests.TitleMatcher

func newFormsMatcher(forms []config.Form) formsMatcher {
	m := make(formsMatcher, len(forms))
	for i, f := range forms {
		m[i] = requests.NewTitleMatcher(f.TitleContains)
	}
	return m
}

// Match — название подходит под какую-нибудь форму.
func (m formsMatcher) Match(title string) bool {
	for _, t := range m {
		if t.Match(title) {
			return true
		}
	}
	return false
}

// crmFormName — из нормализованного названия сделки только имя формы в
// кавычках: после него сотрудники дописывают приписки («возврат …», бывает и
// фамилия) — их не выводим, только отмечаем.
func crmFormName(t string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(t, crmFormPrefix))
	if !strings.HasPrefix(rest, `"`) {
		return crmFormPrefix + " (без названия формы в кавычках)"
	}
	end := strings.Index(rest[1:], `"`)
	if end < 0 {
		return crmFormPrefix + " " + truncate(rest, 200) + " (без закрывающей кавычки)"
	}
	name, tail := rest[:end+2], strings.TrimSpace(rest[end+2:])
	switch tail {
	case "", "(на исполнении)":
		return crmFormPrefix + " " + name
	}
	return crmFormPrefix + " " + name + " + приписка"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
