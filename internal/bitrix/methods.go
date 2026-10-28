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

// Label — человеческое название поля: подпись формы, подпись списка или title,
// но не сам код поля (у UF-полей title бывает равен UF_CRM_…).
func (f FieldMeta) Label() string {
	isUF := f.IsUserField()
	for _, s := range []string{f.FormLabel, f.ListLabel, f.Title} {
		s = strings.TrimSpace(s)
		if s == "" || s == f.Code || (isUF && s == f.UpperName) {
			continue
		}
		return s
	}
	return f.Code
}

// IsUserField — пользовательское поле (UF_CRM_*).
func (f FieldMeta) IsUserField() bool {
	return strings.HasPrefix(strings.ToUpper(f.UpperName), "UF_") ||
		strings.HasPrefix(strings.ToUpper(f.Code), "UF_") ||
		strings.HasPrefix(f.Code, "ufCrm")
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

// Deal — сделка из crm.item.list. Основные поля разобраны, все поля целиком
// лежат в Fields (ключ — код поля из DealFields).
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
	Raw        json.RawMessage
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
		Raw:          raw,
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
type DealQuery struct {
	CategoryID  *int64   // воронка; nil — любая
	StageIDs    []string // стадии (STATUS_ID); пусто — любые
	IDs         []int64  // конкретные сделки; пусто — любые
	Select      []string // поля; пусто — ["*"] (все, включая UF)
	NewestFirst bool     // сортировка по id по убыванию
}

func (q DealQuery) params() map[string]any {
	filter := map[string]any{}
	if q.CategoryID != nil {
		filter["categoryId"] = *q.CategoryID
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
	sel := q.Select
	if len(sel) == 0 {
		sel = []string{"*"}
	}
	order := "ASC"
	if q.NewestFirst {
		order = "DESC"
	}
	p := map[string]any{
		"entityTypeId": EntityTypeDeal,
		"select":       sel,
		"filter":       filter,
		"order":        map[string]any{"id": order},
	}
	// Особенность портала (проверено 2026-10-20): с useOriginalUfNames=Y явный
	// select (["id","title"] и даже ["ID","TITLE"]) игнорируется, и каждая строка
	// приходит пустым массивом []. С select ["*"] флаг работает и UF-поля
	// называются UF_CRM_*. Поэтому флаг передаём только при выборке всех полей.
	if len(sel) == 1 && sel[0] == "*" {
		p["useOriginalUfNames"] = "Y"
	}
	return p
}

// ListDeals обходит сделки по фильтру (crm.item.list, страницы по 50).
// visit возвращает false, чтобы остановиться без запроса следующих страниц.
// Ответ: {"result":{"items":[…]},"next":50,"total":…}.
func (c *Client) ListDeals(ctx context.Context, q DealQuery, visit func(Deal) bool) error {
	const method = "crm.item.list"
	return c.listAll(ctx, method, q.params(), "items", func(row json.RawMessage) (bool, error) {
		d, err := decodeDeal(row)
		if err != nil {
			return false, unexpected(method, "сделка: %v", err)
		}
		return visit(d), nil
	})
}

// CountDeals возвращает число сделок по фильтру — по полю total первой страницы.
func (c *Client) CountDeals(ctx context.Context, q DealQuery) (int, error) {
	const method = "crm.item.list"
	q.Select = []string{"id"}
	p := q.params()
	p["start"] = 0
	res, err := c.call(ctx, method, p)
	if err != nil {
		return 0, err
	}
	if res.Total != nil {
		return *res.Total, nil
	}
	rows, err := decodeRows(method, res.Result, "items")
	if err != nil {
		return 0, err
	}
	return len(rows), nil
}

// Contact — контакт CRM.
type Contact struct {
	ID         int64
	Name       string
	SecondName string
	LastName   string
	Emails     []Multifield
	Phones     []Multifield
	Raw        json.RawMessage
}

// Multifield — значение множественного поля (телефон, email).
type Multifield struct {
	ID        int64 // id значения (для замены в crm.contact.update)
	Value     string
	ValueType string // WORK, HOME, MOBILE, …
}

// FullName — «Фамилия Имя Отчество» без пустых частей.
func (c Contact) FullName() string {
	return joinNonEmpty(c.LastName, c.Name, c.SecondName)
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
		Raw:        result,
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

// FullName — «Фамилия Имя» без пустых частей.
func (u User) FullName() string {
	return joinNonEmpty(u.LastName, u.Name)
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

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}
