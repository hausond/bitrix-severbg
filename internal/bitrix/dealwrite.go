package bitrix

import (
	"context"
	"errors"
	"strings"
	"time"
)

// DealWriter — запись рабочего цикла в сделки (шаг 8): стадия, письмо жильцу,
// комментарий и дело. Только в сделки из реестра тестовых объектов, письмо —
// только тестовому контакту из реестра. Проверка дважды: здесь (до запроса) и в
// HTTP-транспорте (метка writeGrant ↔ тело запроса ↔ реестр). Повторов нет:
// сеть, 5xx и непонятный ответ — ErrOutcomeUnknown.
type DealWriter struct {
	c   *Client
	reg *TestRegistry
}

// DealWriter включает запись в тестовые сделки реестра reg.
func (c *Client) DealWriter(reg *TestRegistry) *DealWriter {
	c.guard.registry.Store(reg)
	return &DealWriter{c: c, reg: reg}
}

func dealGrant(method string, dealID int64) writeGrant {
	return writeGrant{method: method, kind: TestKindDeal, id: dealID}
}

// MoveStage переводит сделку на стадию (crm.item.update, только stageId).
func (w *DealWriter) MoveStage(ctx context.Context, dealID int64, stageID string) error {
	if strings.TrimSpace(stageID) == "" {
		return errors.New("стадия не задана")
	}
	g := dealGrant("crm.item.update", dealID)
	g.stageOnly = true
	_, err := w.c.writeOnce(ctx, w.reg, g, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": dealID, "fields": map[string]any{"stageId": stageID},
	})
	return err
}

// AddTimelineComment пишет комментарий в таймлайн сделки (crm.timeline.comment.add)
// и возвращает его id.
func (w *DealWriter) AddTimelineComment(ctx context.Context, dealID int64, text string) (int64, error) {
	const method = "crm.timeline.comment.add"
	raw, err := w.c.writeOnce(ctx, w.reg, dealGrant(method, dealID), map[string]any{
		"fields": map[string]any{"ENTITY_ID": dealID, "ENTITY_TYPE": "deal", "COMMENT": text},
	})
	if err != nil {
		return 0, err
	}
	return resultID(method, raw)
}

// TodoSpec — дело в сделке (crm.activity.todo.add).
type TodoSpec struct {
	DealID        int64
	ResponsibleID int64 // 0 — владелец вебхука
	Title         string
	Description   string
	Deadline      time.Time
}

// CreateTodo ставит дело в сделке и возвращает его id (result.id).
func (w *DealWriter) CreateTodo(ctx context.Context, t TodoSpec) (int64, error) {
	const method = "crm.activity.todo.add"
	params := map[string]any{
		"ownerTypeId": EntityTypeDeal, "ownerId": t.DealID, "deadline": t.Deadline.Format(time.RFC3339),
		"title": t.Title, "description": t.Description,
	}
	if t.ResponsibleID > 0 {
		params["responsibleId"] = t.ResponsibleID
	}
	raw, err := w.c.writeOnce(ctx, w.reg, dealGrant(method, t.DealID), params)
	if err != nil {
		return 0, err
	}
	m, err := decodeObject(raw)
	if err != nil {
		return 0, unexpected(method, "%v", err)
	}
	return resultID(method, m["id"])
}

// EmailSpec — исходящее письмо жильцу из сделки. To, Subject и HTML — ПДн и
// пароль: не логировать.
type EmailSpec struct {
	DealID        int64
	ContactID     int64 // получатель — контакт сделки (тестовый)
	ResponsibleID int64
	To            string
	// From — отправитель в формате писем сотрудников: «Имя <адрес>».
	From    string
	Subject string
	HTML    string
}

// SendEmail отправляет письмо (crm.activity.add: TYPE_ID=4, DIRECTION=2,
// COMPLETED=Y — портал отправляет его сразу) и возвращает id дела-письма.
// Копия отправителю не отправляется (SETTINGS.DISABLE_SENDING_MESSAGE_COPY=Y).
func (w *DealWriter) SendEmail(ctx context.Context, m EmailSpec) (int64, error) {
	const method = "crm.activity.add"
	if strings.TrimSpace(m.From) == "" || strings.TrimSpace(m.To) == "" || m.ContactID <= 0 || m.ResponsibleID <= 0 {
		return 0, errors.New("письмо: нужны отправитель, адрес, контакт и ответственный")
	}
	g := dealGrant(method, m.DealID)
	g.contact = m.ContactID
	raw, err := w.c.writeOnce(ctx, w.reg, g, map[string]any{"fields": map[string]any{
		"OWNER_TYPE_ID": EntityTypeDeal, "OWNER_ID": m.DealID,
		"TYPE_ID": ActivityTypeEmail, "DIRECTION": ActivityDirectionOut, "COMPLETED": "Y",
		"SUBJECT": m.Subject, "DESCRIPTION": m.HTML, "DESCRIPTION_TYPE": ContentTypeHTML,
		"RESPONSIBLE_ID": m.ResponsibleID,
		"COMMUNICATIONS": []map[string]any{{"VALUE": m.To, "ENTITY_ID": m.ContactID, "ENTITY_TYPE_ID": entityTypeContact}},
		"SETTINGS":       map[string]any{"MESSAGE_FROM": m.From, "DISABLE_SENDING_MESSAGE_COPY": "Y"},
	}})
	if err != nil {
		return 0, err
	}
	return resultID(method, raw)
}

// ContentTypeHTML — DESCRIPTION_TYPE «HTML» (crm.enum.contenttype: 1 — текст, 2 — BB-код, 3 — HTML).
const ContentTypeHTML = 3

func resultID(method string, raw []byte) (int64, error) {
	id := rawInt(raw)
	if id <= 0 {
		return 0, unexpected(method, "нет id созданного объекта")
	}
	return id, nil
}
