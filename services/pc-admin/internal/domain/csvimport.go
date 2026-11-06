package domain

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxImportRows — сколько строк данных принимает один импорт.
const MaxImportRows = 1000

// ImportRow — строка CSV, прошедшая проверку.
type ImportRow struct {
	Line int
	Spec MachineSpec
}

// ImportIssue — строка CSV с ошибкой (она не применяется). Reason — без содержимого строки.
type ImportIssue struct {
	Line   int
	Reason string
}

// columns — колонки CSV (по именам в заголовке; регистр не важен, прочие игнорируются).
type columns struct{ name, ip, group, assignee, readOnly int }

// ParseMachinesCSV разбирает CSV импорта машин: UTF-8 (BOM допускается), разделитель
// «,» или «;» (по заголовку), колонки name и ip обязательны, group, assignee и
// read_only — нет. Ошибка возвращается, когда файл не годится целиком (пустой, нет
// обязательных колонок, больше MaxImportRows строк); ошибки отдельных строк
// собираются в []ImportIssue, остальные строки возвращаются.
func ParseMachinesCSV(data []byte) ([]ImportRow, []ImportIssue, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, &FieldError{Field: "body", Reason: "файл пустой"}
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = detectDelimiter(data)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return nil, nil, &FieldError{Field: "body", Reason: "заголовок CSV не разобран"}
	}
	cols, err := findColumns(header)
	if err != nil {
		return nil, nil, err
	}
	var (
		rows   []ImportRow
		issues []ImportIssue
		seen   = map[string]bool{}
		count  int
	)
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			issues = append(issues, ImportIssue{Line: line, Reason: "строка не разобрана как CSV"})
			continue
		}
		if count++; count > MaxImportRows {
			return nil, nil, &FieldError{Field: "body", Reason: fmt.Sprintf("больше %d строк данных в одном файле", MaxImportRows)}
		}
		row, reason := parseRow(rec, cols, seen)
		if reason != "" {
			issues = append(issues, ImportIssue{Line: line, Reason: reason})
			continue
		}
		rows = append(rows, ImportRow{Line: line, Spec: row})
	}
	return rows, issues, nil
}

func parseRow(rec []string, c columns, seen map[string]bool) (MachineSpec, string) {
	get := func(i int) string {
		if i < 0 || i >= len(rec) {
			return ""
		}
		return rec[i]
	}
	readOnly, ok := parseBool(get(c.readOnly))
	if !ok {
		return MachineSpec{}, "read_only: ожидается true/false, 1/0 или да/нет"
	}
	group, assignee := get(c.group), get(c.assignee)
	// Своего пароля у CSV-строки нет: вход — эталонный пароль из окружения; пароль
	// при необходимости задаётся потом в форме изменения машины.
	spec, err := NewSpec(get(c.name), get(c.ip), &group, &assignee, readOnly, "")
	if err != nil {
		return MachineSpec{}, err.Error()
	}
	if seen[spec.IP] {
		return MachineSpec{}, "ip: адрес повторяется в файле"
	}
	seen[spec.IP] = true
	return spec, ""
}

func detectDelimiter(data []byte) rune {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	if bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		return ';'
	}
	return ','
}

func findColumns(header []string) (columns, error) {
	c := columns{name: -1, ip: -1, group: -1, assignee: -1, readOnly: -1}
	for i, h := range header {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "name":
			c.name = i
		case "ip":
			c.ip = i
		case "group":
			c.group = i
		case "assignee":
			c.assignee = i
		case "read_only":
			c.readOnly = i
		}
	}
	if c.name < 0 || c.ip < 0 {
		return columns{}, &FieldError{Field: "body", Reason: "в заголовке нужны колонки name и ip"}
	}
	return c, nil
}

// parseBool разбирает флаг; пусто — false.
func parseBool(s string) (value, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "false", "0", "нет":
		return false, true
	case "true", "1", "да":
		return true, true
	}
	return false, false
}
