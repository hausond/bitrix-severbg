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
	"sync"
)

// Запись в Битрикс24 разрешена только команде testdeals и только для тестовых
// объектов: создание контакта, создание сделки в воронке 5 и изменение/удаление
// объектов, которые эта команда сама создала (реестр TestRegistry).
// Обычный Client.call эти методы не принимает; единственная дверь — TestWriter,
// который помечает контекст запроса (writeGrant), а guardTransport сверяет с
// меткой метод и тело запроса.

// Виды тестовых объектов.
const (
	TestKindDeal    = "deal"
	TestKindContact = "contact"
)

// entityTypeContact — ENTITY_TYPE_ID контакта в COMMUNICATIONS письма.
const entityTypeContact = 3

// testWriteCategory — воронка, в которой разрешено создавать тестовые сделки.
const testWriteCategory = 5

// ErrNotTestObject — объект не создан командой testdeals: менять и удалять его запрещено.
var ErrNotTestObject = errors.New("объект не из реестра тестовых — запись запрещена")

// ErrOutcomeUnknown — исход записи неизвестен (сеть, таймаут, 5xx после отправки):
// повторять вслепую нельзя, сначала проверить состояние портала.
var ErrOutcomeUnknown = errors.New("исход записи неизвестен: проверьте портал, повторять вслепую нельзя")

// TestRegistry — объекты, созданные командой testdeals. Безопасен для горутин.
type TestRegistry struct {
	mu  sync.RWMutex
	ids map[string]bool
}

// NewTestRegistry создаёт пустой реестр.
func NewTestRegistry() *TestRegistry { return &TestRegistry{ids: map[string]bool{}} }

func testKey(kind string, id int64) string { return fmt.Sprintf("%s:%d", kind, id) }

// Add заносит объект в реестр.
func (r *TestRegistry) Add(kind string, id int64) {
	r.mu.Lock()
	r.ids[testKey(kind, id)] = true
	r.mu.Unlock()
}

// Remove убирает объект из реестра (после удаления в портале).
func (r *TestRegistry) Remove(kind string, id int64) {
	r.mu.Lock()
	delete(r.ids, testKey(kind, id))
	r.mu.Unlock()
}

// Has сообщает, создан ли объект командой testdeals.
func (r *TestRegistry) Has(kind string, id int64) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ids[testKey(kind, id)]
}

// writeMethods — изменяющие методы, доступные только через TestWriter и
// DealWriter (шаг 8: стадия, письмо, комментарий и дело в тестовых сделках).
var writeMethods = map[string]struct{}{
	"crm.contact.add":          {},
	"crm.contact.delete":       {},
	"crm.contact.update":       {}, // шаг 8.1: только поле EMAIL
	"crm.item.add":             {},
	"crm.item.update":          {},
	"crm.item.delete":          {},
	"crm.activity.add":         {},
	"crm.timeline.comment.add": {},
	"crm.activity.todo.add":    {},
}

// writeGrant — метка контекста: что именно разрешил TestWriter или DealWriter.
type writeGrant struct {
	method string
	kind   string // для update/delete: вид и id объекта; для add — пусто
	id     int64
	// stageOnly — crm.item.update меняет только stageId (DealWriter.MoveStage).
	stageOnly bool
	// contact — получатель письма (crm.activity.add): тестовый контакт.
	contact int64
}

type writeKey struct{}

