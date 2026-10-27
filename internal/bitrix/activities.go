package bitrix

import (
	"context"
	"encoding/json"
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
