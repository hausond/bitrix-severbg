// Package requests — доменная модель заявки жильца и её сборка из сделки Битрикс24.
package requests

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// Request — заявка: сделка из воронки с разобранными полями и контактами.
type Request struct {
	ID           int64
	Title        string
	CreatedTime  string
	StageID      string
	StageName    string
	AssignedByID int64
	AssignedName string
	Opportunity  float64
	CurrencyID   string
	Fields       []FieldValue // все непустые поля сделки
	Contacts     []Contact
}

// FieldValue — непустое поле сделки в человекочитаемом виде.
type FieldValue struct {
	Code        string
	Label       string
	Value       string
	IsUserField bool
}

// Contact — контакт, привязанный к заявке.
type Contact struct {
	ID     int64
	Name   string
	Emails []string
	Phones []string
}

// Lookup — справочники для перевода кодов в названия.
type Lookup struct {
	Fields map[string]bitrix.FieldMeta // ключ — код поля (как в сделке)
	Stages map[string]bitrix.Stage     // ключ — STATUS_ID
}

// NewLookup строит справочники из списков полей и стадий.
func NewLookup(fields []bitrix.FieldMeta, stages []bitrix.Stage) Lookup {
	lk := Lookup{
		Fields: make(map[string]bitrix.FieldMeta, len(fields)),
		Stages: make(map[string]bitrix.Stage, len(stages)),
	}
	for _, f := range fields {
		lk.Fields[f.Code] = f
	}
	for _, s := range stages {
		lk.Stages[s.StatusID] = s
	}
	return lk
}

// hiddenFields — служебные поля, которые не показываем: searchContent —
// поисковый индекс портала (склейка всех значений, частично в искажённом виде),
// его нет в crm.item.fields.
var hiddenFields = map[string]bool{"searchContent": true}

// Build собирает заявку из сделки. Ответственного и контакты заполняет вызывающий:
// для них нужны отдельные запросы к порталу.
func Build(d bitrix.Deal, lk Lookup) Request {
	r := Request{
		ID:           d.ID,
		Title:        d.Title,
		CreatedTime:  d.CreatedTime,
		StageID:      d.StageID,
		AssignedByID: d.AssignedByID,
		Opportunity:  d.Opportunity,
		CurrencyID:   d.CurrencyID,
	}
	if s, ok := lk.Stages[d.StageID]; ok {
		r.StageName = s.Name
	}

	for code, raw := range d.Fields {
		if bitrix.IsEmpty(raw) || hiddenFields[code] {
			continue
		}
		meta, ok := lk.Fields[code]
		if !ok {
			meta = bitrix.FieldMeta{Code: code, UpperName: strings.ToUpper(code)}
		}
		value := FormatValue(meta, raw, lk)
		if value == "" {
			continue
		}
		r.Fields = append(r.Fields, FieldValue{
			Code:        code,
			Label:       meta.Label(),
			Value:       value,
			IsUserField: meta.IsUserField(),
		})
	}
	// Сначала стандартные поля, потом пользовательские; внутри — по названию.
	sort.Slice(r.Fields, func(i, j int) bool {
		a, b := r.Fields[i], r.Fields[j]
		if a.IsUserField != b.IsUserField {
			return !a.IsUserField
		}
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		return a.Code < b.Code
	})
	return r
}

// FormatValue переводит сырое значение поля в строку: варианты списков —
// в их текст, стадии — в название, массивы — через запятую.
func FormatValue(meta bitrix.FieldMeta, raw json.RawMessage, lk Lookup) string {
	raw = bytes.TrimSpace(raw)
	if bitrix.IsEmpty(raw) {
		return ""
	}
	switch kind(raw) {
	case kindArray:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return string(raw)
		}
		var parts []string
		for _, it := range items {
			if s := FormatValue(meta, it, lk); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case kindObject:
		// Файл: {"id":35729,"url":"…","urlMachine":"…"} — ссылки длинные и
		// содержат токены доступа, показываем только ID файла.
		if meta.Type == "file" {
			var f struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(raw, &f) == nil && !bitrix.IsEmpty(f.ID) {
				return "файл #" + strings.Trim(string(f.ID), `"`)
			}
		}
		var buf bytes.Buffer
		if json.Compact(&buf, raw) != nil {
			return string(raw)
		}
		return buf.String()
	case kindBool:
		if string(raw) == "true" {
			return "да"
		}
		return "нет"
	case kindScalar:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			s = string(raw)
		}
		s = strings.TrimSpace(s)
		if v, ok := meta.Items[s]; ok && v != "" {
			return v
		}
		if meta.Type == "crm_status" && (meta.Code == "stageId" || strings.Contains(meta.StatusType, "DEAL_STAGE")) {
			if st, ok := lk.Stages[s]; ok && st.Name != "" {
				return st.Name + " (" + s + ")"
			}
		}
		return s
	}
	return string(raw)
}

// Виды JSON-значения поля портала (по первому символу).
const (
	kindInvalid = iota
	kindArray
	kindObject
	kindBool
	kindScalar // строка или число
)

func kind(raw json.RawMessage) int {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return kindInvalid
	}
	switch c := raw[0]; {
	case c == '[':
		return kindArray
	case c == '{':
		return kindObject
	case string(raw) == "true" || string(raw) == "false":
		return kindBool
	case c == '"' || c == '-' || (c >= '0' && c <= '9'):
		return kindScalar
	}
	return kindInvalid
}
