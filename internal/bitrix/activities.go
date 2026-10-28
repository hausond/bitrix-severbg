package bitrix

import (
	"context"
	"encoding/json"
	"strings"
)

// StageMove — запись истории стадий сделки (crm.stagehistory.list).
type StageMove struct {
	DealID      int64
	StageID     string
	CreatedTime string // время перехода, со смещением (+03:00)
}

// ListStageHistory обходит переходы сделок воронки categoryID на стадию stageID,
// начиная с since (RFC 3339 со смещением; пусто — с начала), новые сначала.
// Ответ: {"result":{"items":[{"OWNER_ID":"…","STAGE_ID":"…","CREATED_TIME":"…"}]},"next":50}.
func (c *Client) ListStageHistory(ctx context.Context, categoryID int64, stageID, since string, visit func(StageMove) bool) error {
	const method = "crm.stagehistory.list"
	filter := map[string]any{"CATEGORY_ID": categoryID, "STAGE_ID": stageID}
	if since != "" {
		filter[">=CREATED_TIME"] = since
	}
	params := map[string]any{
		"entityTypeId": EntityTypeDeal,
		"filter":       filter,
		"select":       []string{"OWNER_ID", "STAGE_ID", "CREATED_TIME"},
		"order":        map[string]any{"ID": "DESC"},
	}
	return c.listAll(ctx, method, params, "items", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "запись: %v", err)
		}
		return visit(StageMove{DealID: rawInt(m["OWNER_ID"]), StageID: rawString(m["STAGE_ID"]),
			CreatedTime: rawString(m["CREATED_TIME"])}), nil
	})
}

// Типы и направления дел (crm.activity.list).
const (
	ActivityTypeEmail     = 4 // письмо
	ActivityDirectionOut  = 2 // исходящее
	activityOwnerTypeDeal = 2
)

// Activity — дело CRM. Тема и текст письма — ПДн жильцов: не выводить без обезличивания.
type Activity struct {
	ID              int64
	DealID          int64
	Subject         string
	Description     string
	DescriptionType int64 // 1 — текст, 2 — BB-код, 3 — HTML
	Created         string
	AuthorID        int64
	ResponsibleID   int64
}

// ListDealEmails возвращает исходящие письма сделки (crm.activity.list:
// OWNER_TYPE_ID=2, TYPE_ID=4, DIRECTION=2). Ответ — массив в result, страницы по 50.
func (c *Client) ListDealEmails(ctx context.Context, dealID int64) ([]Activity, error) {
	const method = "crm.activity.list"
	params := map[string]any{
		"filter": map[string]any{
			"OWNER_TYPE_ID": activityOwnerTypeDeal, "OWNER_ID": dealID,
			"TYPE_ID": ActivityTypeEmail, "DIRECTION": ActivityDirectionOut,
		},
		"select": []string{"ID", "OWNER_ID", "SUBJECT", "DESCRIPTION", "DESCRIPTION_TYPE", "CREATED", "AUTHOR_ID", "RESPONSIBLE_ID"},
		"order":  map[string]any{"ID": "ASC"},
	}
	var out []Activity
	err := c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "дело: %v", err)
		}
		out = append(out, Activity{
			ID: rawInt(m["ID"]), DealID: rawInt(m["OWNER_ID"]), Subject: rawString(m["SUBJECT"]),
			Description: rawString(m["DESCRIPTION"]), DescriptionType: rawInt(m["DESCRIPTION_TYPE"]),
			Created: rawString(m["CREATED"]), AuthorID: rawInt(m["AUTHOR_ID"]), ResponsibleID: rawInt(m["RESPONSIBLE_ID"]),
		})
		return true, nil
	})
	return out, err
}

// OutgoingEmail — исходящее письмо воронки: сделка и адрес отправителя (без темы и текста).
type OutgoingEmail struct {
	ID     int64
	DealID int64
	From   string // адрес отправителя в нижнем регистре; пусто — не удалось определить
	// FromRaw — отправитель как записан (MESSAGE_FROM или EMAIL_META.from: «Имя <адрес>»).
	FromRaw string
	// SettingsKeys — ключи SETTINGS (без значений): для диагностики формата.
	SettingsKeys []string
}

