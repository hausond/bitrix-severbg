package bitrix

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Портал отдаёт числа то числом, то строкой ("ID": "101" в crm.status.list,
// "id": 101 в crm.item.list), а пустые значения — null или "".
// Хелперы ниже читают все варианты.

func rawString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func rawInt(raw json.RawMessage) int64 {
	s := strings.TrimSpace(rawString(raw))
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

// IsEmpty — пустое значение поля портала: нет значения, null, "", false, [] или {}.
func IsEmpty(raw json.RawMessage) bool {
	s := bytes.Trim(raw, jsonSpace)
	switch {
	case len(s) == 0, string(s) == "null", string(s) == `""`, string(s) == "false":
		return true
	case s[0] == '[' || s[0] == '{':
		return len(s) < 2 || len(bytes.Trim(s[1:len(s)-1], jsonSpace)) == 0
	}
	return false
}

// jsonSpace — пробельные символы JSON.
const jsonSpace = " \t\r\n"
