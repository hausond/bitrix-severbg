package domain

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
)

// routerColumns — индексы колонок CSV импорта роутеров; -1 — колонки нет.
type routerColumns struct{ name, host, password, username int }

// ParseRoutersCSV разбирает импорт роутеров: книгу Excel (.xlsx, первый лист) или CSV в UTF-8 (BOM допускается),
// разделитель «;» или «,» (по заголовку).
// Заголовки — без учёта регистра и пробелов: адрес объекта «Адрес»/name/address, хост «ip»/host (значение host:port
// или host; порт в ячейке — это порт Winbox, он отбрасывается и вместо него ставится ImportRouterPort), пароль
// «Пароль»/password, логин «Логин»/username; прочие колонки (в том числе «Статус») игнорируются.
// Ошибка возвращается, когда файл не годится целиком (пустой, больше предела размера или строк, нет обязательных
// колонок); ошибки отдельных строк собираются в []RouterImportIssue, остальные строки возвращаются.
// Ни значения строк, ни пароли в ошибки не попадают. Логин в ячейке пустой или колонки нет — Username пуст (подставит вызывающий).
func ParseRoutersCSV(data []byte) (rows []RouterImportRow, issues []RouterImportIssue, total int, err error) {
	if len(data) > MaxRouterImportBytes {
		return nil, nil, 0, &FieldError{Field: "body", Reason: fmt.Sprintf("файл больше %d КиБ", MaxRouterImportBytes>>10)}
	}
	// Книга Excel (.xlsx, а также .xls — для него вернётся понятный отказ) превращается в CSV первого листа.
	if IsXLSX(data) || bytes.HasPrefix(data, oleSignature) {
		csvData, xerr := xlsxToCSV(data)
		if xerr != nil {
			return nil, nil, 0, xerr
		}
		data = csvData
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, 0, &FieldError{Field: "body", Reason: "файл пустой"}
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = detectDelimiter(data)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return nil, nil, 0, &FieldError{Field: "body", Reason: "заголовок CSV не разобран"}
	}
	cols, err := findRouterColumns(header)
	if err != nil {
		return nil, nil, 0, err
	}
	seen := map[string]bool{}
	for {
		rec, rerr := r.Read()
		if errors.Is(rerr, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if rerr != nil {
			total++
			if total > MaxRouterImportRows {
				return nil, nil, 0, tooManyRows()
			}
			issues = append(issues, RouterImportIssue{Line: line, Code: ImportBadCSV, Reason: "строка не разобрана как CSV"})
			continue
		}
		if emptyRecord(rec) {
			continue
		}
		if total++; total > MaxRouterImportRows {
			return nil, nil, 0, tooManyRows()
		}
		row, issue := parseRouterRow(rec, cols, seen)
		if issue != nil {
			issue.Line = line
			issues = append(issues, *issue)
			continue
		}
		row.Line = line
		rows = append(rows, row)
	}
	return rows, issues, total, nil
}

func tooManyRows() error {
	return &FieldError{Field: "body", Reason: fmt.Sprintf("больше %d строк данных в одном файле", MaxRouterImportRows)}
}

func emptyRecord(rec []string) bool {
	for _, f := range rec {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

func parseRouterRow(rec []string, c routerColumns, seen map[string]bool) (RouterImportRow, *RouterImportIssue) {
	get := func(i int) string {
		if i < 0 || i >= len(rec) {
			return ""
		}
		return rec[i]
	}
	issue := func(code, reason string) (RouterImportRow, *RouterImportIssue) {
		return RouterImportRow{}, &RouterImportIssue{Code: code, Reason: reason}
	}
	name := get(c.name)
	if strings.TrimSpace(name) == "" {
		return issue(ImportNameRequired, "название объекта: обязательное поле")
	}
	if err := CheckRouterName("name", name); err != nil {
		return issue(ImportNameInvalid, err.Error())
	}
	hostCell := get(c.host)
	if strings.TrimSpace(hostCell) == "" {
		return issue(ImportHostRequired, "ip: обязательное поле")
	}
	// Порт в ячейке — порт Winbox из таблицы: проверяется как число, но отбрасывается; роутер опрашивается по SSH
	// на ImportRouterPort.
	host, _, err := ParseHostPort("ip", hostCell)
	port := ImportRouterPort
	if err != nil {
		code := ImportHostInvalid
		var fe *FieldError
		if errors.As(err, &fe) && fe.Field == "port" {
			code = ImportPortInvalid
		}
		return issue(code, err.Error())
	}
	user := strings.TrimSpace(get(c.username))
	if user != "" {
		if err := CheckRouterUser("username", user); err != nil {
			return issue(ImportUserInvalid, err.Error())
		}
	}
	// Пароль в ячейке: ни он, ни ячейка в отчёт не попадают. Слишком длинный или с управляющими символами — ошибка
	// строки; короткий (заглушка) — не ошибка: роутер получит no_password.
	pw := Secret(strings.TrimSpace(get(c.password)))
	if err := CheckPassword("password", pw.Reveal()); err != nil {
		return issue(ImportPassBad, "пароль: недопустимое значение")
	}
	key := fmt.Sprintf("%s:%d", host, port)
	if seen[key] {
		return issue(ImportDuplicateInCSV, "ip: пара адрес+порт повторяется в файле")
	}
	seen[key] = true
	return RouterImportRow{Name: strings.TrimSpace(name), Host: host, Port: port, Username: user, Password: pw}, nil
}

func normalizeHeader(h string) string {
	h = strings.ToLower(h)
	h = strings.TrimPrefix(h, "\ufeff")
	return strings.Join(strings.Fields(h), "")
}

func findRouterColumns(header []string) (routerColumns, error) {
	c := routerColumns{name: -1, host: -1, password: -1, username: -1}
	for i, h := range header {
		switch normalizeHeader(h) {
		case "адрес", "name", "address":
			if c.name < 0 {
				c.name = i
			}
		case "ip", "host":
			if c.host < 0 {
				c.host = i
			}
		case "пароль", "password":
			if c.password < 0 {
				c.password = i
			}
		case "логин", "username":
			if c.username < 0 {
				c.username = i
			}
		}
	}
	if c.name < 0 || c.host < 0 {
		return routerColumns{}, &FieldError{Field: "body", Reason: "в заголовке нужны колонки «Адрес» (name) и «ip» (host)"}
	}
	return c, nil
}
