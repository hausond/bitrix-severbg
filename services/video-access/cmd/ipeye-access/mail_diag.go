package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"ipeye-access/internal/bitrix"
)

// mail-diag (шаг 8.1) — сравнение писем-дел (crm.activity.get, только чтение): наших и
// последних писем сотрудников с адресов ящиков УК. Тема, текст, получатели и прочие
// значения с «@» не выводятся (кроме адресов ящиков УК); имя отправителя — маскированно,
// если это не название организации.

// diagSafeKeys — поля дела, значения которых выводятся (без ПДн).
var diagSafeKeys = []string{"OWNER_TYPE_ID", "TYPE_ID", "PROVIDER_ID", "PROVIDER_TYPE_ID", "PROVIDER_GROUP_ID",
	"ASSOCIATED_ENTITY_ID", "DIRECTION", "COMPLETED", "STATUS", "AUTHOR_ID", "EDITOR_ID", "RESPONSIBLE_ID",
	"PRIORITY", "NOTIFY_TYPE", "NOTIFY_VALUE", "DESCRIPTION_TYPE", "ORIGINATOR_ID", "ORIGIN_ID", "CREATED",
	"LAST_UPDATED", "START_TIME", "END_TIME", "DEADLINE", "RESULT_MARK", "RESULT_VALUE", "RESULT_SUM",
	"RESULT_CURRENCY_ID", "RESULT_STATUS", "RESULT_STREAM", "RESULT_SOURCE_ID", "AUTOCOMPLETE_RULE"}

// diagTextKeys — поля с ПДн: только «есть (N симв.)».
var diagTextKeys = map[string]bool{"SUBJECT": true, "DESCRIPTION": true, "LOCATION": true}

type diagLetter struct {
	label string
	act   map[string]json.RawMessage
	comms []map[string]json.RawMessage
	err   error
}

func runMailDiag(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mail-diag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common commonFlags
		ids    string
		staff  string
		n      int
		limit  int
	)
	common.register(fs)
	fs.StringVar(&ids, "ids", "", "наши письма: метка=id через запятую (A=14343,B=14345)")
	fs.StringVar(&staff, "staff", "", "адреса ящиков УК через запятую: последние письма сотрудников с них")
	fs.IntVar(&n, "n", 3, "сколько последних писем сотрудников с каждого адреса")
	fs.IntVar(&limit, "limit", 3000, "сколько последних исходящих писем просмотреть")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	ours, err := parseLabeledIDs(ids)
	if err != nil {
		return err
	}
	mailboxes := splitList(staff)
	picked, similar, formats, err := pickStaffLetters(ctx, a.client, mailboxes, n, limit, ours)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Адреса отправителей, похожие на ящики УК (последние письма):")
	for _, s := range similar {
		fmt.Fprintf(stdout, "  %s\n", s)
	}
	fmt.Fprintln(stdout, "Формат MESSAGE_FROM писем сотрудников:")
	for _, f := range formats {
		fmt.Fprintf(stdout, "  %s\n", f)
	}
	var letters []diagLetter
	for _, o := range append(ours, picked...) {
		l := diagLetter{label: o.label}
		l.act, l.err = a.client.GetActivity(ctx, o.id)
		if l.err == nil {
			l.comms, l.err = a.client.ActivityCommunications(ctx, o.id)
		}
		letters = append(letters, l)
	}
	printDiag(stdout, letters, mailboxes)
	return nil
}

type labeledID struct {
	label string
	id    int64
}

