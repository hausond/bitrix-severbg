package bitrix

import (
	"encoding/json"
	"strings"
	"testing"
)

const signedToken = "example-signedfiletoken987"

// fileDeal — сделка с файловым полем в формате портала: urlMachine с токеном
// вебхука в пути и подписью в query (так поле приходит с портала).
func fileDeal(base string) Deal {
	um := base + "/rest/1/***/crm.controller.item.getFile/?token=" + signedToken
	raw := `[{"id":35729,"url":"/bitrix/services/main/ajax.php?action=x","urlMachine":"` + strings.ReplaceAll(um, "/", `\/`) + `"}]`
	return Deal{ID: 9001, Fields: map[string]json.RawMessage{"UF_CRM_FILE": json.RawMessage(raw)}}
}

func TestDealFiles(t *testing.T) {
	d := fileDeal("https://example.bitrix24.ru")
	files := DealFiles(d, "UF_CRM_FILE")
	if len(files) != 1 || files[0].ID != 35729 || files[0].Field != "UF_CRM_FILE" {
		t.Fatalf("файлы: %+v", files)
	}
	if strings.Contains(files[0].String(), signedToken) {
		t.Fatal("подпись файла попала в String()")
	}
	// Одиночный объект и пустые значения.
	d.Fields["ONE"] = json.RawMessage(`{"id":"7","urlMachine":"https://x/rest/1/***/crm.controller.item.getFile/?token=a"}`)
	d.Fields["EMPTY"] = json.RawMessage(`false`)
	if got := DealFiles(d, "ONE"); len(got) != 1 || got[0].ID != 7 {
		t.Fatalf("одиночный файл: %+v", got)
	}
	if got := DealFiles(d, "EMPTY"); got != nil {
		t.Fatalf("пустое поле: %+v", got)
	}
}

func TestIsEmpty(t *testing.T) {
	for _, raw := range []string{``, `null`, `""`, `false`, `[]`, `{ }`, " [ \n ] "} {
		if !IsEmpty(json.RawMessage(raw)) {
			t.Errorf("IsEmpty(%q) = false", raw)
		}
	}
	for _, raw := range []string{`0`, `"a"`, `[1]`, `{"id":1}`, `true`} {
		if IsEmpty(json.RawMessage(raw)) {
			t.Errorf("IsEmpty(%q) = true", raw)
		}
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
