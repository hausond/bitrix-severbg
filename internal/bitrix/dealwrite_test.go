package bitrix

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func newDealWriter(t *testing.T, p *fakePortal) (*Client, *DealWriter, *TestRegistry) {
	t.Helper()
	c := newTestClient(t, p)
	reg := NewTestRegistry()
	reg.Add(TestKindDeal, 7)
	reg.Add(TestKindContact, 8)
	return c, c.DealWriter(reg), reg
}

func testEmail(dealID, contactID int64) EmailSpec {
	return EmailSpec{DealID: dealID, ContactID: contactID, ResponsibleID: 1, To: "t@example.test",
		From: "Ящик <box@example.test>", Subject: "Тема", HTML: "Текст"}
}

func TestDealWriter_OwnDeal(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.item.update", `{"result":{"item":{"id":7}}}`)
	p.on("crm.activity.add", `{"result":55}`)
	p.on("crm.timeline.comment.add", `{"result":66}`)
	p.on("crm.activity.todo.add", `{"result":{"id":77}}`)
	_, w, _ := newDealWriter(t, p)
	ctx := context.Background()

	if err := w.MoveStage(ctx, 7, "C5:FINAL_INVOICE"); err != nil {
		t.Fatalf("MoveStage: %v", err)
	}
	if id, err := w.SendEmail(ctx, testEmail(7, 8)); err != nil || id != 55 {
		t.Fatalf("SendEmail = %d, %v", id, err)
	}
	if id, err := w.AddTimelineComment(ctx, 7, "текст"); err != nil || id != 66 {
		t.Fatalf("AddTimelineComment = %d, %v", id, err)
	}
	if id, err := w.CreateTodo(ctx, TodoSpec{DealID: 7, Title: "x", Deadline: time.Now()}); err != nil || id != 77 {
		t.Fatalf("CreateTodo = %d, %v", id, err)
	}
	f := p.callsTo("crm.activity.add")[0].Params["fields"].(map[string]any)
	settings := f["SETTINGS"].(map[string]any)
	if f["TYPE_ID"].(float64) != 4 || f["DIRECTION"].(float64) != 2 || f["COMPLETED"] != "Y" ||
		f["DESCRIPTION_TYPE"].(float64) != 3 || settings["DISABLE_SENDING_MESSAGE_COPY"] != "Y" ||
		settings["MESSAGE_FROM"] != "Ящик <box@example.test>" {
		t.Errorf("поля письма: %v", f)
	}
	upd := p.callsTo("crm.item.update")[0].Params["fields"].(map[string]any)
	if len(upd) != 1 || upd["stageId"] != "C5:FINAL_INVOICE" {
		t.Errorf("crm.item.update меняет не только стадию: %v", upd)
	}
}

func TestDealWriter_ForeignDealDenied(t *testing.T) {
	p := newFakePortal(t)
	_, w, _ := newDealWriter(t, p)
	ctx := context.Background()
	_, errEmail := w.SendEmail(ctx, testEmail(123, 8))
	_, errOtherContact := w.SendEmail(ctx, testEmail(7, 999))
	_, errComment := w.AddTimelineComment(ctx, 123, "x")
	_, errTodo := w.CreateTodo(ctx, TodoSpec{DealID: 123, Deadline: time.Now()})
	for name, err := range map[string]error{
		"stage": w.MoveStage(ctx, 123, "C5:NEW"), "email": errEmail, "email_contact": errOtherContact,
		"comment": errComment, "todo": errTodo,
	} {
		if !errors.Is(err, ErrNotTestObject) {
			t.Errorf("%s: ожидался ErrNotTestObject, получено %v", name, err)
		}
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("до портала дошло %d запросов", n)
	}
}

func TestClient_DealWriteMethodsDeniedWithoutGrant(t *testing.T) {
	p := newFakePortal(t)
	c := newTestClient(t, p)
	c.DealWriter(NewTestRegistry())
	for _, m := range []string{"crm.activity.add", "crm.timeline.comment.add", "crm.activity.todo.add", "crm.activity.update"} {
		if _, err := c.call(context.Background(), m, map[string]any{}); !errors.Is(err, ErrMethodNotAllowed) {
			t.Errorf("%s через Client.call: %v", m, err)
		}
		if _, err := c.core.Call(context.Background(), m, map[string]any{}); err == nil {
			t.Errorf("%s через SDK без метки должен быть отклонён транспортом", m)
		}
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("до портала дошло %d запросов", n)
	}
}

