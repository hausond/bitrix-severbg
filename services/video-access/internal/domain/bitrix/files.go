package bitrix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// FileRef — файл из файлового UF-поля сделки. Скачивается по сделке и id файла
// (адаптер шлюза); ссылок с подписью портала в нём нет.
type FileRef struct {
	ID    int64
	Field string // код UF-поля
}

// String — представление для логов, без ссылок.
func (f FileRef) String() string { return fmt.Sprintf("файл #%d (%s)", f.ID, f.Field) }

// DealFiles разбирает файловое поле сделки: один объект или массив
// {"id":…, "url":…, "urlMachine":…}. Файлы без urlMachine пропускаются.
func DealFiles(d Deal, field string) []FileRef {
	raw := bytes.TrimSpace(d.Fields[field])
	if IsEmpty(raw) {
		return nil
	}
	var items []json.RawMessage
	if raw[0] == '[' {
		if json.Unmarshal(raw, &items) != nil {
			return nil
		}
	} else {
		items = []json.RawMessage{raw}
	}
	var out []FileRef
	for _, it := range items {
		var f struct {
			ID         json.RawMessage `json:"id"`
			URLMachine string          `json:"urlMachine"`
		}
		if json.Unmarshal(it, &f) != nil || f.URLMachine == "" {
			continue
		}
		if _, err := url.Parse(f.URLMachine); err != nil {
			continue
		}
		out = append(out, FileRef{ID: rawInt(f.ID), Field: field})
	}
	return out
}

// File — скачанный файл. Data — только в памяти; Name может содержать
// персональные данные (жильцы называют файлы своим ФИО) — не выводить.
type File struct {
	Ref         FileRef
	Name        string
	ContentType string
	Data        []byte
}

// Ext — расширение имени файла в нижнем регистре (".jpg"), если есть.
func (f File) Ext() string { return strings.ToLower(path.Ext(f.Name)) }
