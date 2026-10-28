package decisions

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Change — отличие одной колонки одной сделки.
type Change struct {
	DealID int64
	Column string
	A, B   string
}

// Result — итог сравнения двух выгрузок.
type Result struct {
	CountA, CountB int
	OnlyA, OnlyB   []int64
	Changes        []Change
	// Common — сделок в обеих выгрузках; Identical — из них совпавших во всех колонках.
	Common, Identical int
	// ByColumn — число сделок, отличающихся в колонке.
	ByColumn map[string]int
}

// Differs — есть ли хоть одно отличие.
func (r Result) Differs() bool {
	return len(r.OnlyA) > 0 || len(r.OnlyB) > 0 || len(r.Changes) > 0
}

// Diff сравнивает выгрузки A и B по сделкам и колонкам.
func Diff(a, b []Row) Result {
	res := Result{CountA: len(a), CountB: len(b), ByColumn: map[string]int{}}
	rowsA, rowsB := index(a), index(b)
	ids := make([]int64, 0, len(rowsA)+len(rowsB))
	for id := range rowsA {
		ids = append(ids, id)
	}
	for id := range rowsB {
		if _, ok := rowsA[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		ra, okA := rowsA[id]
		rb, okB := rowsB[id]
		switch {
		case !okB:
			res.OnlyA = append(res.OnlyA, id)
			continue
		case !okA:
			res.OnlyB = append(res.OnlyB, id)
			continue
		}
		res.Common++
		fa, fb := ra.fields(), rb.fields()
		same := true
		for _, col := range Columns[1:] {
			if fa[col] == fb[col] {
				continue
			}
			same = false
			res.ByColumn[col]++
			res.Changes = append(res.Changes, Change{DealID: id, Column: col, A: fa[col], B: fb[col]})
		}
		if same {
			res.Identical++
		}
	}
	return res
}

func index(rows []Row) map[int64]Row {
	m := make(map[int64]Row, len(rows))
	for _, r := range rows {
		m[r.DealID] = r
	}
	return m
}

// Print печатает итог сравнения: отличия по сделкам и колонкам, затем сводку.
// В выводе только служебные значения выгрузки.
func (r Result) Print(w io.Writer) {
	if len(r.OnlyA) > 0 {
		fmt.Fprintf(w, "Только в A (%d): %s\n", len(r.OnlyA), joinIDs(r.OnlyA))
	}
	if len(r.OnlyB) > 0 {
		fmt.Fprintf(w, "Только в B (%d): %s\n", len(r.OnlyB), joinIDs(r.OnlyB))
	}
	for _, c := range r.Changes {
		fmt.Fprintf(w, "#%d %s: %q → %q\n", c.DealID, c.Column, c.A, c.B)
	}
	fmt.Fprintf(w, "Сделок: A %d, B %d; общих %d, совпали во всех колонках %d, отличаются %d\n",
		r.CountA, r.CountB, r.Common, r.Identical, r.Common-r.Identical)
	for _, col := range Columns[1:] {
		fmt.Fprintf(w, "  %-9s совпало %d, отличается %d\n", col, r.Common-r.ByColumn[col], r.ByColumn[col])
	}
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ", ")
}
