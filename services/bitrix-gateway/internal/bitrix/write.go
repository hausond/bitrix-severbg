package bitrix

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Запись в портал. Обычный Client.call изменяющие методы не принимает;
// единственная дверь — Client.writeOnce, который помечает контекст запроса
// (writeGrant), а guardTransport сверяет с меткой метод и тело запроса.
// Политику вызывающего и реестр тестовых объектов проверяет вызывающий
// (httpapi через domain и store) до вызова этих методов.

// writeMethods — изменяющие методы, доступные только через writeOnce.
var writeMethods = map[string]struct{}{
	"crm.item.update":          {}, // стадия сделки; поля тестовой сделки
	"crm.timeline.comment.add": {},
	"crm.activity.add":         {}, // письмо
	"crm.activity.todo.add":    {},
	"crm.activity.update":      {}, // закрытие дела (только COMPLETED)
	"crm.contact.add":          {}, // тестовые объекты
	"crm.contact.update":       {}, // только EMAIL тестового контакта
	"crm.contact.delete":       {},
	"crm.item.add":             {},
	"crm.item.delete":          {},
}

// ErrOutcomeUnknown — исход записи неизвестен (сеть, таймаут, 5xx после отправки):
// повторять вслепую нельзя, сначала проверить состояние портала.
var ErrOutcomeUnknown = errors.New("исход записи неизвестен: повторять вслепую нельзя")

// entityTypeContact — ENTITY_TYPE_ID контакта в COMMUNICATIONS письма.
const entityTypeContact = 3

// Виды объектов в метке записи.
const (
	grantDeal     = "deal"
	grantContact  = "contact"
	grantActivity = "activity"
)

// writeGrant — метка контекста: что именно разрешено записать.
type writeGrant struct {
	method string
	kind   string // grantDeal | grantContact | grantActivity; для *.add контакта и сделки — пусто
	id     int64
	// stageOnly — crm.item.update меняет только stageId.
	stageOnly bool
	// contact — получатель письма (crm.activity.add).
	contact int64
	// category — воронка новой сделки (crm.item.add).
	category int64
}

type writeKey struct{}

// roundTripWrite — второй рубеж защиты записи: метод из списка записи, метка
// совпадает с методом, тело запроса совпадает с меткой.
func (t *guardTransport) roundTripWrite(req *http.Request, g writeGrant) (*http.Response, error) {
	path := strings.TrimSuffix(req.URL.Path, "/")
	method := normalizeMethod(path[strings.LastIndex(path, "/")+1:])
	deny := func(why string) (*http.Response, error) {
		return nil, fmt.Errorf("%w: запись %s: %s", ErrMethodNotAllowed, method, why)
	}
	if _, ok := writeMethods[method]; !ok || method != strings.ToLower(g.method) {
		return deny("метод не разрешён")
	}
	if req.Method != http.MethodPost {
		return deny("только POST")
	}
	body, err := readBody(req)
	if err != nil {
		return nil, err
	}
	var p map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		return deny("тело запроса не разобрано")
	}
	if why := checkWriteBody(method, g, p); why != "" {
		return deny(why)
	}
	return t.next.RoundTrip(req)
}

// checkWriteBody сверяет тело записи с меткой; "" — совпадает.
func checkWriteBody(method string, g writeGrant, body map[string]any) string {
	fields, _ := body["fields"].(map[string]any)
	ownDeal := g.kind == grantDeal && g.id > 0
	switch method {
	case "crm.contact.add":
		return ""
	case "crm.contact.delete":
		return sameID(body, g, grantContact)
	case "crm.contact.update":
		if why := sameID(body, g, grantContact); why != "" {
			return why
		}
		return checkEmailField(fields)
	case "crm.timeline.comment.add":
		if !ownDeal || !strings.EqualFold(fmt.Sprint(fields["ENTITY_TYPE"]), "deal") || num(fields["ENTITY_ID"]) != g.id {
			return "комментарий — только в сделку из метки"
		}
		return ""
	case "crm.activity.todo.add":
		if !ownDeal || num(body["ownerTypeId"]) != EntityTypeDeal || num(body["ownerId"]) != g.id {
			return "дело — только в сделку из метки"
		}
		return ""
	case "crm.activity.update":
		if why := sameID(body, g, grantActivity); why != "" {
			return why
		}
		if len(fields) != 1 || fields["COMPLETED"] != "Y" {
			return "у дела разрешено менять только COMPLETED=Y"
		}
		return ""
	case "crm.activity.add":
		if !ownDeal {
			return "письмо — только в сделку из метки"
		}
		return checkEmailBody(g, fields)
	}
	return checkItemBody(method, g, body, fields)
}