func parseLabeledIDs(s string) ([]labeledID, error) {
	var out []labeledID
	for _, part := range splitList(s) {
		label, num, ok := strings.Cut(part, "=")
		if !ok {
			label, num = part, part
		}
		id, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("--ids: %q — ожидается метка=id", part)
		}
		out = append(out, labeledID{label: strings.TrimSpace(label), id: id})
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// pickStaffLetters — последние n писем сотрудников с каждого ящика (кроме наших),
// адреса отправителей, похожие на ящики УК, и форматы MESSAGE_FROM с числом писем.
func pickStaffLetters(ctx context.Context, c *bitrix.Client, mailboxes []string, n, limit int,
	ours []labeledID) ([]labeledID, []string, []string, error) {
	skip := map[int64]bool{}
	for _, o := range ours {
		skip[o.id] = true
	}
	counts := map[string]map[string]int{} // ящик → формат → писем
	similar := map[string]int{}
	var picked []labeledID
	taken := map[string]int{}
	err := c.ListOutgoingEmails(ctx, limit, func(m bitrix.OutgoingEmail) {
		for _, mb := range mailboxes {
			local, _, _ := strings.Cut(mb, "@")
			if m.From != "" && strings.Contains(m.From, strings.Split(local, "-")[0]) {
				similar[m.From]++
			}
			if m.From != strings.ToLower(mb) || skip[m.ID] {
				continue
			}
			if counts[mb] == nil {
				counts[mb] = map[string]int{}
			}
			counts[mb][senderShape(m.FromRaw)]++
			if taken[mb] < n {
				taken[mb]++
				picked = append(picked, labeledID{label: fmt.Sprintf("%s#%d", strings.Split(local, "-")[len(strings.Split(local, "-"))-1], taken[mb]), id: m.ID})
			}
		}
	})
	if err != nil {
		return nil, nil, nil, err
	}
	var sim []string
	for addr, k := range similar {
		sim = append(sim, fmt.Sprintf("%s — %d", addr, k))
	}
	sort.Strings(sim)
	var formats []string
	for _, mb := range mailboxes {
		for f, k := range counts[mb] {
			formats = append(formats, fmt.Sprintf("%s: %s — %d писем", mb, f, k))
		}
	}
	sort.Strings(formats)
	return picked, sim, formats, nil
}

// senderShape — формат строки отправителя: имя (название организации — как есть,
// иначе маскированно), кавычки и адрес.
func senderShape(raw string) string {
	raw = strings.TrimSpace(raw)
	i := strings.LastIndex(raw, "<")
	if i < 0 {
		return fmt.Sprintf("%q (только адрес)", raw)
	}
	name := strings.TrimSpace(raw[:i])
	shown := name
	if !looksLikeOrg(name) {
		shown = maskSender(name + " <x>")
		shown = strings.TrimSuffix(shown[:strings.Index(shown, " (слов")], " <x>")
	}
	return fmt.Sprintf("%q (имя %s, %d слов)", shown+" "+raw[i:], quotedText(name), len(strings.Fields(name)))
}

func quotedText(name string) string {
	if strings.HasPrefix(name, `"`) || strings.HasPrefix(name, "«") {
		return "в кавычках"
	}
	return "без кавычек"
}

// looksLikeOrg — имя отправителя — название организации, а не ФИО сотрудника.
func looksLikeOrg(name string) bool {
	l := strings.ToLower(name)
	for _, w := range []string{"ук ", "ук\"", "ооо", "управля", "северный берег", "sever", "domofon", "parking"} {
		if strings.Contains(l, w) || strings.HasPrefix(l, strings.TrimSpace(w)) {
			return true
		}
	}
	return false
}

func printDiag(w io.Writer, letters []diagLetter, mailboxes []string) {
	tw := tabwriter.NewWriter(w, 0, 4, 1, ' ', 0)
	header := "поле"
	for _, l := range letters {
		header += "\t" + l.label
	}
	fmt.Fprintln(tw, header)
	row := func(name string, f func(diagLetter) string) {
		line := name
		for _, l := range letters {
			v := "ошибка"
			if l.err == nil {
				v = f(l)
			}
			line += "\t" + v
		}
		fmt.Fprintln(tw, line)
	}
	row("ID", func(l diagLetter) string { return diagValue(l.act["ID"], mailboxes) })
	for _, k := range diagSafeKeys {
		row(k, func(l diagLetter) string { return diagValue(l.act[k], mailboxes) })
	}
	for k := range diagTextKeys {
		row(k, func(l diagLetter) string { return textPresence(l.act[k]) })
	}
	row("FROM (SETTINGS)", func(l diagLetter) string {
		s, _ := decodeMap(l.act["SETTINGS"])
		return shortFrom(rawStr(s["MESSAGE_FROM"]))
	})
	row("SETTINGS: ключи", func(l diagLetter) string { return mapKeys(l.act["SETTINGS"]) })
	row("EMAIL_META: ключи", func(l diagLetter) string {
		s, _ := decodeMap(l.act["SETTINGS"])
		return mapKeys(s["EMAIL_META"])
	})
	row("MESSAGE_HEADERS: ключи", func(l diagLetter) string {
		s, _ := decodeMap(l.act["SETTINGS"])
		return mapKeys(s["MESSAGE_HEADERS"])
	})
	row("SETTINGS: прочее", func(l diagLetter) string { return settingsScalars(l.act["SETTINGS"], mailboxes) })
	row("PROVIDER_PARAMS: ключи", func(l diagLetter) string { return mapKeys(l.act["PROVIDER_PARAMS"]) })
	row("PROVIDER_DATA", func(l diagLetter) string { return textPresence(l.act["PROVIDER_DATA"]) })
	row("COMMUNICATIONS", func(l diagLetter) string { return commsShape(l.comms) })
	row("прочие поля", func(l diagLetter) string { return otherKeys(l.act) })
	for _, l := range letters {
		if l.err != nil {
			fmt.Fprintf(w, "%s: %v\n", l.label, l.err)
		}
	}
	tw.Flush()
}

func decodeMap(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m, true
}

func rawStr(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// diagValue — значение для таблицы: «@» только у ящиков УК, длинное — обрезается.
func diagValue(raw json.RawMessage, mailboxes []string) string {
	if len(raw) == 0 {
		return "нет"
	}
	s := rawStr(raw)
	switch {
	case s == "" || s == "null":
		return "—"
	case strings.Contains(s, "@") && !isMailbox(s, mailboxes):
		return "<адрес>"
	case len([]rune(s)) > 25:
		return string([]rune(s)[:25]) + "…"
	}
	return s
}

func isMailbox(s string, mailboxes []string) bool {
	for _, mb := range mailboxes {
		if strings.Contains(strings.ToLower(s), strings.ToLower(mb)) {
			return true
		}
	}
	return false
}

func shortFrom(raw string) string {
	if raw == "" {
		return "—"
	}
	if i := strings.LastIndex(raw, "<"); i > 0 {
		name := strings.TrimSpace(raw[:i])
		if !looksLikeOrg(name) {
			name = fmt.Sprintf("<имя %d сл.>", len(strings.Fields(name)))
		}
		return name + " " + raw[i:]
	}
	return raw
}

func textPresence(raw json.RawMessage) string {
	s := rawStr(raw)
	if len(raw) == 0 {
		return "нет"
	}
	if s == "" || s == "null" || s == "[]" || s == "{}" {
		return "пусто"
	}
	return fmt.Sprintf("есть (%d)", len([]rune(s)))
}

func mapKeys(raw json.RawMessage) string {
	m, ok := decodeMap(raw)
	if !ok {
		if len(raw) == 0 {
			return "нет"
		}
		return "не объект: " + textPresence(raw)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "{}"
	}
	return strings.Join(keys, ",")
}

// settingsScalars — короткие значения SETTINGS, кроме MESSAGE_FROM, EMAIL_META и
// MESSAGE_HEADERS (выводятся отдельно); значения с «@» не выводятся.
func settingsScalars(raw json.RawMessage, mailboxes []string) string {
	m, ok := decodeMap(raw)
	if !ok {
		return "—"
	}
	var parts []string
	for k, v := range m {
		switch k {
		case "MESSAGE_FROM", "EMAIL_META", "MESSAGE_HEADERS":
			continue
		}
		parts = append(parts, k+"="+diagValue(v, mailboxes))
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ";")
}

func commsShape(comms []map[string]json.RawMessage) string {
	if len(comms) == 0 {
		return "нет"
	}
	var parts []string
	for _, c := range comms {
		parts = append(parts, fmt.Sprintf("TYPE=%s,ENTITY_TYPE_ID=%s", rawStr(c["TYPE"]), rawStr(c["ENTITY_TYPE_ID"])))
	}
	return strings.Join(parts, "|")
}

// otherKeys — поля дела, которых нет в списках выше (видно, если у писем разный состав).
func otherKeys(act map[string]json.RawMessage) string {
	known := map[string]bool{"ID": true, "OWNER_ID": true, "SETTINGS": true, "PROVIDER_PARAMS": true, "PROVIDER_DATA": true}
	for _, k := range diagSafeKeys {
		known[k] = true
	}
	for k := range diagTextKeys {
		known[k] = true
	}
	var extra []string
	for k := range act {
		if !known[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	if len(extra) == 0 {
		return "—"
	}
	return strings.Join(extra, ",")
}
