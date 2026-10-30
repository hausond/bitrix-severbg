package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

func runDiscover(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var common commonFlags
	common.register(fs)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "video-access-tools discover — воронки, стадии с количеством сделок и поля сделки")
		fs.PrintDefaults()
	}
	if err := app.ParseFlags(fs, args); err != nil {
		return err
	}
	a, err := common.setup(fs, stderr)
	if err != nil {
		return err
	}

	// 1. Воронки.
	cats, err := a.client.ListCategories(ctx)
	if err != nil {
		return err
	}
	selected, catErr := a.resolveCategory(cats, common.category)

	fmt.Fprintf(stdout, "== Воронки сделок (%d) ==\n", len(cats))
	tw := newTable(stdout)
	fmt.Fprintln(tw, "ID\tНазвание\t")
	for _, c := range cats {
		mark := ""
		if catErr == nil && c.ID == selected.ID {
			mark = "  <- выбрана"
		}
		if c.IsDefault {
			mark += "  (основная)"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\n", c.ID, c.Name, mark)
	}
	tw.Flush()
	fmt.Fprintln(stdout)

	// 2. Стадии выбранной воронки и количество сделок в каждой.
	if catErr != nil {
		if common.category.set {
			return catErr
		}
		a.log.Warn("стадии не показаны", "причина", catErr.Error())
	} else if err := printStages(ctx, a, stdout, selected); err != nil {
		return err
	}

	// 3. Поля сделки.
	fields, err := a.client.DealFields(ctx)
	if err != nil {
		return err
	}
	printFields(stdout, fields)
	return nil
}

func printStages(ctx context.Context, a *cli, stdout io.Writer, cat bitrix.Category) error {
	stages, err := a.client.ListStages(ctx, cat.ID)
	if err != nil {
		return err
	}
	catID := cat.ID
	fmt.Fprintf(stdout, "== Стадии воронки %d «%s» (%s, %d шт.) ==\n", cat.ID, cat.Name, bitrix.StageEntityID(cat.ID), len(stages))
	tw := newTable(stdout)
	fmt.Fprintln(tw, "STATUS_ID\tНазвание\tПорядок\tСемантика\tСделок\t")
	// Счётчиков сделок в шлюзе нет: один обход воронки (только id и стадия).
	byStage, total := map[string]int{}, 0
	err = a.client.ListDeals(ctx, bitrix.DealQuery{CategoryID: &catID, Select: []string{"id", "stageId"}}, func(d bitrix.Deal) bool {
		byStage[d.StageID]++
		total++
		return true
	})
	if err != nil {
		return err
	}
	sum := 0
	for _, s := range stages {
		n := byStage[s.StatusID]
		sum += n
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t\n", s.StatusID, s.Name, s.Sort, semanticsName(s.Semantics), n)
	}
	tw.Flush()
	fmt.Fprintf(stdout, "Всего сделок в воронке: %d", total)
	if total != sum {
		fmt.Fprintf(stdout, " (по стадиям из справочника: %d — часть сделок в стадиях вне справочника)", sum)
	}
	fmt.Fprint(stdout, "\n\n")
	return nil
}

func semanticsName(s string) string {
	switch strings.ToUpper(s) {
	case "S":
		return "успех"
	case "F":
		return "провал"
	}
	return "в работе"
}

func printFields(stdout io.Writer, fields []bitrix.FieldMeta) {
	var std, uf []bitrix.FieldMeta
	for _, f := range fields {
		if f.IsUserField() {
			uf = append(uf, f)
		} else {
			std = append(std, f)
		}
	}
	sort.Slice(uf, func(i, j int) bool { return uf[i].Label() < uf[j].Label() })

	fmt.Fprintf(stdout, "== Поля сделки: пользовательские UF (%d) ==\n", len(uf))
	printFieldTable(stdout, uf)
	fmt.Fprintf(stdout, "\n== Поля сделки: стандартные (%d) ==\n", len(std))
	printFieldTable(stdout, std)
}

func printFieldTable(stdout io.Writer, fields []bitrix.FieldMeta) {
	tw := newTable(stdout)
	fmt.Fprintln(tw, "Код\tUPPER_NAME\tТип\tНазвание\tПризнаки\t")
	for _, f := range fields {
		var flags []string
		if f.IsMultiple {
			flags = append(flags, "множ.")
		}
		if f.IsRequired {
			flags = append(flags, "обяз.")
		}
		if f.IsReadOnly {
			flags = append(flags, "только чтение")
		}
		if f.StatusType != "" {
			flags = append(flags, "справочник "+f.StatusType)
		}
		upper := f.UpperName
		if upper == f.Code {
			upper = "—"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t\n", f.Code, upper, f.Type, f.Label(), strings.Join(flags, ", "))
		if len(f.Items) > 0 {
			ids := make([]string, 0, len(f.Items))
			for id := range f.Items {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				fmt.Fprintf(tw, "\t\t\t    • %s = %s\t\t\n", id, f.Items[id])
			}
		}
	}
	tw.Flush()
}

func newTable(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
}
