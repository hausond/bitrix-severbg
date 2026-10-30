package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"bitrix-auto/services/video-access/internal/store"
)

// report — агрегаты из базы состояния. Без ПДн: в базе их нет.

func runReport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common commonFlags
		dbPath string
	)
	common.register(fs)
	fs.StringVar(&dbPath, "db", "", "база состояния (по умолчанию service.db_path)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools report — сводка по базе состояния: вердикты, причины, время обработки")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	// Сервисы report не нужны: только база.
	cfg, err := common.Load(fs)
	if err != nil {
		return err
	}
	if dbPath == "" {
		dbPath = cfg.Service.DBPath
	}
	st, err := store.OpenExisting(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("базы %s нет: сначала запустите run", dbPath)
	}
	if err != nil {
		return err
	}
	defer st.Close()
	s, err := st.Stats(ctx)
	if err != nil {
		return err
	}
	printReport(stdout, dbPath, s)
	all, err := st.All(ctx)
	if err != nil {
		return err
	}
	printFormsReport(stdout, all)
	return nil
}

// formOutcome — итог заявок одной формы: автоматически / письмо жильцу / сотруднику.
type formOutcome struct {
	total            int
	auto             map[string]int // путь выдачи IPEYE → заявок
	resident, staff  int
	residentByReason map[string]int
	staffByReason    map[string]int
	other            map[requests.Status]int // ещё не решено или ошибка
	reopened         int                     // заявок с попыткой > 1
}

func printFormsReport(w io.Writer, reqs []requests.State) {
	byForm := map[string]*formOutcome{}
	for _, r := range reqs {
		form := r.Form
		if form == "" {
			form = "(до шага 7.5)"
		}
		o := byForm[form]
		if o == nil {
			o = &formOutcome{auto: map[string]int{}, residentByReason: map[string]int{}, staffByReason: map[string]int{},
				other: map[requests.Status]int{}}
			byForm[form] = o
		}
		o.total++
		if r.Attempt > 1 {
			o.reopened++
		}
		switch {
		case r.Status == requests.StatusFailed:
			o.other[r.Status]++
		case r.Verdict == "PASS":
			o.auto[r.UserResult]++
		case r.Route == requests.RouteResident:
			o.resident++
			for _, c := range r.Reasons {
				o.residentByReason[c]++
			}
		case r.Verdict == "REVIEW" || r.Route == requests.RouteStaff:
			o.staff++
			for _, c := range r.Reasons {
				o.staffByReason[c]++
			}
		default:
			o.other[r.Status]++
		}
	}
	forms := make([]string, 0, len(byForm))
	for f := range byForm {
		forms = append(forms, f)
	}
	sort.Strings(forms)
	fmt.Fprintln(w, "\n== По формам заявок ==")
	for _, f := range forms {
		o := byForm[f]
		auto := 0
		for _, n := range o.auto {
			auto += n
		}
		fmt.Fprintf(w, "\nФорма %s: заявок %d (новых попыток после письма жильцу: %d)\n", f, o.total, o.reopened)
		tw := newTable(w)
		fmt.Fprintf(tw, "  автоматически (PASS)\t%d\n", auto)
		for _, k := range sortedKeys(o.auto) {
			fmt.Fprintf(tw, "    %s\t%d\n", userPathLabel(k), o.auto[k])
		}
		fmt.Fprintf(tw, "  письмо жильцу о документах\t%d\n", o.resident)
		printReasonRows(tw, o.residentByReason)
		fmt.Fprintf(tw, "  сотруднику (комментарий и дело)\t%d\n", o.staff)
		printReasonRows(tw, o.staffByReason)
		for _, st := range requests.Statuses {
			if n := o.other[st]; n > 0 {
				fmt.Fprintf(tw, "  не завершено: %s\t%d\n", st, n)
			}
		}
		tw.Flush()
	}
}

