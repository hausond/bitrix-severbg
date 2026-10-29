package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	b24 "github.com/bitrix24/b24gosdk"
)

// EntityTypeDeal — entityTypeId сделки в универсальных методах crm.item.*.
const EntityTypeDeal = 2

// Category — воронка (направление) сделок.
type Category struct {
	ID        int64
	Name      string
	Sort      int64
	IsDefault bool
}

// ListCategories возвращает воронки сделок (crm.category.list, entityTypeId=2).
// Ответ: {"result":{"categories":[{"id":0,"name":"…","sort":…,"isDefault":"Y"}]}}.
func (c *Client) ListCategories(ctx context.Context) ([]Category, error) {
	const method = "crm.category.list"
	var out []Category
	err := c.listAll(ctx, method, map[string]any{"entityTypeId": EntityTypeDeal}, "categories",
		func(row json.RawMessage) (bool, error) {
			m, err := decodeObject(row)
			if err != nil {
				return false, unexpected(method, "воронка: %v", err)
			}
			out = append(out, Category{
				ID:        rawInt(m["id"]),
				Name:      rawString(m["name"]),
				Sort:      rawInt(m["sort"]),
				IsDefault: rawBool(m["isDefault"]),
			})
			return true, nil
		})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Stage — стадия сделки из справочника crm.status.
type Stage struct {
	StatusID   string // например "C5:NEW"; именно это значение лежит в stageId сделки
	Name       string
	Sort       int64
	Semantics  string // "S" — успех, "F" — провал, "" — в работе
	CategoryID int64
}

// StageEntityID возвращает ENTITY_ID справочника стадий воронки:
// DEAL_STAGE для основной (id=0) и DEAL_STAGE_<id> для остальных
// (см. crm.status.entity.types в документации).
func StageEntityID(categoryID int64) string {
	if categoryID == 0 {
		return "DEAL_STAGE"
	}
	return "DEAL_STAGE_" + strconv.FormatInt(categoryID, 10)
}

// ListStages возвращает стадии воронки в порядке SORT (crm.status.list).
func (c *Client) ListStages(ctx context.Context, categoryID int64) ([]Stage, error) {
	const method = "crm.status.list"
	params := map[string]any{
		"order":  map[string]any{"SORT": "ASC"},
		"filter": map[string]any{"ENTITY_ID": StageEntityID(categoryID)},
	}
	var out []Stage
	err := c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "стадия: %v", err)
		}
		out = append(out, Stage{
			StatusID:   rawString(m["STATUS_ID"]),
			Name:       rawString(m["NAME"]),
			Sort:       rawInt(m["SORT"]),
			Semantics:  rawString(m["SEMANTICS"]),
			CategoryID: rawInt(m["CATEGORY_ID"]),
		})
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Sort < out[j].Sort })
	return out, nil
}

// FieldMeta — описание поля сделки из crm.item.fields.
type FieldMeta struct {
	Code       string // ключ поля в ответе crm.item.list (title, stageId, UF_CRM_…)
	UpperName  string // имя в верхнем регистре (TITLE, STAGE_ID, UF_CRM_…)
	Type       string // string, integer, crm_status, enumeration, user, …
	Title      string
	ListLabel  string // для UF-полей, если портал их вернул
	FormLabel  string
	IsMultiple bool
	IsRequired bool
	IsReadOnly bool
	StatusType string            // для полей типа crm_status
	Items      map[string]string // варианты списка (enumeration): ID → значение
}

// DealFields возвращает описание всех полей сделки (crm.item.fields, entityTypeId=2).
// useOriginalUfNames=Y — чтобы UF-поля назывались UF_CRM_*, как в карточке
// сделки, а не ufCrm*. Тот же флаг передаётся в crm.item.list, поэтому ключи
// совпадают. Ответ: {"result":{"fields":{"<код>":{"type":…,"title":…}}}}.
func (c *Client) DealFields(ctx context.Context) ([]FieldMeta, error) {
	const method = "crm.item.fields"
	res, err := c.call(ctx, method, map[string]any{
		"entityTypeId":       EntityTypeDeal,
		"useOriginalUfNames": "Y",
	})
	if err != nil {
		return nil, err
	}
	return parseFields(method, res.Result)
}

