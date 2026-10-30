package bitrix

import (
	"encoding/json"
	"strconv"
	"strings"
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

// DealQuery — фильтр для ListDeals. Все условия выполняются на стороне портала.
type DealQuery struct {
	CategoryID  *int64   // воронка; nil — любая
	StageIDs    []string // стадии (STATUS_ID); пусто — любые
	IDs         []int64  // конкретные сделки; пусто — любые
	Select      []string // поля; пусто — ["*"] (все, включая UF)
	NewestFirst bool     // сортировка по id по убыванию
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

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}
