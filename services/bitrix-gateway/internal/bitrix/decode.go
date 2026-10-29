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

func rawFloat(raw json.RawMessage) float64 {
	s := strings.TrimSpace(rawString(raw))
	if s == "" {
		return 0
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func rawBool(raw json.RawMessage) bool {
	switch strings.ToUpper(strings.TrimSpace(rawString(raw))) {
	case "TRUE", "Y", "1":
		return true
	}
	return false
}

// rawInts читает число или массив чисел.
func rawInts(raw json.RawMessage) []int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil
		}
		var out []int64
		for _, it := range items {
			if n := rawInt(it); n != 0 {
				out = append(out, n)
			}
		}
		return out
	}
	if n := rawInt(raw); n != 0 {
		return []int64{n}
	}
	return nil
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}