func parseFields(method string, result json.RawMessage) ([]FieldMeta, error) {
	var body struct {
		Fields map[string]json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return nil, unexpected(method, "%v", err)
	}
	if body.Fields == nil {
		return nil, unexpected(method, "в result нет ключа \"fields\"")
	}
	out := make([]FieldMeta, 0, len(body.Fields))
	for code, raw := range body.Fields {
		m, err := decodeObject(raw)
		if err != nil {
			return nil, unexpected(method, "поле %s: %v", code, err)
		}
		f := FieldMeta{
			Code:       code,
			UpperName:  rawString(m["upperName"]),
			Type:       rawString(m["type"]),
			Title:      rawString(m["title"]),
			ListLabel:  labelText(m["listLabel"]),
			FormLabel:  labelText(m["formLabel"]),
			IsMultiple: rawBool(m["isMultiple"]),
			IsRequired: rawBool(m["isRequired"]),
			IsReadOnly: rawBool(m["isReadOnly"]),
			StatusType: rawString(m["statusType"]),
			Items:      parseItems(m["items"]),
		}
		if f.UpperName == "" {
			f.UpperName = strings.ToUpper(code)
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

// labelText читает подпись: строку или объект по языкам {"ru": "…"}.
func labelText(raw json.RawMessage) string {
	if len(raw) > 0 && raw[0] == '{' {
		var byLang map[string]string
		if json.Unmarshal(raw, &byLang) == nil {
			if s := byLang["ru"]; s != "" {
				return s
			}
			for _, s := range byLang {
				if s != "" {
					return s
				}
			}
		}
		return ""
	}
	return rawString(raw)
}

// parseItems читает варианты списочного поля: [{"ID":"1","VALUE":"…"}]
// (регистр ключей у разных методов разный).
func parseItems(raw json.RawMessage) map[string]string {
	var rows []map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &rows) != nil || len(rows) == 0 {
		return nil
	}
	items := make(map[string]string, len(rows))
	for _, row := range rows {
		var id, value string
		for k, v := range row {
			switch strings.ToUpper(k) {
			case "ID":
				id = rawString(v)
			case "VALUE":
				value = rawString(v)
			}
		}
		if id != "" {
			items[id] = value
		}
	}
	return items
}

// Deal — сделка из crm.item.list или crm.item.get. Основные поля разобраны, все
// поля целиком лежат в Fields (ключ — код поля из DealFields). Поля — ПДн жильцов.
type Deal struct {
	ID           int64
	Title        string
	CategoryID   int64
	StageID      string
	AssignedByID int64
	Opportunity  float64
	CurrencyID   string
	CreatedTime  string
	// MovedTime — время последней смены стадии (со смещением, +03:00); пусто — нет в выборке.
	MovedTime  string
	ContactIDs []int64
	Fields     map[string]json.RawMessage
}

func decodeDeal(raw json.RawMessage) (Deal, error) {
	if b24.Result(raw).Kind() == b24.KindArray {
		return Deal{}, errors.New("портал вернул строку сделки массивом вместо объекта " +
			"(так бывает при useOriginalUfNames=Y с явным select)")
	}
	m, err := decodeObject(raw)
	if err != nil {
		return Deal{}, err
	}
	d := Deal{
		ID:           rawInt(m["id"]),
		Title:        rawString(m["title"]),
		CategoryID:   rawInt(m["categoryId"]),
		StageID:      rawString(m["stageId"]),
		AssignedByID: rawInt(m["assignedById"]),
		Opportunity:  rawFloat(m["opportunity"]),
		CurrencyID:   rawString(m["currencyId"]),
		CreatedTime:  rawString(m["createdTime"]),
		MovedTime:    rawString(m["movedTime"]),
		Fields:       m,
	}
	// contactIds — актуальное поле, contactId помечено устаревшим; читаем оба.
	seen := map[int64]bool{}
	for _, id := range append(rawInts(m["contactIds"]), rawInts(m["contactId"])...) {
		if !seen[id] {
			seen[id] = true
			d.ContactIDs = append(d.ContactIDs, id)
		}
	}
	return d, nil
}

// DealQuery — фильтр для ListDeals. Все условия выполняются на стороне портала.
//
// Поля выбираются всегда все (select ["*"] с useOriginalUfNames=Y): с явным select
// портал при этом флаге отдаёт строки пустыми массивами (проверено 2026-10-20),
// поэтому лишние поля отрезает вызывающий.
type DealQuery struct {
	CategoryIDs []int64  // воронки; пусто — любая
	StageIDs    []string // стадии (STATUS_ID); пусто — любые
	IDs         []int64  // конкретные сделки; пусто — любые
	NewestFirst bool     // сортировка по id по убыванию
}

func (q DealQuery) params() map[string]any {
	filter := map[string]any{}
	switch len(q.CategoryIDs) {
	case 0:
	case 1:
		filter["categoryId"] = q.CategoryIDs[0]
	default:
		filter["@categoryId"] = q.CategoryIDs
	}
	switch len(q.StageIDs) {
	case 0:
	case 1:
		filter["stageId"] = q.StageIDs[0]
	default:
		filter["@stageId"] = q.StageIDs
	}
	if len(q.IDs) > 0 {
		filter["@id"] = q.IDs
	}
	order := "ASC"
	if q.NewestFirst {
		order = "DESC"
	}
	return map[string]any{
		"entityTypeId":       EntityTypeDeal,
		"select":             []string{"*"},
		"filter":             filter,
		"order":              map[string]any{"id": order},
		"useOriginalUfNames": "Y",
	}
}

// ListDeals читает до limit сделок по фильтру, начиная с cur (crm.item.list,
// страницы портала по 50). next == nil — сделок больше нет.
// Ответ портала: {"result":{"items":[…]},"next":50,"total":…}.
func (c *Client) ListDeals(ctx context.Context, q DealQuery, cur Cursor, limit int) ([]Deal, *Cursor, error) {
	const method = "crm.item.list"
	rows, next, err := c.page(ctx, method, q.params(), "items", cur, limit)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Deal, 0, len(rows))
	for _, row := range rows {
		d, err := decodeDeal(row)
		if err != nil {
			return nil, nil, unexpected(method, "сделка: %v", err)
		}
		out = append(out, d)
	}
	return out, next, nil
}

// GetDeal возвращает сделку (crm.item.get, useOriginalUfNames=Y).
// Ответ: {"result":{"item":{…}}}; нет сделки — ошибка портала NOT_FOUND (ErrNotFound).
func (c *Client) GetDeal(ctx context.Context, id int64) (Deal, error) {
	const method = "crm.item.get"
	res, err := c.call(ctx, method, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": id, "useOriginalUfNames": "Y",
	})
	if err != nil {
		return Deal{}, err
	}
	m, err := decodeObject(res.Result)
	if err != nil {
		return Deal{}, unexpected(method, "%v", err)
	}
	item, ok := m["item"]
	if !ok || b24.IsEmpty(item) {
		return Deal{}, &Error{Method: method, Kind: KindNotFound, Description: "сделка " + strconv.FormatInt(id, 10) + " не найдена"}
	}
	d, err := decodeDeal(item)
	if err != nil {
		return Deal{}, unexpected(method, "сделка: %v", err)
	}
	return d, nil
}

