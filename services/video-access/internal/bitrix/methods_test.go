package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestListCategories(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.category.list", `{"result":{"categories":[
		{"id":7,"name":"КЛЮЧИ, ВИДЕО, СПРАВКИ","sort":300,"entityTypeId":2,"isDefault":"N"},
		{"id":0,"name":"Общая","sort":100,"entityTypeId":2,"isDefault":"Y"}
	]},"total":2,"time":{}}`)

	cats, err := newTestClient(t, p).ListCategories(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != 2 || cats[0].ID != 0 || !cats[0].IsDefault || cats[1].ID != 7 || cats[1].Name != "КЛЮЧИ, ВИДЕО, СПРАВКИ" {
		t.Fatalf("неожиданный результат (ожидалась сортировка по sort): %+v", cats)
	}
	if got := p.callsTo("crm.category.list")[0].Params["entityTypeId"]; got != float64(2) {
		t.Fatalf("entityTypeId = %v, ожидалось 2", got)
	}
}

func TestListCategoriesUnexpectedShape(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.category.list", `{"result":{"items":[]}}`)
	_, err := newTestClient(t, p).ListCategories(context.Background())
	if !errors.Is(err, ErrUnexpectedResponse) {
		t.Fatalf("ожидалась ErrUnexpectedResponse, получено %v", err)
	}
}

func TestListStages(t *testing.T) {
	p := newFakePortal(t)
	// Числа в crm.status.list приходят строками.
	p.on("crm.status.list", `{"result":[
		{"ID":"215","ENTITY_ID":"DEAL_STAGE_7","STATUS_ID":"C7:WON","NAME":"Выполнено","SORT":"60","CATEGORY_ID":"7","SEMANTICS":"S"},
		{"ID":"211","ENTITY_ID":"DEAL_STAGE_7","STATUS_ID":"C7:NEW","NAME":"Новая заявка","SORT":"10","CATEGORY_ID":"7","SEMANTICS":null}
	],"total":2}`)

	stages, err := newTestClient(t, p).ListStages(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) != 2 || stages[0].StatusID != "C7:NEW" || stages[0].Sort != 10 || stages[1].Semantics != "S" || stages[1].CategoryID != 7 {
		t.Fatalf("неожиданный результат: %+v", stages)
	}
	filter := p.callsTo("crm.status.list")[0].Params["filter"].(map[string]any)
	if filter["ENTITY_ID"] != "DEAL_STAGE_7" {
		t.Fatalf("ENTITY_ID = %v, ожидалось DEAL_STAGE_7", filter["ENTITY_ID"])
	}
	if StageEntityID(0) != "DEAL_STAGE" {
		t.Fatal("для основной воронки ENTITY_ID должен быть DEAL_STAGE")
	}
}

func TestDealFields(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.fields", `{"result":{"fields":{
		"title":{"type":"string","isRequired":false,"isReadOnly":false,"isMultiple":false,"title":"Название","upperName":"TITLE"},
		"stageId":{"type":"crm_status","statusType":"DEAL_STAGE","title":"Стадия сделки","upperName":"STAGE_ID"},
		"UF_CRM_1700000001":{"type":"string","title":"UF_CRM_1700000001","listLabel":"№ квартиры","formLabel":"№ квартиры","upperName":"UF_CRM_1700000001"},
		"UF_CRM_1700000002":{"type":"enumeration","isMultiple":true,"title":"Город/населенный пункт","upperName":"UF_CRM_1700000002",
			"items":[{"ID":"41","VALUE":"Москва"},{"ID":"42","VALUE":"Химки"}]}
	}}}`)

	fields, err := newTestClient(t, p).DealFields(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byCode := map[string]FieldMeta{}
	for _, f := range fields {
		byCode[f.Code] = f
	}
	if f := byCode["UF_CRM_1700000001"]; f.Label() != "№ квартиры" || !f.IsUserField() {
		t.Errorf("UF-поле: label=%q uf=%v", f.Label(), f.IsUserField())
	}
	enum := byCode["UF_CRM_1700000002"]
	if enum.Label() != "Город/населенный пункт" || !enum.IsMultiple || enum.Items["42"] != "Химки" {
		t.Errorf("списочное поле разобрано неверно: %+v", enum)
	}
	if f := byCode["stageId"]; f.Label() != "Стадия сделки" || f.IsUserField() || f.StatusType != "DEAL_STAGE" {
		t.Errorf("stageId разобрано неверно: %+v", f)
	}
	params := p.callsTo("crm.item.fields")[0].Params
	if params["entityTypeId"] != float64(2) || params["useOriginalUfNames"] != "Y" {
		t.Fatalf("неверные параметры: %v", params)
	}
}

func TestFieldLabelFallsBackToCode(t *testing.T) {
	f := FieldMeta{Code: "UF_CRM_1", UpperName: "UF_CRM_1", Title: "UF_CRM_1"}
	if f.Label() != "UF_CRM_1" {
		t.Fatalf("Label() = %q", f.Label())
	}
	std := FieldMeta{Code: "id", UpperName: "ID", Title: "ID"}
	if std.Label() != "ID" {
		t.Fatalf("у стандартного поля title может совпадать с UPPER_NAME: Label() = %q", std.Label())
	}
}

// dealsPage формирует страницу crm.item.list с id from..to (включительно, по убыванию не важно).
func dealsPage(ids []int, next *int, total int) string {
	var items []string
	for _, id := range ids {
		items = append(items, fmt.Sprintf(`{"id":%d,"title":"Сделка %d","categoryId":7,"stageId":"C7:NEW","contactIds":[%d]}`, id, id, id+1000))
	}
	nextPart := ""
	if next != nil {
		nextPart = fmt.Sprintf(`,"next":%d`, *next)
	}
	return fmt.Sprintf(`{"result":{"items":[%s]}%s,"total":%d}`, strings.Join(items, ","), nextPart, total)
}

func seq(from, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = from + i
	}
	return out
}

func TestListDealsPagination(t *testing.T) {
	p := newFakePortal(t)
	fifty := 50
	p.handlers["crm.item.list"] = func(_ int, params map[string]any) (int, string) {
		switch params["start"] {
		case float64(0):
			return http.StatusOK, dealsPage(seq(1, 50), &fifty, 51)
		case float64(50):
			return http.StatusOK, dealsPage([]int{51}, nil, 51)
		}
		return http.StatusBadRequest, `{"error":"BAD_START","error_description":"unexpected start"}`
	}

	cat := int64(7)
	var got []Deal
	err := newTestClient(t, p).ListDeals(context.Background(), DealQuery{
		CategoryID: &cat, StageIDs: []string{"C7:NEW", "C7:PREPARATION"}, NewestFirst: true,
	}, func(d Deal) bool {
		got = append(got, d)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 51 || got[50].ID != 51 || got[0].ContactIDs[0] != 1001 {
		t.Fatalf("получено %d сделок, последняя %+v", len(got), got[len(got)-1])
	}

	params := p.callsTo("crm.item.list")[0].Params
	filter := params["filter"].(map[string]any)
	if filter["categoryId"] != float64(7) {
		t.Errorf("categoryId = %v", filter["categoryId"])
	}
	if stages, ok := filter["@stageId"].([]any); !ok || len(stages) != 2 {
		t.Errorf("несколько стадий должны уйти как @stageId: %v", filter)
	}
	if params["useOriginalUfNames"] != "Y" || params["entityTypeId"] != float64(2) {
		t.Errorf("неверные параметры: %v", params)
	}
	if order := params["order"].(map[string]any); order["id"] != "DESC" {
		t.Errorf("order = %v", order)
	}
}

func TestListDealsStopsWithoutExtraRequest(t *testing.T) {
	p := newFakePortal(t)
	fifty := 50
	p.handlers["crm.item.list"] = func(int, map[string]any) (int, string) {
		return http.StatusOK, dealsPage(seq(1, 50), &fifty, 500)
	}
	taken := 0
	err := newTestClient(t, p).ListDeals(context.Background(), DealQuery{}, func(Deal) bool {
		taken++
		return taken < 3
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(p.callsTo("crm.item.list")); n != 1 {
		t.Fatalf("после остановки ушло %d запросов, ожидался 1", n)
	}
}

func TestListDealsStalledCursor(t *testing.T) {
	p := newFakePortal(t)
	zero := 0
	p.handlers["crm.item.list"] = func(int, map[string]any) (int, string) {
		return http.StatusOK, dealsPage([]int{1}, &zero, 100)
	}
	err := newTestClient(t, p).ListDeals(context.Background(), DealQuery{}, func(Deal) bool { return true })
	if !errors.Is(err, ErrUnexpectedResponse) {
		t.Fatalf("ожидалась ошибка о зацикленном курсоре, получено %v", err)
	}
}

func TestDecodeDealAllFields(t *testing.T) {
	raw := json.RawMessage(`{"id":"15","title":"Заявка","categoryId":"7","stageId":"C7:NEW","assignedById":17,
		"opportunity":"1500.50","currencyId":"RUB","createdTime":"2026-10-01T12:00:00+03:00",
		"contactId":5,"contactIds":[5,6],"UF_CRM_1700000001":"12"}`)
	d, err := decodeDeal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != 15 || d.CategoryID != 7 || d.AssignedByID != 17 || d.Opportunity != 1500.5 || d.CurrencyID != "RUB" {
		t.Fatalf("неверно разобраны основные поля: %+v", d)
	}
	if len(d.ContactIDs) != 2 || d.ContactIDs[0] != 5 || d.ContactIDs[1] != 6 {
		t.Fatalf("контакты: %v", d.ContactIDs)
	}
	if string(d.Fields["UF_CRM_1700000001"]) != `"12"` {
		t.Fatalf("UF-поле потеряно: %v", d.Fields)
	}
}

// Реальный портал кладёт токен вебхука в urlMachine файловых полей.
func TestDealDataIsRedacted(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.list", `{"result":{"items":[{"id":1,"title":"x","UF_CRM_DEAL_1":[{"id":35729,
		"url":"https:\/\/portal.bitrix24.ru\/bitrix\/services\/main\/ajax.php?fileId=35729",
		"urlMachine":"https:\/\/portal.bitrix24.ru\/rest\/1\/`+testSecret+`\/crm.controller.item.getFile\/?token=abc"}]}]},"total":1}`)
	var got []Deal
	err := newTestClient(t, p).ListDeals(context.Background(), DealQuery{}, func(d Deal) bool {
		got = append(got, d)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("сделок: %d", len(got))
	}
	if strings.Contains(string(got[0].Raw), testSecret) || strings.Contains(string(got[0].Fields["UF_CRM_DEAL_1"]), testSecret) {
		t.Fatal("токен вебхука остался в данных сделки")
	}
	if !json.Valid(got[0].Raw) {
		t.Fatal("после вычистки секрета JSON стал невалидным")
	}
}

func TestDealQuerySingleStageAndIDs(t *testing.T) {
	p := DealQuery{StageIDs: []string{"C7:NEW"}, IDs: []int64{3, 4}}.params()
	filter := p["filter"].(map[string]any)
	if filter["stageId"] != "C7:NEW" {
		t.Errorf("одна стадия должна уйти как stageId: %v", filter)
	}
	if ids, ok := filter["@id"].([]int64); !ok || len(ids) != 2 {
		t.Errorf("@id: %v", filter["@id"])
	}
	if sel := p["select"].([]string); len(sel) != 1 || sel[0] != "*" {
		t.Errorf("select по умолчанию: %v", sel)
	}
	if p["useOriginalUfNames"] != "Y" {
		t.Errorf("при select [*] нужен useOriginalUfNames=Y: %v", p)
	}
}

func TestDealQueryExplicitSelectWithoutOriginalUfNames(t *testing.T) {
	p := DealQuery{Select: []string{"id", "title"}}.params()
	if _, ok := p["useOriginalUfNames"]; ok {
		t.Fatalf("с явным select портал отдаёт пустые строки при useOriginalUfNames=Y: %v", p)
	}
}

func TestListDealsRejectsEmptyArrayRows(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.list", `{"result":{"items":[[],[]]},"total":2}`)
	err := newTestClient(t, p).ListDeals(context.Background(), DealQuery{}, func(Deal) bool { return true })
	if !errors.Is(err, ErrUnexpectedResponse) || !strings.Contains(err.Error(), "массивом") {
		t.Fatalf("ожидалась понятная ошибка формата, получено %v", err)
	}
}

func TestCountDeals(t *testing.T) {
	p := newFakePortal(t)
	fifty := 50
	p.handlers["crm.item.list"] = func(int, map[string]any) (int, string) {
		return http.StatusOK, dealsPage(seq(1, 50), &fifty, 137)
	}
	cat := int64(7)
	n, err := newTestClient(t, p).CountDeals(context.Background(), DealQuery{CategoryID: &cat, StageIDs: []string{"C7:NEW"}})
	if err != nil {
		t.Fatal(err)
	}
	if n != 137 {
		t.Fatalf("CountDeals = %d, ожидалось 137", n)
	}
	params := p.callsTo("crm.item.list")[0].Params
	if sel := params["select"].([]any); len(sel) != 1 || sel[0] != "id" {
		t.Errorf("для подсчёта нужен только id: %v", sel)
	}
}

func TestGetContact(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.contact.get", `{"result":{"ID":"45","NAME":"Иван","SECOND_NAME":"","LAST_NAME":"Иванов",
		"HAS_EMAIL":"Y","HAS_PHONE":"Y",
		"PHONE":[{"ID":"156","VALUE_TYPE":"MOBILE","VALUE":"+79001234567","TYPE_ID":"PHONE"}],
		"EMAIL":[{"ID":"158","VALUE_TYPE":"WORK","VALUE":"ivanov@example.com","TYPE_ID":"EMAIL"},
		         {"ID":"159","VALUE_TYPE":"HOME","VALUE":"  ","TYPE_ID":"EMAIL"}]}}`)

	c, err := newTestClient(t, p).GetContact(context.Background(), 45)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != 45 || c.FullName() != "Иванов Иван" {
		t.Fatalf("контакт: %+v", c)
	}
	if len(c.Emails) != 1 || c.Emails[0].Value != "ivanov@example.com" || c.Emails[0].ValueType != "WORK" {
		t.Fatalf("email: %+v", c.Emails)
	}
	if len(c.Phones) != 1 || c.Phones[0].Value != "+79001234567" {
		t.Fatalf("телефон: %+v", c.Phones)
	}
	if id := p.callsTo("crm.contact.get")[0].Params["id"]; id != float64(45) {
		t.Fatalf("id = %v", id)
	}
}

func TestGetContactWithoutMultifields(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.contact.get", `{"result":{"ID":"46","NAME":"Пётр","HAS_EMAIL":"N","HAS_PHONE":"N"}}`)
	c, err := newTestClient(t, p).GetContact(context.Background(), 46)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Emails) != 0 || len(c.Phones) != 0 {
		t.Fatalf("ожидались пустые email/телефоны: %+v", c)
	}
}

func TestGetUserNotFound(t *testing.T) {
	p := newFakePortal(t)
	p.on("user.get", `{"result":[],"total":0}`)
	_, err := newTestClient(t, p).GetUser(context.Background(), 999)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("ожидалась ErrNotFound, получено %v", err)
	}
}
