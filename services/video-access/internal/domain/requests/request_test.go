package requests

import (
	"encoding/json"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

func testLookup() Lookup {
	return NewLookup([]bitrix.FieldMeta{
		{Code: "title", UpperName: "TITLE", Type: "string", Title: "Название"},
		{Code: "stageId", UpperName: "STAGE_ID", Type: "crm_status", Title: "Стадия сделки", StatusType: "DEAL_STAGE_7"},
		{Code: "UF_CRM_CITY", UpperName: "UF_CRM_CITY", Type: "enumeration", Title: "Город/населенный пункт",
			Items: map[string]string{"41": "Москва", "42": "Химки"}},
		{Code: "UF_CRM_FLAT", UpperName: "UF_CRM_FLAT", Type: "string", Title: "UF_CRM_FLAT", ListLabel: "№ квартиры"},
		{Code: "UF_CRM_PODEZD", UpperName: "UF_CRM_PODEZD", Type: "string", Title: "№ подъезда"},
	}, []bitrix.Stage{{StatusID: "C7:NEW", Name: "Новая заявка"}})
}

func TestBuildSkipsEmptyAndLabelsFields(t *testing.T) {
	raw := json.RawMessage(`{"id":15,"title":"Заявка IPEYE","stageId":"C7:NEW","assignedById":17,
		"opportunity":0,"currencyId":"RUB","createdTime":"2026-10-01T12:00:00+03:00",
		"UF_CRM_CITY":"42","UF_CRM_FLAT":"12","UF_CRM_PODEZD":"","UF_CRM_UNKNOWN":"x",
		"comments":null,"contactIds":[],"opened":false,"searchContent":"15 Заявка IPEYE"}`)
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	d := bitrix.Deal{ID: 15, Title: "Заявка IPEYE", StageID: "C7:NEW", AssignedByID: 17, CurrencyID: "RUB", Fields: m, Raw: raw}

	r := Build(d, testLookup())
	if r.StageName != "Новая заявка" {
		t.Errorf("StageName = %q", r.StageName)
	}
	got := map[string]FieldValue{}
	for _, f := range r.Fields {
		got[f.Code] = f
	}
	for _, empty := range []string{"UF_CRM_PODEZD", "comments", "contactIds", "opened", "searchContent"} {
		if _, ok := got[empty]; ok {
			t.Errorf("пустое поле %s не должно выводиться", empty)
		}
	}
	if f := got["UF_CRM_CITY"]; f.Label != "Город/населенный пункт" || f.Value != "Химки" || !f.IsUserField {
		t.Errorf("город: %+v", f)
	}
	if f := got["UF_CRM_FLAT"]; f.Label != "№ квартиры" || f.Value != "12" {
		t.Errorf("квартира: %+v", f)
	}
	if f := got["UF_CRM_UNKNOWN"]; f.Label != "UF_CRM_UNKNOWN" || !f.IsUserField {
		t.Errorf("поле без описания должно выводиться под своим кодом: %+v", f)
	}
	if f := got["stageId"]; f.Value != "Новая заявка (C7:NEW)" {
		t.Errorf("стадия: %+v", f)
	}
	if f, ok := got["opportunity"]; !ok || f.Value != "0" {
		t.Errorf("числовой 0 — не пустое значение: %+v", f)
	}
	// Стандартные поля идут раньше пользовательских.
	seenUF := false
	for _, f := range r.Fields {
		if f.IsUserField {
			seenUF = true
		} else if seenUF {
			t.Fatalf("стандартное поле %s после пользовательских", f.Code)
		}
	}
}

func TestFormatValue(t *testing.T) {
	lk := testLookup()
	city := lk.Fields["UF_CRM_CITY"]
	cases := []struct {
		name string
		meta bitrix.FieldMeta
		raw  string
		want string
	}{
		{"множественный список", city, `["41","42"]`, "Москва, Химки"},
		{"неизвестный вариант списка", city, `"99"`, "99"},
		{"число", bitrix.FieldMeta{}, `1500.5`, "1500.5"},
		{"булево", bitrix.FieldMeta{}, `true`, "да"},
		{"объект", bitrix.FieldMeta{}, `{"a": 1, "b": "x"}`, `{"a":1,"b":"x"}`},
		{"массив с пустыми", bitrix.FieldMeta{}, `["", "a", null]`, "a"},
		{"null", bitrix.FieldMeta{}, `null`, ""},
		{"файлы — только ID", bitrix.FieldMeta{Type: "file"},
			`[{"id":35729,"url":"https:\/\/x\/a","urlMachine":"https:\/\/x\/rest\/1\/t\/b"},{"id":"35731","url":"u"}]`,
			"файл #35729, файл #35731"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatValue(tc.meta, json.RawMessage(tc.raw), lk); got != tc.want {
				t.Fatalf("FormatValue(%s) = %q, ожидалось %q", tc.raw, got, tc.want)
			}
		})
	}
}
