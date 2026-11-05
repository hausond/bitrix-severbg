package domain

import (
	"regexp"
	"strconv"
)

// Размер страницы списков (стандарт §6.3).
const (
	DefaultLimit = 50
	MaxLimit     = 500
)

var machineIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidMachineID — идентификатор машины в каноническом виде UUID.
func ValidMachineID(id string) bool { return machineIDRe.MatchString(id) }

// PageLimit возвращает размер страницы: nil — DefaultLimit.
func PageLimit(limit *int) (int, error) {
	if limit == nil {
		return DefaultLimit, nil
	}
	if *limit < 1 || *limit > MaxLimit {
		return 0, &FieldError{Field: "limit", Reason: "ожидается число от 1 до 500"}
	}
	return *limit, nil
}

// MachineCursor разбирает курсор списка машин: это id последней машины страницы;
// nil и пустая строка — первая страница.
func MachineCursor(cursor *string) (string, error) {
	if cursor == nil || *cursor == "" {
		return "", nil
	}
	if !ValidMachineID(*cursor) {
		return "", &FieldError{Field: "cursor", Reason: "курсор не распознан"}
	}
	return *cursor, nil
}

// AuditCursor разбирает курсор журнала аудита: номер последней записи страницы
// (0 — первая страница).
func AuditCursor(cursor *string) (int64, error) {
	if cursor == nil || *cursor == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(*cursor, 10, 64)
	if err != nil || n < 1 {
		return 0, &FieldError{Field: "cursor", Reason: "курсор не распознан"}
	}
	return n, nil
}