// checkItemBody — crm.item.add/update/delete: только сделки, новая сделка — в
// воронке из метки, изменение — объекта из метки (стадия — только stageId).
func checkItemBody(method string, g writeGrant, body, fields map[string]any) string {
	if num(body["entityTypeId"]) != EntityTypeDeal {
		return "разрешены только сделки (entityTypeId=2)"
	}
	if method == "crm.item.add" {
		if _, ok := fields["categoryId"]; !ok || g.category < 0 || num(fields["categoryId"]) != g.category {
			return "новая сделка — только в воронке из метки"
		}
		return ""
	}
	if why := sameID(body, g, grantDeal); why != "" {
		return why
	}
	if method == "crm.item.update" && g.stageOnly {
		if _, ok := fields["stageId"]; !ok || len(fields) != 1 {
			return "разрешено менять только стадию (stageId)"
		}
	}
	if method == "crm.item.update" && !g.stageOnly {
		if _, ok := fields["categoryId"]; ok {
			return "воронку сделки менять нельзя"
		}
	}
	return ""
}

func sameID(body map[string]any, g writeGrant, kind string) string {
	if g.kind != kind || g.id <= 0 || num(body["id"]) != g.id {
		return "id не совпадает с меткой"
	}
	return ""
}

// checkEmailBody — письмо: исходящее (TYPE_ID=4, DIRECTION=2) в сделке из метки,
// один получатель — контакт из метки, отправитель задан, копия отправителю выключена.
func checkEmailBody(g writeGrant, f map[string]any) string {
	switch {
	case num(f["OWNER_TYPE_ID"]) != EntityTypeDeal || num(f["OWNER_ID"]) != g.id:
		return "письмо — только в сделку из метки"
	case num(f["TYPE_ID"]) != ActivityTypeEmail || num(f["DIRECTION"]) != ActivityDirectionOut:
		return "разрешено только исходящее письмо (TYPE_ID=4, DIRECTION=2)"
	}
	comms, _ := f["COMMUNICATIONS"].([]any)
	if len(comms) != 1 {
		return "письмо — ровно одному получателю"
	}
	c, _ := comms[0].(map[string]any)
	if g.contact <= 0 || num(c["ENTITY_TYPE_ID"]) != entityTypeContact || num(c["ENTITY_ID"]) != g.contact {
		return "получатель письма не совпадает с меткой"
	}
	settings, _ := f["SETTINGS"].(map[string]any)
	if from, _ := settings["MESSAGE_FROM"].(string); strings.TrimSpace(from) == "" {
		return "не задан отправитель (SETTINGS.MESSAGE_FROM)"
	}
	if settings["DISABLE_SENDING_MESSAGE_COPY"] != "Y" {
		return "копия отправителю должна быть выключена (DISABLE_SENDING_MESSAGE_COPY=Y)"
	}
	return ""
}

// checkEmailField — crm.contact.update меняет только EMAIL: в fields одно поле,
// у каждого значения — только ID, VALUE, VALUE_TYPE, DELETE.
func checkEmailField(fields map[string]any) string {
	list, ok := fields["EMAIL"].([]any)
	if len(fields) != 1 || !ok || len(list) == 0 {
		return "у контакта разрешено менять только EMAIL"
	}
	for _, v := range list {
		item, ok := v.(map[string]any)
		if !ok {
			return "EMAIL: ожидается список значений"
		}
		for k := range item {
			switch k {
			case "ID", "VALUE", "VALUE_TYPE", "DELETE":
			default:
				return "EMAIL: лишнее поле " + k
			}
		}
	}
	return ""
}

// num — целое из тела запроса (json.Number или строка); -1 — нет или не число.
func num(v any) int64 {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	default:
		return -1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func readBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return body, nil
}

// writeOnce — запись с меткой g (проверяется ещё раз в транспорте), одна попытка:
// сеть, 5xx и непонятный ответ — ErrOutcomeUnknown (повторять вслепую нельзя).
// Отказ очереди лимита и ошибки портала с кодом (QUERY_LIMIT_EXCEEDED, 4xx) —
// запись точно не выполнена.
func (c *Client) writeOnce(ctx context.Context, g writeGrant, params map[string]any) (json.RawMessage, error) {
	if _, ok := writeMethods[g.method]; !ok {
		return nil, &Error{Method: g.method, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
	}
	if err := c.wait(ctx, g.method); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, writeKey{}, g), c.opts.RequestTimeout)
	defer cancel()
	started := time.Now()
	res, err := c.core.Call(ctx, g.method, params)
	if err != nil {
		e := classify(g.method, err, c.redact)
		c.opts.Observer(g.method, e)
		if e.Kind == KindTransport || e.Kind == KindServer || e.Kind == KindUnexpectedResponse {
			return nil, fmt.Errorf("%w: %w", ErrOutcomeUnknown, e)
		}
		return nil, e
	}
	c.opts.Observer(g.method, nil)
	c.log.Debug("битрикс24: запись", "method", g.method, "duration_ms", time.Since(started).Milliseconds())
	return c.redactJSON(res.Result), nil
}

