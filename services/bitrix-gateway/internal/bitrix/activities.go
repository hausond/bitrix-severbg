package bitrix

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// StageMove — запись истории стадий сделки (crm.stagehistory.list).
type StageMove struct {
	DealID      int64
	StageID     string
	CreatedTime string // время перехода, со смещением (+03:00)
}

// StageHistoryQuery — фильтр истории стадий.
type StageHistoryQuery struct {
	CategoryID int64
	StageID    string
	Since      string // RFC 3339 со смещением; пусто — с начала
}

// ListStageHistory читает до limit переходов сделок воронки на стадию, начиная с
// cur, новые сначала. next == nil — переходов больше нет.
// Ответ: {"result":{"items":[{"OWNER_ID":"…","STAGE_ID":"…","CREATED_TIME":"…"}]},"next":50}.
func (c *Client) ListStageHistory(ctx context.Context, q StageHistoryQuery, cur Cursor, limit int) ([]StageMove, *Cursor, error) {
	const method = "crm.stagehistory.list"
	filter := map[string]any{"CATEGORY_ID": q.CategoryID, "STAGE_ID": q.StageID}
	if q.Since != "" {
		filter[">=CREATED_TIME"] = q.Since
	}
	params := map[string]any{
		"entityTypeId": EntityTypeDeal,
		"filter":       filter,
		"select":       []string{"OWNER_ID", "STAGE_ID", "CREATED_TIME"},
		"order":        map[string]any{"ID": "DESC"},
	}
	rows, next, err := c.page(ctx, method, params, "items", cur, limit)
	if err != nil {
		return nil, nil, err
	}
	out := make([]StageMove, 0, len(rows))
	for _, row := range rows {
		m, err := decodeObject(row)
		if err != nil {
			return nil, nil, unexpected(method, "запись: %v", err)
		}
		out = append(out, StageMove{DealID: rawInt(m["OWNER_ID"]), StageID: rawString(m["STAGE_ID"]),
			CreatedTime: rawString(m["CREATED_TIME"])})
	}
	return out, next, nil
}

// Типы и направления дел (crm.activity.list).
const (
	ActivityTypeEmail     = 4 // письмо
	ActivityDirectionIn   = 1 // входящее
	ActivityDirectionOut  = 2 // исходящее
	activityOwnerTypeDeal = 2
)

// Activity — дело CRM. Тема, текст, отправитель и получатели — ПДн жильцов
// (в письме о доступе — пароль): не выводить без обезличивания.
type Activity struct {
	ID              int64
	OwnerTypeID     int64
	OwnerID         int64
	TypeID          int64
	ProviderID      string
	Direction       int64 // 1 — входящее, 2 — исходящее, 0 — нет
	Completed       bool
	Subject         string
	Description     string
	DescriptionType int64    // 1 — текст, 2 — BB-код, 3 — HTML
	From            string   // адрес отправителя письма в нижнем регистре
	FromRaw         string   // отправитель как записан (MESSAGE_FROM или EMAIL_META.from)
	To              []string // адреса получателей (COMMUNICATIONS) в нижнем регистре
	AuthorID        int64
	ResponsibleID   int64
	Created         string // со смещением (+03:00)
}

// ActivityQuery — фильтр дел сделки. Нули — без условия.
type ActivityQuery struct {
	DealID    int64
	TypeID    int64
	Direction int64
}

var activitySelect = []string{"ID", "OWNER_TYPE_ID", "OWNER_ID", "TYPE_ID", "PROVIDER_ID", "DIRECTION", "COMPLETED",
	"SUBJECT", "DESCRIPTION", "DESCRIPTION_TYPE", "SETTINGS", "COMMUNICATIONS", "CREATED", "AUTHOR_ID", "RESPONSIBLE_ID"}

// ListDealActivities читает до limit дел сделки, начиная с cur, в порядке ID
// (crm.activity.list, OWNER_TYPE_ID=2). Ответ — массив в result, страницы по 50.
func (c *Client) ListDealActivities(ctx context.Context, q ActivityQuery, cur Cursor, limit int) ([]Activity, *Cursor, error) {
	const method = "crm.activity.list"
	filter := map[string]any{"OWNER_TYPE_ID": activityOwnerTypeDeal, "OWNER_ID": q.DealID}
	if q.TypeID > 0 {
		filter["TYPE_ID"] = q.TypeID
	}
	if q.Direction > 0 {
		filter["DIRECTION"] = q.Direction
	}
	params := map[string]any{"filter": filter, "select": activitySelect, "order": map[string]any{"ID": "ASC"}}
	rows, next, err := c.page(ctx, method, params, "", cur, limit)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Activity, 0, len(rows))
	for _, row := range rows {
		m, err := decodeObject(row)
		if err != nil {
			return nil, nil, unexpected(method, "дело: %v", err)
		}
		out = append(out, parseActivity(m))
	}
	return out, next, nil
}