// ListOutgoingEmails обходит исходящие письма сделок (crm.activity.list:
// OWNER_TYPE_ID=2, TYPE_ID=4, DIRECTION=2), новые сначала, не более limit штук (0 — все).
// Читает только SETTINGS (адрес отправителя) — тема и текст писем не запрашиваются.
func (c *Client) ListOutgoingEmails(ctx context.Context, limit int, visit func(OutgoingEmail)) error {
	const method = "crm.activity.list"
	params := map[string]any{
		"filter": map[string]any{
			"OWNER_TYPE_ID": activityOwnerTypeDeal, "TYPE_ID": ActivityTypeEmail, "DIRECTION": ActivityDirectionOut,
		},
		"select": []string{"ID", "OWNER_ID", "SETTINGS"},
		"order":  map[string]any{"ID": "DESC"},
	}
	n := 0
	return c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "дело: %v", err)
		}
		mail := OutgoingEmail{ID: rawInt(m["ID"]), DealID: rawInt(m["OWNER_ID"])}
		if settings, err := decodeObject(m["SETTINGS"]); err == nil {
			for k := range settings {
				mail.SettingsKeys = append(mail.SettingsKeys, k)
			}
			mail.From = senderAddress(settings)
			mail.FromRaw = senderRaw(settings)
		}
		visit(mail)
		n++
		return limit <= 0 || n < limit, nil
	})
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

// GetActivity возвращает дело целиком (crm.activity.get) — поля как есть. Тема,
// текст, получатели и часть SETTINGS — ПДн: выводить только обезличенно.
func (c *Client) GetActivity(ctx context.Context, id int64) (map[string]json.RawMessage, error) {
	const method = "crm.activity.get"
	res, err := c.call(ctx, method, map[string]any{"id": id})
	if err != nil {
		return nil, err
	}
	m, err := decodeObject(res.Result)
	if err != nil {
		return nil, unexpected(method, "%v", err)
	}
	return m, nil
}

// SenderFormat — MESSAGE_FROM («Имя <адрес>»), который чаще всего стоит в
// исходящих письмах сотрудников с адреса addr (среди последних limit писем), и
// сколько таких писем. Пусто — писем с этого адреса нет.
func (c *Client) SenderFormat(ctx context.Context, addr string, limit int) (string, int, error) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	counts := map[string]int{}
	err := c.ListOutgoingEmails(ctx, limit, func(m OutgoingEmail) {
		if m.From == addr && parseMailbox(m.FromRaw) == addr {
			counts[m.FromRaw]++
		}
	})
	if err != nil {
		return "", 0, err
	}
	best, n := "", 0
	for raw, k := range counts {
		if k > n || (k == n && raw < best) {
			best, n = raw, k
		}
	}
	return best, n, nil
}

// DealActivity — дело сделки для проверки результата: тип, направление, тема,
// отправитель и получатели. Тема и текст — ПДн (в письме о доступе — пароль):
// не выводить без обезличивания.
type DealActivity struct {
	ID          int64
	TypeID      int64
	ProviderID  string
	Direction   int64
	Completed   bool
	Subject     string
	Description string
	From        string   // адрес отправителя (письма)
	FromRaw     string   // отправитель как записан (MESSAGE_FROM или EMAIL_META.from)
	MetaFrom    string   // EMAIL_META.from — заголовок From отправленного письма
	To          []string // адреса получателей (COMMUNICATIONS)
	Created     string
}

// ListDealActivities возвращает все дела сделки (crm.activity.list, OWNER_TYPE_ID=2).
func (c *Client) ListDealActivities(ctx context.Context, dealID int64) ([]DealActivity, error) {
	const method = "crm.activity.list"
	params := map[string]any{
		"filter": map[string]any{"OWNER_TYPE_ID": activityOwnerTypeDeal, "OWNER_ID": dealID},
		"select": []string{"ID", "TYPE_ID", "PROVIDER_ID", "DIRECTION", "COMPLETED", "SUBJECT", "DESCRIPTION",
			"SETTINGS", "COMMUNICATIONS", "CREATED"},
		"order": map[string]any{"ID": "ASC"},
	}
	var out []DealActivity
	err := c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "дело: %v", err)
		}
		a := DealActivity{ID: rawInt(m["ID"]), TypeID: rawInt(m["TYPE_ID"]), ProviderID: rawString(m["PROVIDER_ID"]),
			Direction: rawInt(m["DIRECTION"]), Completed: rawString(m["COMPLETED"]) == "Y",
			Subject: rawString(m["SUBJECT"]), Description: rawString(m["DESCRIPTION"]), Created: rawString(m["CREATED"])}
		if settings, err := decodeObject(m["SETTINGS"]); err == nil {
			a.From = senderAddress(settings)
			a.FromRaw = senderRaw(settings)
			if meta, err := decodeObject(settings["EMAIL_META"]); err == nil {
				a.MetaFrom = strings.TrimSpace(rawString(meta["from"]))
			}
		}
		var comms []map[string]json.RawMessage
		if json.Unmarshal(m["COMMUNICATIONS"], &comms) == nil {
			for _, cm := range comms {
				if v := strings.TrimSpace(rawString(cm["VALUE"])); v != "" {
					a.To = append(a.To, strings.ToLower(v))
				}
			}
		}
		out = append(out, a)
		return true, nil
	})
	return out, err
}

