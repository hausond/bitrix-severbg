package decisions

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// WriteCSV пишет выгрузку: заголовок и строка на сделку, по возрастанию deal_id.
// Строки проверяются (Row.Validate); при первой же недопустимой записи выгрузка
// отклоняется целиком.
func WriteCSV(w io.Writer, rows []Row) error {
	sorted := append([]Row(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].DealID < sorted[j].DealID })
	for _, r := range sorted {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(Columns); err != nil {
		return err
	}
	for _, r := range sorted {
		f := r.fields()
		rec := []string{strconv.FormatInt(r.DealID, 10)}
		for _, col := range Columns[1:] {
			rec = append(rec, f[col])
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ReadCSV читает выгрузку, записанную WriteCSV.
func ReadCSV(r io.Reader) ([]Row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = len(Columns)
	head, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("заголовок: %w", err)
	}
	if strings.Join(head, ",") != strings.Join(Columns, ",") {
		return nil, errors.New("заголовок не совпадает с форматом выгрузки решений")
	}
	var rows []Row
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(rec[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("deal_id %q: %w", rec[0], err)
		}
		rows = append(rows, Row{
			DealID: id, FormID: rec[1], Status: rec[2], Verdict: rec[3], Route: rec[4],
			Reasons: splitList(rec[5]), HouseID: rec[6], Steps: splitList(rec[7]),
		})
	}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ";")
}
