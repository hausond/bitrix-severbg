package bitrix

import "testing"

func TestCheckWriteBody(t *testing.T) {
	deal := writeGrant{method: "crm.item.update", kind: grantDeal, id: 9001, stageOnly: true}
	email := writeGrant{method: "crm.activity.add", kind: grantDeal, id: 9001, contact: 77}
	goodEmail := map[string]any{"fields": map[string]any{
		"OWNER_TYPE_ID": "2", "OWNER_ID": "9001", "TYPE_ID": "4", "DIRECTION": "2",
		"COMMUNICATIONS": []any{map[string]any{"ENTITY_TYPE_ID": "3", "ENTITY_ID": "77"}},
		"SETTINGS":       map[string]any{"MESSAGE_FROM": "УК Пример <sender@example.com>", "DISABLE_SENDING_MESSAGE_COPY": "Y"},
	}}
	for _, tc := range []struct {
		name   string
		method string
		g      writeGrant
		body   map[string]any
		ok     bool
	}{
		{"stage_ok", "crm.item.update", deal,
			map[string]any{"entityTypeId": "2", "id": "9001", "fields": map[string]any{"stageId": "C5:WON"}}, true},
		{"stage_other_deal", "crm.item.update", deal,
			map[string]any{"entityTypeId": "2", "id": "9002", "fields": map[string]any{"stageId": "C5:WON"}}, false},
		{"stage_extra_field", "crm.item.update", deal,
			map[string]any{"entityTypeId": "2", "id": "9001", "fields": map[string]any{"stageId": "C5:WON", "title": "x"}}, false},
		{"contact_entity", "crm.item.update", deal,
			map[string]any{"entityTypeId": "3", "id": "9001", "fields": map[string]any{"stageId": "C5:WON"}}, false},
		{"email_ok", "crm.activity.add", email, goodEmail, true},
		{"email_other_contact", "crm.activity.add", writeGrant{method: "crm.activity.add", kind: grantDeal, id: 9001, contact: 78},
			goodEmail, false},
		{"comment_other_deal", "crm.timeline.comment.add", writeGrant{method: "crm.timeline.comment.add", kind: grantDeal, id: 1},
			map[string]any{"fields": map[string]any{"ENTITY_TYPE": "deal", "ENTITY_ID": "9001"}}, false},
		{"complete_only_completed", "crm.activity.update", writeGrant{method: "crm.activity.update", kind: grantActivity, id: 5},
			map[string]any{"id": "5", "fields": map[string]any{"COMPLETED": "Y", "SUBJECT": "x"}}, false},
		{"complete_ok", "crm.activity.update", writeGrant{method: "crm.activity.update", kind: grantActivity, id: 5},
			map[string]any{"id": "5", "fields": map[string]any{"COMPLETED": "Y"}}, true},
		{"add_deal_other_category", "crm.item.add", writeGrant{method: "crm.item.add", category: 5},
			map[string]any{"entityTypeId": "2", "fields": map[string]any{"categoryId": "1"}}, false},
		{"contact_update_not_email", "crm.contact.update", writeGrant{method: "crm.contact.update", kind: grantContact, id: 3},
			map[string]any{"id": "3", "fields": map[string]any{"NAME": "x"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := checkWriteBody(tc.method, tc.g, tc.body)
			if tc.ok != (why == "") {
				t.Errorf("ok=%v, причина %q", tc.ok, why)
			}
		})
	}
}