// ActivityCommunications — получатели дела (COMMUNICATIONS через crm.activity.list
// по ID: crm.activity.get их не отдаёт). Значения — ПДн: выводить только TYPE и ENTITY_TYPE_ID.
func (c *Client) ActivityCommunications(ctx context.Context, id int64) ([]map[string]json.RawMessage, error) {
	const method = "crm.activity.list"
	res, err := c.call(ctx, method, map[string]any{
		"filter": map[string]any{"ID": id},
		"select": []string{"ID", "COMMUNICATIONS"},
	})
	if err != nil {
		return nil, err
	}
	rows, err := decodeRows(method, res.Result, "")
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	m, err := decodeObject(rows[0])
	if err != nil {
		return nil, unexpected(method, "%v", err)
	}
	var comms []map[string]json.RawMessage
	_ = json.Unmarshal(m["COMMUNICATIONS"], &comms)
	return comms, nil
}

// ActivityDirectionIn — входящее письмо.
const ActivityDirectionIn = 1

// IncomingEmail — входящее письмо (без темы, текста и адресов, кроме ящиков УК в To).
type IncomingEmail struct {
	ID          int64
	OwnerTypeID int64 // 2 — сделка, 3 — контакт
	OwnerID     int64
	Created     string
	// Files — число вложений по полям, которые вернул портал (FILES, STORAGE_ELEMENT_IDS, WEBDAV_ELEMENTS).
	Files map[string]int
	// To — адреса получателей из EMAIL_META.to (для поиска по ящику УК; не выводить, кроме ящиков УК).
	To string
}

// ListIncomingEmails — входящие письма (TYPE_ID=4, DIRECTION=1) по фильтру filter
// (например OWNER_TYPE_ID/OWNER_ID или >=CREATED), новые сначала, не более limit.
func (c *Client) ListIncomingEmails(ctx context.Context, filter map[string]any, limit int) ([]IncomingEmail, error) {
	const method = "crm.activity.list"
	f := map[string]any{"TYPE_ID": ActivityTypeEmail, "DIRECTION": ActivityDirectionIn}
	for k, v := range filter {
		f[k] = v
	}
	params := map[string]any{
		"filter": f,
		"select": []string{"ID", "OWNER_TYPE_ID", "OWNER_ID", "CREATED", "SETTINGS", "FILES", "STORAGE_ELEMENT_IDS", "WEBDAV_ELEMENTS"},
		"order":  map[string]any{"ID": "DESC"},
	}
	var out []IncomingEmail
	err := c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "дело: %v", err)
		}
		e := IncomingEmail{ID: rawInt(m["ID"]), OwnerTypeID: rawInt(m["OWNER_TYPE_ID"]), OwnerID: rawInt(m["OWNER_ID"]),
			Created: rawString(m["CREATED"]), Files: map[string]int{}}
		for _, k := range []string{"FILES", "STORAGE_ELEMENT_IDS", "WEBDAV_ELEMENTS"} {
			var list []json.RawMessage
			if json.Unmarshal(m[k], &list) == nil {
				e.Files[k] = len(list)
			} else if _, ok := m[k]; !ok {
				e.Files[k] = -1 // поле не вернулось
			}
		}
		if s, err := decodeObject(m["SETTINGS"]); err == nil {
			if meta, err := decodeObject(s["EMAIL_META"]); err == nil {
				e.To = strings.ToLower(rawString(meta["to"]))
			}
		}
		out = append(out, e)
		return limit <= 0 || len(out) < limit, nil
	})
	return out, err
}

// RecipientDomains обходит исходящие письма сделок (crm.activity.list: OWNER_TYPE_ID=2,
// TYPE_ID=4, DIRECTION=2), созданные не раньше since (RFC 3339 со смещением), и
// передаёт visit сделку и домены получателей (COMMUNICATIONS) — без адресов.
func (c *Client) RecipientDomains(ctx context.Context, since string, visit func(dealID int64, domains []string)) error {
	const method = "crm.activity.list"
	params := map[string]any{
		"filter": map[string]any{
			"OWNER_TYPE_ID": activityOwnerTypeDeal, "TYPE_ID": ActivityTypeEmail, "DIRECTION": ActivityDirectionOut,
			">=CREATED": since,
		},
		"select": []string{"ID", "OWNER_ID", "COMMUNICATIONS"},
		"order":  map[string]any{"ID": "DESC"},
	}
	return c.listAll(ctx, method, params, "", func(row json.RawMessage) (bool, error) {
		m, err := decodeObject(row)
		if err != nil {
			return false, unexpected(method, "дело: %v", err)
		}
		var comms []map[string]json.RawMessage
		_ = json.Unmarshal(m["COMMUNICATIONS"], &comms)
		var domains []string
		for _, cm := range comms {
			if _, d, ok := strings.Cut(strings.ToLower(strings.TrimSpace(rawString(cm["VALUE"]))), "@"); ok {
				domains = append(domains, d)
			}
		}
		visit(rawInt(m["OWNER_ID"]), domains)
		return true, nil
	})
}