// Второй рубеж: метка есть, но тело запроса не совпадает с ней — транспорт не пропускает.
func TestGuardTransport_DealWriteBodyMustMatchGrant(t *testing.T) {
	p := newFakePortal(t)
	c, _, _ := newDealWriter(t, p)
	email := func(mut func(f, s map[string]any)) map[string]any {
		f := map[string]any{"OWNER_TYPE_ID": 2, "OWNER_ID": 7, "TYPE_ID": 4, "DIRECTION": 2,
			"COMMUNICATIONS": []any{map[string]any{"VALUE": "t@example.test", "ENTITY_ID": 8, "ENTITY_TYPE_ID": 3}}}
		s := map[string]any{"MESSAGE_FROM": "Ящик <box@example.test>", "DISABLE_SENDING_MESSAGE_COPY": "Y"}
		mut(f, s)
		f["SETTINGS"] = s
		return map[string]any{"fields": f}
	}
	mail := writeGrant{method: "crm.activity.add", kind: TestKindDeal, id: 7, contact: 8}
	stage := writeGrant{method: "crm.item.update", kind: TestKindDeal, id: 7, stageOnly: true}
	cases := []struct {
		name   string
		grant  writeGrant
		params map[string]any
	}{
		{"stage_plus_field", stage, map[string]any{"entityTypeId": 2, "id": 7,
			"fields": map[string]any{"stageId": "C5:NEW", "title": "x"}}},
		{"stage_other_deal", stage, map[string]any{"entityTypeId": 2, "id": 8, "fields": map[string]any{"stageId": "C5:NEW"}}},
		{"email_other_owner", mail, email(func(f, _ map[string]any) { f["OWNER_ID"] = 123 })},
		{"email_contact_owner", mail, email(func(f, _ map[string]any) { f["OWNER_TYPE_ID"] = 3 })},
		{"email_incoming", mail, email(func(f, _ map[string]any) { f["DIRECTION"] = 1 })},
		{"call_not_email", mail, email(func(f, _ map[string]any) { f["TYPE_ID"] = 2 })},
		{"email_other_contact", mail, email(func(f, _ map[string]any) {
			f["COMMUNICATIONS"] = []any{map[string]any{"VALUE": "x@example.test", "ENTITY_ID": 999, "ENTITY_TYPE_ID": 3}}
		})},
		{"email_two_recipients", mail, email(func(f, _ map[string]any) {
			c := map[string]any{"VALUE": "t@example.test", "ENTITY_ID": 8, "ENTITY_TYPE_ID": 3}
			f["COMMUNICATIONS"] = []any{c, c}
		})},
		{"email_copy_to_sender", mail, email(func(_, s map[string]any) { delete(s, "DISABLE_SENDING_MESSAGE_COPY") })},
		{"email_no_sender", mail, email(func(_, s map[string]any) { delete(s, "MESSAGE_FROM") })},
		{"email_unregistered_contact", writeGrant{method: "crm.activity.add", kind: TestKindDeal, id: 7, contact: 999},
			email(func(f, _ map[string]any) {
				f["COMMUNICATIONS"] = []any{map[string]any{"VALUE": "x@example.test", "ENTITY_ID": 999, "ENTITY_TYPE_ID": 3}}
			})},
		{"comment_other_deal", writeGrant{method: "crm.timeline.comment.add", kind: TestKindDeal, id: 7},
			map[string]any{"fields": map[string]any{"ENTITY_ID": 123, "ENTITY_TYPE": "deal", "COMMENT": "x"}}},
		{"comment_contact", writeGrant{method: "crm.timeline.comment.add", kind: TestKindDeal, id: 7},
			map[string]any{"fields": map[string]any{"ENTITY_ID": 7, "ENTITY_TYPE": "contact", "COMMENT": "x"}}},
		{"todo_other_deal", writeGrant{method: "crm.activity.todo.add", kind: TestKindDeal, id: 7},
			map[string]any{"ownerTypeId": 2, "ownerId": 123}},
		{"todo_unregistered_deal", writeGrant{method: "crm.activity.todo.add", kind: TestKindDeal, id: 123},
			map[string]any{"ownerTypeId": 2, "ownerId": 123}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), writeKey{}, tc.grant)
			if _, err := c.core.Call(ctx, tc.grant.method, tc.params); err == nil {
				t.Fatal("запись должна быть отклонена транспортом")
			}
		})
	}
	if n := p.totalCalls(); n != 0 {
		t.Errorf("до портала дошло %d запросов", n)
	}
}

func TestDealWriter_EmailNoRetryOnServerError(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.activity.add"] = func(int, map[string]any) (int, string) { return http.StatusBadGateway, `{}` }
	_, w, _ := newDealWriter(t, p)
	if _, err := w.SendEmail(context.Background(), testEmail(7, 8)); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("ожидался ErrOutcomeUnknown, получено %v", err)
	}
	if n := len(p.callsTo("crm.activity.add")); n != 1 {
		t.Errorf("письмо не должно повторяться, запросов: %d", n)
	}
}