// Contact — контакт CRM.
type Contact struct {
	ID         int64
	Name       string
	SecondName string
	LastName   string
	Emails     []Multifield
	Phones     []Multifield
}

// Multifield — значение множественного поля (телефон, email).
type Multifield struct {
	ID        int64 // id значения (для замены в crm.contact.update)
	Value     string
	ValueType string // WORK, HOME, MOBILE, …
}

// GetContact возвращает контакт по ID (crm.contact.get).
// Метод в документации помечен как устаревший (рекомендуют crm.item.get),
// но он стабильно отдаёт EMAIL/PHONE в документированном формате
// [{"ID":"…","VALUE_TYPE":"WORK","VALUE":"…","TYPE_ID":"PHONE"}].
func (c *Client) GetContact(ctx context.Context, id int64) (Contact, error) {
	const method = "crm.contact.get"
	res, err := c.call(ctx, method, map[string]any{"id": id})
	if err != nil {
		return Contact{}, err
	}
	return parseContact(method, res.Result)
}

func parseContact(method string, result json.RawMessage) (Contact, error) {
	m, err := decodeObject(result)
	if err != nil {
		return Contact{}, unexpected(method, "%v", err)
	}
	return Contact{
		ID:         rawInt(m["ID"]),
		Name:       rawString(m["NAME"]),
		SecondName: rawString(m["SECOND_NAME"]),
		LastName:   rawString(m["LAST_NAME"]),
		Emails:     parseMultifield(m["EMAIL"]),
		Phones:     parseMultifield(m["PHONE"]),
	}, nil
}

func parseMultifield(raw json.RawMessage) []Multifield {
	var rows []map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &rows) != nil {
		return nil
	}
	var out []Multifield
	for _, row := range rows {
		v := strings.TrimSpace(rawString(row["VALUE"]))
		if v == "" {
			continue
		}
		out = append(out, Multifield{ID: rawInt(row["ID"]), Value: v, ValueType: rawString(row["VALUE_TYPE"])})
	}
	return out
}

// User — сотрудник портала.
type User struct {
	ID         int64
	Name       string
	SecondName string
	LastName   string
	Email      string
}

// GetUser возвращает сотрудника по ID (user.get). Нужно право user или user_brief.
func (c *Client) GetUser(ctx context.Context, id int64) (User, error) {
	const method = "user.get"
	res, err := c.call(ctx, method, map[string]any{"filter": map[string]any{"ID": id}})
	if err != nil {
		return User{}, err
	}
	rows, err := decodeRows(method, res.Result, "")
	if err != nil {
		return User{}, err
	}
	if len(rows) == 0 {
		return User{}, &Error{Method: method, Kind: KindNotFound, Description: "пользователь " + strconv.FormatInt(id, 10) + " не найден"}
	}
	m, err := decodeObject(rows[0])
	if err != nil {
		return User{}, unexpected(method, "%v", err)
	}
	return User{
		ID:         rawInt(m["ID"]),
		Name:       rawString(m["NAME"]),
		SecondName: rawString(m["SECOND_NAME"]),
		LastName:   rawString(m["LAST_NAME"]),
		Email:      rawString(m["EMAIL"]),
	}, nil
}
