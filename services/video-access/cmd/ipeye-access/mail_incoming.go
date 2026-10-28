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

// mail-incoming (шаг 8.1) — входящие письма (ответы жильцов) по сделке и контакту и
// последние входящие письма ящика УК (только чтение). Выводятся ID письма, к чему
// привязано, время и число вложений; темы, тексты, адреса и имена файлов — нет.

func runMailIncoming(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mail-incoming", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		common  commonFlags
		deal    int64
		contact int64
		mailbox string
		since   time.Duration
	)
	common.register(fs)
	fs.Int64Var(&deal, "deal", 0, "сделка")
	fs.Int64Var(&contact, "contact", 0, "контакт")
	fs.StringVar(&mailbox, "mailbox", "", "ящик УК: его входящие письма за --since")
	fs.DurationVar(&since, "since", time.Hour, "за какой срок смотреть входящие письма ящика")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}
	type query struct {
		title  string
		filter map[string]any
		match  func(bitrix.IncomingEmail) bool
	}
	var qs []query
	if deal > 0 {
		qs = append(qs, query{fmt.Sprintf("по сделке %d", deal), map[string]any{"OWNER_TYPE_ID": 2, "OWNER_ID": deal}, nil})
	}
	if contact > 0 {
		qs = append(qs, query{fmt.Sprintf("по контакту %d", contact), map[string]any{"OWNER_TYPE_ID": 3, "OWNER_ID": contact}, nil})
	}
	if mb := strings.ToLower(strings.TrimSpace(mailbox)); mb != "" {
		filter := map[string]any{}
		if since > 0 {
			filter[">=CREATED"] = time.Now().Add(-since).Format(time.RFC3339)
		}
		qs = append(qs, query{fmt.Sprintf("ящика %s за %s (0 — последние 200)", mb, since), filter,
			func(e bitrix.IncomingEmail) bool { return strings.Contains(e.To, mb) }})
	}
	for _, q := range qs {
		list, err := a.client.ListIncomingEmails(ctx, q.filter, 200)
		if err != nil {
			return err
		}
		var rows []bitrix.IncomingEmail
		for _, e := range list {
			if q.match == nil || q.match(e) {
				rows = append(rows, e)
			}
		}
		fmt.Fprintf(stdout, "Входящие письма %s: %d", q.title, len(rows))
		if q.match != nil {
			noTo, newest := 0, ""
			for _, e := range list {
				if e.To == "" {
					noTo++
				}
			}
			if len(list) > 0 {
				newest = fmt.Sprintf(", новейшее #%d от %s (%s %d)", list[0].ID, list[0].Created, ownerName(list[0].OwnerTypeID), list[0].OwnerID)
			}
			fmt.Fprintf(stdout, " (всего входящих за срок %d, без EMAIL_META.to %d%s)", len(list), noTo, newest)
		}
		fmt.Fprintln(stdout)
		for _, e := range rows {
			fmt.Fprintf(stdout, "  #%d — %s %d, создано %s, вложения: %s\n", e.ID, ownerName(e.OwnerTypeID), e.OwnerID, e.Created, filesText(e.Files))
		}
	}
	return nil
}

func ownerName(typeID int64) string {
	switch typeID {
	case 2:
		return "сделка"
	case 3:
		return "контакт"
	case 1:
		return "лид"
	case 4:
		return "компания"
	}
	return fmt.Sprintf("тип %d", typeID)
}

func filesText(files map[string]int) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if files[k] < 0 {
			parts = append(parts, k+"=поля нет")
		} else {
			parts = append(parts, fmt.Sprintf("%s=%d", k, files[k]))
		}
	}
	return strings.Join(parts, ", ")
}