// GetActivity возвращает дело (crm.activity.get). Получателей (COMMUNICATIONS)
// этот метод не отдаёт — To пусто.
func (c *Client) GetActivity(ctx context.Context, id int64) (Activity, error) {
	const method = "crm.activity.get"
	res, err := c.call(ctx, method, map[string]any{"id": id})
	if err != nil {
		return Activity{}, err
	}
	m, err := decodeObject(res.Result)
	if err != nil {
		return Activity{}, unexpected(method, "%v", err)
	}
	a := parseActivity(m)
	if a.ID == 0 {
		return Activity{}, &Error{Method: method, Kind: KindNotFound, Description: "дело " + strconv.FormatInt(id, 10) + " не найдено"}
	}
	return a, nil
}

func parseActivity(m map[string]json.RawMessage) Activity {
	a := Activity{
		ID: rawInt(m["ID"]), OwnerTypeID: rawInt(m["OWNER_TYPE_ID"]), OwnerID: rawInt(m["OWNER_ID"]),
		TypeID: rawInt(m["TYPE_ID"]), ProviderID: rawString(m["PROVIDER_ID"]), Direction: rawInt(m["DIRECTION"]),
		Completed: rawString(m["COMPLETED"]) == "Y", Subject: rawString(m["SUBJECT"]),
		Description: rawString(m["DESCRIPTION"]), DescriptionType: rawInt(m["DESCRIPTION_TYPE"]),
		AuthorID: rawInt(m["AUTHOR_ID"]), ResponsibleID: rawInt(m["RESPONSIBLE_ID"]), Created: rawString(m["CREATED"]),
	}
	if settings, err := decodeObject(m["SETTINGS"]); err == nil {
		a.From = senderAddress(settings)
		a.FromRaw = senderRaw(settings)
	}
	var comms []map[string]json.RawMessage
	if json.Unmarshal(m["COMMUNICATIONS"], &comms) == nil {
		for _, cm := range comms {
			if v := strings.TrimSpace(rawString(cm["VALUE"])); v != "" {
				a.To = append(a.To, strings.ToLower(v))
			}
		}
	}
	return a
}

// senderAddress достаёт адрес отправителя из SETTINGS письма: MESSAGE_FROM
// («Имя <адрес>» или адрес), иначе EMAIL_META.from.
func senderAddress(settings map[string]json.RawMessage) string {
	if a := parseMailbox(rawString(settings["MESSAGE_FROM"])); a != "" {
		return a
	}
	if meta, err := decodeObject(settings["EMAIL_META"]); err == nil {
		return parseMailbox(rawString(meta["from"]))
	}
	return ""
}

// senderRaw — отправитель как записан в SETTINGS: MESSAGE_FROM, иначе EMAIL_META.from.
func senderRaw(settings map[string]json.RawMessage) string {
	if s := strings.TrimSpace(rawString(settings["MESSAGE_FROM"])); s != "" {
		return s
	}
	if meta, err := decodeObject(settings["EMAIL_META"]); err == nil {
		return strings.TrimSpace(rawString(meta["from"]))
	}
	return ""
}

// parseMailbox возвращает адрес из «Имя <addr@host>» или «addr@host» в нижнем регистре.
func parseMailbox(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j > 0 {
			s = s[i+1 : i+j]
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.Count(s, "@") != 1 || strings.ContainsAny(s, " \t,;") {
		return ""
	}
	return s
}

// ProductRow — товарная позиция сделки (crm.deal.productrows.get). Price — текст
// числа как его отдал портал (без перевода в float: деньги считаются точно).
type ProductRow struct {
	ProductName string
	Price       string
	Quantity    float64
}

// ListProductRows возвращает товарные позиции сделки (crm.deal.productrows.get).
// Ответ: {"result":[{"PRODUCT_NAME":"…","PRICE":1500,"QUANTITY":1,…}]}.
func (c *Client) ListProductRows(ctx context.Context, dealID int64) ([]ProductRow, error) {
	const method = "crm.deal.productrows.get"
	res, err := c.call(ctx, method, map[string]any{"id": dealID})
	if err != nil {
		return nil, err
	}
	rows, err := decodeRows(method, res.Result, "")
	if err != nil {
		return nil, err
	}
	out := make([]ProductRow, 0, len(rows))
	for _, row := range rows {
		m, err := decodeObject(row)
		if err != nil {
			return nil, unexpected(method, "позиция: %v", err)
		}
		out = append(out, ProductRow{
			ProductName: rawString(m["PRODUCT_NAME"]),
			Price:       strings.TrimSpace(rawString(m["PRICE"])),
			Quantity:    rawFloat(m["QUANTITY"]),
		})
	}
	return out, nil
}

// CurrentUser возвращает владельца вебхука (user.current).
func (c *Client) CurrentUser(ctx context.Context) (User, error) {
	const method = "user.current"
	res, err := c.call(ctx, method, nil)
	if err != nil {
		return User{}, err
	}
	m, err := decodeObject(res.Result)
	if err != nil {
		return User{}, unexpected(method, "%v", err)
	}
	return User{ID: rawInt(m["ID"]), Name: rawString(m["NAME"]), SecondName: rawString(m["SECOND_NAME"]),
		LastName: rawString(m["LAST_NAME"]), Email: rawString(m["EMAIL"])}, nil
}
