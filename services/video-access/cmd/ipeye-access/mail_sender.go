package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"ipeye-access/internal/bitrix"
)

// mail-sender (шаг 7.11) — какой адрес общего ящика УК стоит в исходящих письмах
// сотрудников воронки: самый частый отправитель (только чтение). Печатаются адреса
// отправителей — ящики УК, не жильцов — и числа писем; тем и текста писем нет.
// --format <адрес> — формат MESSAGE_FROM писем с этого адреса (имя — маскированно:
// в имени ящика может стоять имя сотрудника).

func runMailSender(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mail-sender", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common  commonFlags
		limit   int
		top     int
		format  string
		domains string
		days    int
	)
	common.register(fs)
	fs.IntVar(&limit, "limit", 3000, "сколько последних исходящих писем просмотреть")
	fs.IntVar(&top, "top", 6, "сколько адресов показать")
	fs.StringVar(&format, "format", "", "показать формат MESSAGE_FROM писем с этого адреса")
	fs.StringVar(&domains, "recipient-domains", "", "сосчитать письма воронки на эти домены получателя (через запятую)")
	fs.IntVar(&days, "days", 365, "--recipient-domains: за сколько дней")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	if format != "" {
		raw, n, err := a.client.SenderFormat(ctx, format, limit)
		if err != nil {
			return err
		}
		if n == 0 {
			fmt.Fprintf(stdout, "писем с адреса %s среди последних %d нет\n", format, limit)
			return nil
		}
		fmt.Fprintf(stdout, "MESSAGE_FROM (имя маскировано): %s — %d писем\n", maskSender(raw), n)
		return nil
	}
	if domains != "" {
		return countRecipientDomains(ctx, a, stdout, splitList(strings.ToLower(domains)), days)
	}
	catID := a.cfg.Service.CategoryID
	inFunnel := map[int64]bool{}
	err = a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID, Select: []string{"id"}}, func(d bitrix.Deal) bool {
		inFunnel[d.ID] = true
		return true
	})
	if err != nil {
		return err
	}
	counts := map[string]int{}
	var scanned, ours, unresolved int
	var keys map[string]bool
	err = a.client.ListOutgoingEmails(ctx, limit, func(m bitrix.OutgoingEmail) {
		scanned++
		if !inFunnel[m.DealID] {
			return
		}
		ours++
		if m.From == "" {
			unresolved++
			if keys == nil {
				keys = map[string]bool{}
				for _, k := range m.SettingsKeys {
					keys[k] = true
				}
			}
			return
		}
		counts[m.From]++
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "воронка %d: сделок %d; просмотрено исходящих писем %d, из воронки %d, отправитель не определён %d\n",
		catID, len(inFunnel), scanned, ours, unresolved)
	if len(counts) == 0 && keys != nil {
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		fmt.Fprintf(stdout, "ключи SETTINGS первого письма без отправителя: %v\n", names)
	}
	type kv struct {
		addr string
		n    int
	}
	var list []kv
	for addr, n := range counts {
		list = append(list, kv{addr, n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].addr < list[j].addr
	})
	for i, e := range list {
		if i >= top {
			break
		}
		fmt.Fprintf(stdout, "%2d. %s — %d писем (%.0f%%)\n", i+1, e.addr, e.n, 100*float64(e.n)/float64(max(ours-unresolved, 1)))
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

// countRecipientDomains — сколько исходящих писем сделок воронки за days дней ушло на
// домены want (только счётчики, адреса не выводятся).
func countRecipientDomains(ctx context.Context, a *app, w io.Writer, want []string, days int) error {
	catID := a.cfg.Service.CategoryID
	inFunnel := map[int64]bool{}
	err := a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID, Select: []string{"id"}}, func(d bitrix.Deal) bool {
		inFunnel[d.ID] = true
		return true
	})
	if err != nil {
		return err
	}
	since := time.Now().AddDate(0, 0, -days)
	total, ours := 0, 0
	byDomain := map[string]int{}
	deals := map[string]map[int64]bool{}
	err = a.client.RecipientDomains(ctx, since.Format(time.RFC3339), func(dealID int64, ds []string) {
		total++
		if !inFunnel[dealID] {
			return
		}
		ours++
		for _, d := range ds {
			for _, x := range want {
				if d == x {
					byDomain[x]++
					if deals[x] == nil {
						deals[x] = map[int64]bool{}
					}
					deals[x][dealID] = true
				}
			}
		}
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "исходящих писем сделок с %s: %d, из них воронки %d\n", since.Format("2006-01-02"), total, ours)
	for _, x := range want {
		fmt.Fprintf(w, "  на %s: %d писем (%d сделок)\n", x, byDomain[x], len(deals[x]))
	}
	return nil
}