// UpdateStage переводит сделку на стадию (crm.item.update, только stageId).
func (c *Client) UpdateStage(ctx context.Context, dealID int64, stageID string) error {
	if strings.TrimSpace(stageID) == "" {
		return errors.New("стадия не задана")
	}
	g := writeGrant{method: "crm.item.update", kind: grantDeal, id: dealID, stageOnly: true}
	_, err := c.writeOnce(ctx, g, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": dealID, "fields": map[string]any{"stageId": stageID},
	})
	return err
}

// AddTimelineComment пишет комментарий в таймлайн сделки (crm.timeline.comment.add)
// и возвращает его id.
func (c *Client) AddTimelineComment(ctx context.Context, dealID int64, text string) (int64, error) {
	const method = "crm.timeline.comment.add"
	raw, err := c.writeOnce(ctx, writeGrant{method: method, kind: grantDeal, id: dealID}, map[string]any{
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
func (c *Client) CreateTodo(ctx context.Context, t TodoSpec) (int64, error) {
	const method = "crm.activity.todo.add"
	params := map[string]any{
		"ownerTypeId": EntityTypeDeal, "ownerId": t.DealID, "deadline": t.Deadline.Format(time.RFC3339),
		"title": t.Title, "description": t.Description,
	}
	if t.ResponsibleID > 0 {
		params["responsibleId"] = t.ResponsibleID
	}
	raw, err := c.writeOnce(ctx, writeGrant{method: method, kind: grantDeal, id: t.DealID}, params)
	if err != nil {
		return 0, err
	}
	m, err := decodeObject(raw)
	if err != nil {
		return 0, unexpected(method, "%v", err)
	}
	return resultID(method, m["id"])
}

// CompleteActivity закрывает дело (crm.activity.update, только COMPLETED=Y; в
// todo-API метода закрытия нет).
func (c *Client) CompleteActivity(ctx context.Context, id int64) error {
	_, err := c.writeOnce(ctx, writeGrant{method: "crm.activity.update", kind: grantActivity, id: id}, map[string]any{
		"id": id, "fields": map[string]any{"COMPLETED": "Y"},
	})
	return err
}

// EmailSpec — исходящее письмо из сделки. To, Subject и HTML — ПДн и пароль:
// не логировать.
type EmailSpec struct {
	DealID        int64
	ContactID     int64 // получатель — контакт сделки
	ResponsibleID int64
	To            string
	// From — отправитель в формате писем сотрудников: «Имя <адрес>».
	From    string
	Subject string
	HTML    string
}

// ContentTypeHTML — DESCRIPTION_TYPE «HTML» (crm.enum.contenttype: 1 — текст, 2 — BB-код, 3 — HTML).
const ContentTypeHTML = 3

// SendEmail отправляет письмо (crm.activity.add: TYPE_ID=4, DIRECTION=2,
// COMPLETED=Y — портал отправляет его сразу) и возвращает id дела-письма.
// Копия отправителю не отправляется (SETTINGS.DISABLE_SENDING_MESSAGE_COPY=Y).
func (c *Client) SendEmail(ctx context.Context, m EmailSpec) (int64, error) {
	const method = "crm.activity.add"
	if strings.TrimSpace(m.From) == "" || strings.TrimSpace(m.To) == "" || m.ContactID <= 0 || m.ResponsibleID <= 0 {
		return 0, errors.New("письмо: нужны отправитель, адрес, контакт и ответственный")
	}
	g := writeGrant{method: method, kind: grantDeal, id: m.DealID, contact: m.ContactID}
	raw, err := c.writeOnce(ctx, g, map[string]any{"fields": map[string]any{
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

// ContactSpec — тестовый контакт (только выдуманные данные).
type ContactSpec struct {
	Name, SecondName, LastName string
	Email                      string
	Comment                    string
	AssignedByID               int64
}

// CreateContact создаёт контакт (crm.contact.add) и возвращает его id.
func (c *Client) CreateContact(ctx context.Context, s ContactSpec) (int64, error) {
	const method = "crm.contact.add"
	fields := map[string]any{
		"NAME": s.Name, "SECOND_NAME": s.SecondName, "LAST_NAME": s.LastName,
		"COMMENTS": s.Comment,
		"EMAIL":    []map[string]any{{"VALUE": s.Email, "VALUE_TYPE": "WORK"}},
	}
	if s.AssignedByID > 0 {
		fields["ASSIGNED_BY_ID"] = s.AssignedByID
	}
	raw, err := c.writeOnce(ctx, writeGrant{method: method}, map[string]any{"fields": fields})
	if err != nil {
		return 0, err
	}
	return resultID(method, raw)
}

// SetContactEmail заменяет email контакта (crm.contact.update, только EMAIL):
// первое из текущих значений (current — из crm.contact.get, с ID) получает новый
// адрес, остальные удаляются; без текущих — добавляется одно значение.
func (c *Client) SetContactEmail(ctx context.Context, id int64, email string, current []Multifield) error {
	email = strings.TrimSpace(email)
	if strings.Count(email, "@") != 1 || strings.ContainsAny(email, " \t,;<>") {
		return errors.New("email: ожидается один адрес")
	}
	var values []map[string]any
	for i, m := range current {
		if m.ID <= 0 {
			return errors.New("у текущего email нет ID — заменить нельзя (добавилось бы второе значение)")
		}
		if i == 0 {
			values = append(values, map[string]any{"ID": m.ID, "VALUE": email, "VALUE_TYPE": "WORK"})
			continue
		}
		values = append(values, map[string]any{"ID": m.ID, "DELETE": "Y"})
	}
	if len(values) == 0 {
		values = append(values, map[string]any{"VALUE": email, "VALUE_TYPE": "WORK"})
	}
	_, err := c.writeOnce(ctx, writeGrant{method: "crm.contact.update", kind: grantContact, id: id}, map[string]any{
		"id": id, "fields": map[string]any{"EMAIL": values},
	})
	return err
}

// DeleteContact удаляет контакт (crm.contact.delete).
func (c *Client) DeleteContact(ctx context.Context, id int64) error {
	_, err := c.writeOnce(ctx, writeGrant{method: "crm.contact.delete", kind: grantContact, id: id},
		map[string]any{"id": id})
	return err
}

// CreateDeal создаёт сделку в воронке categoryID (crm.item.add, useOriginalUfNames=Y)
// и возвращает её id. fields — поля в формате crm.item (camelCase и UF_CRM_*);
// categoryId выставляется здесь.
func (c *Client) CreateDeal(ctx context.Context, categoryID int64, fields map[string]any) (int64, error) {
	const method = "crm.item.add"
	f := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		f[k] = v
	}
	f["categoryId"] = categoryID
	raw, err := c.writeOnce(ctx, writeGrant{method: method, category: categoryID}, map[string]any{
		"entityTypeId": EntityTypeDeal, "fields": f, "useOriginalUfNames": "Y",
	})
	if err != nil {
		return 0, err
	}
	m, err := decodeObject(raw)
	if err != nil {
		return 0, unexpected(method, "%v", err)
	}
	item, err := decodeObject(m["item"])
	if err != nil {
		return 0, unexpected(method, "нет item в ответе")
	}
	return resultID(method, item["id"])
}

// UpdateDeal меняет поля сделки (crm.item.update, useOriginalUfNames=Y); воронку
// менять нельзя.
func (c *Client) UpdateDeal(ctx context.Context, id int64, fields map[string]any) error {
	_, err := c.writeOnce(ctx, writeGrant{method: "crm.item.update", kind: grantDeal, id: id}, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": id, "fields": fields, "useOriginalUfNames": "Y",
	})
	return err
}

// DeleteDeal удаляет сделку (crm.item.delete).
func (c *Client) DeleteDeal(ctx context.Context, id int64) error {
	_, err := c.writeOnce(ctx, writeGrant{method: "crm.item.delete", kind: grantDeal, id: id}, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": id,
	})
	return err
}

// UploadFile — файл для файлового UF-поля. Data не копируется; вызывающий затирает его сам.
type UploadFile struct {
	Name string
	Data []byte
}

// FileFieldValue собирает значение файлового UF-поля для crm.item.add/update:
// пара [имя, base64] для одиночного поля, список таких пар для множественного.
func FileFieldValue(files []UploadFile, multiple bool) any {
	pairs := make([]any, 0, len(files))
	for _, f := range files {
		pairs = append(pairs, []any{f.Name, base64.StdEncoding.EncodeToString(f.Data)})
	}
	if multiple || len(pairs) != 1 {
		return pairs
	}
	return pairs[0]
}

func resultID(method string, raw []byte) (int64, error) {
	id := rawInt(raw)
	if id <= 0 {
		return 0, unexpected(method, "нет id созданного объекта")
	}
	return id, nil
}