// roundTripWrite — второй рубеж защиты записи: метод из белого списка записи,
// метка совпадает с методом, тело запроса совпадает с меткой, а объект из
// метки есть в реестре.
func (t *guardTransport) roundTripWrite(req *http.Request, g writeGrant) (*http.Response, error) {
	path := strings.TrimSuffix(req.URL.Path, "/")
	method := normalizeMethod(path[strings.LastIndex(path, "/")+1:])
	deny := func(why string) (*http.Response, error) {
		return nil, fmt.Errorf("%w: запись %s: %s", ErrMethodNotAllowed, method, why)
	}
	if _, ok := writeMethods[method]; !ok || method != g.method {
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
	reg := t.registry.Load()
	if g.kind != "" && !reg.Has(g.kind, g.id) {
		return deny(ErrNotTestObject.Error())
	}
	if method == "crm.activity.add" && !reg.Has(TestKindContact, g.contact) {
		return deny("получатель письма — не тестовый контакт")
	}
	return t.next.RoundTrip(req)
}

// checkWriteBody сверяет тело записи с меткой; "" — совпадает.
func checkWriteBody(method string, g writeGrant, body map[string]any) string {
	fields, _ := body["fields"].(map[string]any)
	ownDeal := g.kind == TestKindDeal && g.id > 0
	switch method {
	case "crm.contact.add":
		return ""
	case "crm.contact.delete":
		if num(body["id"]) != g.id || g.kind != TestKindContact {
			return "id не совпадает с меткой"
		}
		return ""
	case "crm.contact.update":
		if num(body["id"]) != g.id || g.kind != TestKindContact {
			return "id не совпадает с меткой"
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
	case "crm.activity.add":
		if !ownDeal {
			return "письмо — только в сделку из метки"
		}
		return checkEmailBody(g, fields)
	}
	if num(body["entityTypeId"]) != EntityTypeDeal {
		return "разрешены только сделки (entityTypeId=2)"
	}
	if method == "crm.item.add" {
		if _, ok := fields["categoryId"]; !ok || num(fields["categoryId"]) != testWriteCategory {
			return "сделки создаются только в воронке 5"
		}
		return ""
	}
	if num(body["id"]) != g.id || g.kind != TestKindDeal {
		return "id не совпадает с меткой"
	}
	if g.stageOnly {
		if _, ok := fields["stageId"]; !ok || len(fields) != 1 {
			return "разрешено менять только стадию (stageId)"
		}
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

// TestWriter — запись тестовых объектов в CRM (шаг 7.11).
type TestWriter struct {
	c   *Client
	reg *TestRegistry
}

// TestWriter включает запись тестовых объектов и возвращает писателя. Реестр
// проверяется и здесь, и в HTTP-транспорте.
func (c *Client) TestWriter(reg *TestRegistry) *TestWriter {
	c.guard.registry.Store(reg)
	return &TestWriter{c: c, reg: reg}
}

// write — одна попытка без повторов: исход неоднозначной ошибки неизвестен.
func (w *TestWriter) write(ctx context.Context, g writeGrant, params map[string]any) (json.RawMessage, error) {
	return w.c.writeOnce(ctx, w.reg, g, params)
}

// writeOnce — запись с меткой g (проверяется ещё раз в транспорте), одна попытка:
// сеть, 5xx и непонятный ответ — ErrOutcomeUnknown (повторять вслепую нельзя).
func (c *Client) writeOnce(ctx context.Context, reg *TestRegistry, g writeGrant, params map[string]any) (json.RawMessage, error) {
	if _, ok := writeMethods[g.method]; !ok {
		return nil, &Error{Method: g.method, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
	}
	if g.kind != "" && !reg.Has(g.kind, g.id) {
		return nil, fmt.Errorf("%s %d: %w", g.kind, g.id, ErrNotTestObject)
	}
	if g.contact != 0 && !reg.Has(TestKindContact, g.contact) {
		return nil, fmt.Errorf("контакт %d: %w", g.contact, ErrNotTestObject)
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, writeKey{}, g), c.opts.RequestTimeout)
	defer cancel()
	res, err := c.core.Call(ctx, g.method, params)
	if err != nil {
		e := classify(g.method, err, c.redact)
		if e.Kind == KindTransport || e.Kind == KindServer || e.Kind == KindUnexpectedResponse {
			return nil, fmt.Errorf("%w: %w", ErrOutcomeUnknown, e)
		}
		return nil, e
	}
	return c.redactJSON(res.Result), nil
}

// ContactSpec — тестовый контакт.
type ContactSpec struct {
	Name, SecondName, LastName string
	Email                      string
	Comment                    string
	AssignedByID               int64
}

// CreateContact создаёт тестовый контакт (crm.contact.add) и заносит его в реестр.
func (w *TestWriter) CreateContact(ctx context.Context, s ContactSpec) (int64, error) {
	fields := map[string]any{
		"NAME": s.Name, "SECOND_NAME": s.SecondName, "LAST_NAME": s.LastName,
		"COMMENTS": s.Comment,
		"EMAIL":    []map[string]any{{"VALUE": s.Email, "VALUE_TYPE": "WORK"}},
	}
	if s.AssignedByID > 0 {
		fields["ASSIGNED_BY_ID"] = s.AssignedByID
	}
	raw, err := w.write(ctx, writeGrant{method: "crm.contact.add"}, map[string]any{"fields": fields})
	if err != nil {
		return 0, err
	}
	id := rawInt(raw)
	if id <= 0 {
		return 0, unexpected("crm.contact.add", "нет id созданного контакта")
	}
	w.reg.Add(TestKindContact, id)
	return id, nil
}

// CreateDeal создаёт тестовую сделку воронки 5 (crm.item.add) и заносит её в реестр.
// fields — поля в формате crm.item (camelCase и UF_CRM_*, useOriginalUfNames=Y);
// categoryId выставляется здесь.
func (w *TestWriter) CreateDeal(ctx context.Context, fields map[string]any) (int64, error) {
	f := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		f[k] = v
	}
	f["categoryId"] = testWriteCategory
	raw, err := w.write(ctx, writeGrant{method: "crm.item.add"}, map[string]any{
		"entityTypeId": EntityTypeDeal, "fields": f, "useOriginalUfNames": "Y",
	})
	if err != nil {
		return 0, err
	}
	m, err := decodeObject(raw)
	if err != nil {
		return 0, unexpected("crm.item.add", "%v", err)
	}
	item, err := decodeObject(m["item"])
	if err != nil {
		return 0, unexpected("crm.item.add", "нет item в ответе")
	}
	id := rawInt(item["id"])
	if id <= 0 {
		return 0, unexpected("crm.item.add", "нет id созданной сделки")
	}
	w.reg.Add(TestKindDeal, id)
	return id, nil
}

// UpdateDeal меняет поля тестовой сделки (crm.item.update).
func (w *TestWriter) UpdateDeal(ctx context.Context, id int64, fields map[string]any) error {
	_, err := w.write(ctx, writeGrant{method: "crm.item.update", kind: TestKindDeal, id: id}, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": id, "fields": fields, "useOriginalUfNames": "Y",
	})
	return err
}

// DeleteDeal удаляет тестовую сделку (crm.item.delete); из реестра не убирает —
// это делает вызывающий после записи в базу.
func (w *TestWriter) DeleteDeal(ctx context.Context, id int64) error {
	_, err := w.write(ctx, writeGrant{method: "crm.item.delete", kind: TestKindDeal, id: id}, map[string]any{
		"entityTypeId": EntityTypeDeal, "id": id,
	})
	return err
}

// DeleteContact удаляет тестовый контакт (crm.contact.delete).
func (w *TestWriter) DeleteContact(ctx context.Context, id int64) error {
	_, err := w.write(ctx, writeGrant{method: "crm.contact.delete", kind: TestKindContact, id: id}, map[string]any{"id": id})
	return err
}

// SetContactEmail заменяет email тестового контакта (crm.contact.update, только
// EMAIL): первое из текущих значений (current — из crm.contact.get, с ID) получает
// новый адрес, остальные удаляются; без текущих — добавляется одно значение.
func (w *TestWriter) SetContactEmail(ctx context.Context, id int64, email string, current []Multifield) error {
	email = strings.TrimSpace(email)
	if strings.Count(email, "@") != 1 || strings.ContainsAny(email, " \t,;<>") {
		return fmt.Errorf("email %q: ожидается один адрес", email)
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
	_, err := w.write(ctx, writeGrant{method: "crm.contact.update", kind: TestKindContact, id: id}, map[string]any{
		"id": id, "fields": map[string]any{"EMAIL": values},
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

// CurrentUser возвращает владельца вебхука (user.current) — ответственный тестовых сделок.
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
