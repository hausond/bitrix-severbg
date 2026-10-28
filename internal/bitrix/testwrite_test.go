package bitrix

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func newWriter(t *testing.T, p *fakePortal) (*Client, *TestWriter, *TestRegistry) {
	t.Helper()
	c := newTestClient(t, p)
	reg := NewTestRegistry()
	return c, c.TestWriter(reg), reg
}

func TestTestWriter_CreateContactAndDeal(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.contact.add", `{"result":501}`)
	p.on("crm.item.add", `{"result":{"item":{"id":9001}}}`)
	_, w, reg := newWriter(t, p)
	ctx := context.Background()

	cid, err := w.CreateContact(ctx, ContactSpec{Name: "Тест", LastName: "Тестов", Email: "t@example.test", Comment: "ТЕСТ"})
	if err != nil || cid != 501 {
		t.Fatalf("CreateContact = %d, %v", cid, err)
	}
	did, err := w.CreateDeal(ctx, map[string]any{"title": "x", "stageId": "C5:NEW", "contactIds": []int64{cid}})
	if err != nil || did != 9001 {
		t.Fatalf("CreateDeal = %d, %v", did, err)
	}
	if !reg.Has(TestKindContact, 501) || !reg.Has(TestKindDeal, 9001) {
		t.Error("созданные объекты должны попасть в реестр")
	}
	call := p.callsTo("crm.item.add")[0]
	f := call.Params["fields"].(map[string]any)
	if f["categoryId"].(float64) != 5 || call.Params["entityTypeId"].(float64) != 2 {
		t.Errorf("параметры crm.item.add: %v", call.Params)
	}
}

func TestTestWriter_ForeignObjectsDenied(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.delete", `{"result":true}`)
	p.on("crm.item.update", `{"result":{}}`)
	p.on("crm.contact.delete", `{"result":true}`)
	_, w, _ := newWriter(t, p)
	ctx := context.Background()

	for name, err := range map[string]error{
		"delete_deal":    w.DeleteDeal(ctx, 123),
		"update_deal":    w.UpdateDeal(ctx, 123, map[string]any{"title": "x"}),
		"delete_contact": w.DeleteContact(ctx, 123),
	} {
		if !errors.Is(err, ErrNotTestObject) {
			t.Errorf("%s: ожидался ErrNotTestObject, получено %v", name, err)
		}
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("чужие объекты не должны доходить до портала, запросов: %d", n)
	}
}

func TestTestWriter_DeleteOwn(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.delete", `{"result":true}`)
	p.on("crm.contact.delete", `{"result":true}`)
	_, w, reg := newWriter(t, p)
	reg.Add(TestKindDeal, 7)
	reg.Add(TestKindContact, 8)
	if err := w.DeleteDeal(context.Background(), 7); err != nil {
		t.Fatalf("DeleteDeal: %v", err)
	}
	if err := w.DeleteContact(context.Background(), 8); err != nil {
		t.Fatalf("DeleteContact: %v", err)
	}
	// сделка и контакт с одинаковым id — разные объекты
	if err := w.DeleteContact(context.Background(), 7); !errors.Is(err, ErrNotTestObject) {
		t.Errorf("контакт 7 не тестовый, получено %v", err)
	}
}

func TestClient_WritesDeniedWithoutWriter(t *testing.T) {
	p := newFakePortal(t)
	c := newTestClient(t, p)
	for _, m := range []string{"crm.item.add", "crm.item.update", "crm.item.delete", "crm.contact.add", "crm.contact.delete"} {
		if _, err := c.call(context.Background(), m, map[string]any{}); !errors.Is(err, ErrMethodNotAllowed) {
			t.Errorf("%s через Client.call: %v", m, err)
		}
		// и в обход Client.call — прямо через SDK: транспорт без метки не пропустит
		if _, err := c.core.Call(context.Background(), m, map[string]any{}); err == nil {
			t.Errorf("%s через SDK без метки должен быть отклонён транспортом", m)
		}
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("до портала дошло %d запросов", n)
	}
}

func TestGuardTransport_WriteBodyMustMatchGrant(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.add", `{"result":{"item":{"id":1}}}`)
	p.on("crm.item.delete", `{"result":true}`)
	p.on("crm.contact.delete", `{"result":true}`)
	c, _, reg := newWriter(t, p)
	reg.Add(TestKindDeal, 5)

	cases := []struct {
		name   string
		grant  writeGrant
		params map[string]any
	}{
		{"add_wrong_category", writeGrant{method: "crm.item.add"},
			map[string]any{"entityTypeId": 2, "fields": map[string]any{"categoryId": 7}}},
		{"add_no_category", writeGrant{method: "crm.item.add"},
			map[string]any{"entityTypeId": 2, "fields": map[string]any{"title": "x"}}},
		{"add_contacts_entity", writeGrant{method: "crm.item.add"},
			map[string]any{"entityTypeId": 3, "fields": map[string]any{"categoryId": 5}}},
		{"delete_other_id", writeGrant{method: "crm.item.delete", kind: TestKindDeal, id: 5},
			map[string]any{"entityTypeId": 2, "id": 6}},
		{"delete_unregistered", writeGrant{method: "crm.item.delete", kind: TestKindDeal, id: 99},
			map[string]any{"entityTypeId": 2, "id": 99}},
		{"delete_wrong_entity", writeGrant{method: "crm.item.delete", kind: TestKindDeal, id: 5},
			map[string]any{"entityTypeId": 3, "id": 5}},
		{"method_mismatch", writeGrant{method: "crm.item.update", kind: TestKindDeal, id: 5},
			map[string]any{"entityTypeId": 2, "id": 5}}, // грант на update, метод — delete
		{"contact_delete_kind", writeGrant{method: "crm.contact.delete", kind: TestKindDeal, id: 5},
			map[string]any{"id": 5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			method := tc.grant.method
			if tc.name == "method_mismatch" {
				method = "crm.item.delete"
			}
			ctx := context.WithValue(context.Background(), writeKey{}, tc.grant)
			if _, err := c.core.Call(ctx, method, tc.params); err == nil {
				t.Fatal("запись должна быть отклонена транспортом")
			}
		})
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("до портала дошло %d запросов", n)
	}
}