func printReasonRows(w io.Writer, m map[string]int) {
	keys := sortedKeys(m)
	sort.SliceStable(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	for _, k := range keys {
		fmt.Fprintf(w, "    %s — %s\t%d\n", k, workflow.ReasonLabel(k), m[k])
	}
}

func printReport(w io.Writer, dbPath string, s requests.Stats) {
	pct := func(a, b int) string {
		if b == 0 {
			return "—"
		}
		return fmt.Sprintf("%d (%.0f%%)", a, 100*float64(a)/float64(b))
	}
	dur := func(d time.Duration, n int) string {
		if n == 0 {
			return "—"
		}
		return d.Round(100 * time.Millisecond).String()
	}
	fmt.Fprintf(w, "== Отчёт по базе %s ==\n", dbPath)
	tw := newTable(w)
	fmt.Fprintf(tw, "Заявок в базе\t%d\n", s.Total)
	for _, m := range sortedKeys(s.ByMode) {
		fmt.Fprintf(tw, "  режим %s\t%d\n", m, s.ByMode[m])
	}
	tw.Flush()

	fmt.Fprintln(w, "\nСтатусы:")
	tw = newTable(w)
	for _, st := range requests.Statuses {
		if n := s.ByStatus[st]; n > 0 {
			fmt.Fprintf(tw, "  %s\t%d\n", st, n)
		}
	}
	if s.GaveUp > 0 {
		fmt.Fprintf(tw, "  из failed — без автоповтора (нужен человек)\t%d\n", s.GaveUp)
	}
	tw.Flush()

	decided := 0
	for _, n := range s.ByVerdict {
		decided += n
	}
	fmt.Fprintln(w, "\nВердикты:")
	tw = newTable(w)
	fmt.Fprintf(tw, "  PASS\t%s\n", pct(s.ByVerdict["PASS"], decided))
	fmt.Fprintf(tw, "  REVIEW\t%s\n", pct(s.ByVerdict["REVIEW"], decided))
	tw.Flush()

	fmt.Fprintln(w, "\nКоды причин (у заявки может быть несколько):")
	type kv struct {
		k string
		v int
	}
	var rs []kv
	for k, v := range s.ByReason {
		rs = append(rs, kv{k, v})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].v > rs[j].v || rs[i].v == rs[j].v && rs[i].k < rs[j].k })
	tw = newTable(w)
	for _, r := range rs {
		fmt.Fprintf(tw, "  %s\t%s\t%d\n", r.k, workflow.ReasonLabel(r.k), r.v)
	}
	if len(rs) == 0 {
		fmt.Fprintln(tw, "  —")
	}
	tw.Flush()

	fmt.Fprintln(w, "\nДействия (выполнено / в теневом режиме — залогировано):")
	tw = newTable(w)
	for _, st := range requests.ActionSteps {
		fmt.Fprintf(tw, "  %s\t%d\n", st, s.ActionsDone[st])
	}
	for _, k := range sortedKeys(s.ByUserResult) {
		fmt.Fprintf(tw, "  путь выдачи IPEYE: %s\t%d\n", userPathLabel(k), s.ByUserResult[k])
	}
	tw.Flush()

	fmt.Fprintln(w, "\nВремя:")
	tw = newTable(w)
	fmt.Fprintf(tw, "  проверка документов, в среднем\t%s (заявок: %d)\n", dur(s.AvgCheck, s.Checked), s.Checked)
	fmt.Fprintf(tw, "  от обнаружения до завершения, в среднем\t%s (заявок: %d)\n", dur(s.AvgTotal, s.Done), s.Done)
	tw.Flush()
}

// userPathLabel — подпись пути выдачи доступа.
func userPathLabel(k string) string {
	switch k {
	case requests.UserExisting:
		return "повторная заявка — автоматически (existing)"
	case requests.UserRequested:
		return "дело: создать пользователя (requested)"
	case requests.UserFixRights:
		return "дело: добавить права (fix_rights)"
	}
	return k
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