func TestTestWriter_NoRetryOnServerError(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.item.add"] = func(int, map[string]any) (int, string) {
		return http.StatusBadGateway, `{}`
	}
	_, w, _ := newWriter(t, p)
	_, err := w.CreateDeal(context.Background(), map[string]any{"title": "x"})
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("ожидался ErrOutcomeUnknown, получено %v", err)
	}
	if n := len(p.callsTo("crm.item.add")); n != 1 {
		t.Errorf("запись не должна повторяться вслепую, запросов: %d", n)
	}
}

func TestFileFieldValue(t *testing.T) {
	one := FileFieldValue([]UploadFile{{Name: "a.jpg", Data: []byte("x")}}, false)
	if pair, ok := one.([]any); !ok || len(pair) != 2 || pair[0] != "a.jpg" || pair[1] != "eA==" {
		t.Errorf("одиночное поле: %v", one)
	}
	many := FileFieldValue([]UploadFile{{Name: "a.jpg", Data: []byte("x")}}, true)
	if list, ok := many.([]any); !ok || len(list) != 1 {
		t.Errorf("множественное поле: %v", many)
	}
}

func TestCurrentUser(t *testing.T) {
	p := newFakePortal(t)
	p.on("user.current", `{"result":{"ID":"1","NAME":"Тест","LAST_NAME":"Тестов"}}`)
	c := newTestClient(t, p)
	u, err := c.CurrentUser(context.Background())
	if err != nil || u.ID != 1 {
		t.Fatalf("CurrentUser = %+v, %v", u, err)
	}
}

func TestTestWriter_SetContactEmail(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.contact.update", `{"result":true}`)
	c, w, reg := newWriter(t, p)
	reg.Add(TestKindContact, 8)
	ctx := context.Background()

	cur := []Multifield{{ID: 11, Value: "old@example.test"}, {ID: 12, Value: "old2@example.test"}}
	if err := w.SetContactEmail(ctx, 8, "new@example.test", cur); err != nil {
		t.Fatalf("SetContactEmail: %v", err)
	}
	f := p.callsTo("crm.contact.update")[0].Params["fields"].(map[string]any)
	list := f["EMAIL"].([]any)
	first, second := list[0].(map[string]any), list[1].(map[string]any)
	if len(f) != 1 || first["ID"].(float64) != 11 || first["VALUE"] != "new@example.test" || second["DELETE"] != "Y" {
		t.Fatalf("поля: %v", f)
	}
	// Чужой контакт и значение без ID — до портала не доходят.
	if err := w.SetContactEmail(ctx, 999, "new@example.test", cur); !errors.Is(err, ErrNotTestObject) {
		t.Errorf("чужой контакт: %v", err)
	}
	if err := w.SetContactEmail(ctx, 8, "new@example.test", []Multifield{{Value: "x@example.test"}}); err == nil {
		t.Error("значение без ID: ожидалась ошибка")
	}
	// Транспорт: метка на контакт, а в теле другие поля, чужой id или сделка вместо контакта.
	cases := map[string]struct {
		g writeGrant
		p map[string]any
	}{
		"other_field": {writeGrant{method: "crm.contact.update", kind: TestKindContact, id: 8},
			map[string]any{"id": 8, "fields": map[string]any{"EMAIL": []any{map[string]any{"VALUE": "a@b.c"}}, "NAME": "x"}}},
		"name_only": {writeGrant{method: "crm.contact.update", kind: TestKindContact, id: 8},
			map[string]any{"id": 8, "fields": map[string]any{"NAME": "x"}}},
		"phone_in_email": {writeGrant{method: "crm.contact.update", kind: TestKindContact, id: 8},
			map[string]any{"id": 8, "fields": map[string]any{"EMAIL": []any{map[string]any{"VALUE": "a@b.c", "TYPE_ID": "PHONE"}}}}},
		"other_id": {writeGrant{method: "crm.contact.update", kind: TestKindContact, id: 8},
			map[string]any{"id": 9, "fields": map[string]any{"EMAIL": []any{map[string]any{"VALUE": "a@b.c"}}}}},
		"deal_grant": {writeGrant{method: "crm.contact.update", kind: TestKindDeal, id: 8},
			map[string]any{"id": 8, "fields": map[string]any{"EMAIL": []any{map[string]any{"VALUE": "a@b.c"}}}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), writeKey{}, tc.g)
			if _, err := c.core.Call(ctx, "crm.contact.update", tc.p); err == nil {
				t.Fatal("запись должна быть отклонена транспортом")
			}
		})
	}
	if n := len(p.callsTo("crm.contact.update")); n != 1 {
		t.Errorf("до портала дошло %d запросов crm.contact.update", n)
	}
	if _, err := c.call(ctx, "crm.contact.update", map[string]any{}); !errors.Is(err, ErrMethodNotAllowed) {
		t.Errorf("crm.contact.update через Client.call: %v", err)
	}
}
