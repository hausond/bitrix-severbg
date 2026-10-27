package bitrix

import (
	"context"
	"net/http"
	"testing"
)

// Тексты писем в тестах выдуманы.

func TestListStageHistory(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.stagehistory.list"] = func(_ int, params map[string]any) (int, string) {
		if params["start"] == float64(0) {
			return http.StatusOK, `{"result":{"items":[{"ID":"9","OWNER_ID":"101","STAGE_ID":"C5:UC_10SFAP","CREATED_TIME":"2026-05-01T10:00:00+03:00"}]},"next":1,"total":2}`
		}
		return http.StatusOK, `{"result":{"items":[{"ID":"8","OWNER_ID":"102","STAGE_ID":"C5:UC_10SFAP","CREATED_TIME":"2026-04-01T10:00:00+03:00"}]},"total":2}`
	}
	var got []StageMove
	err := newTestClient(t, p).ListStageHistory(context.Background(), 5, "C5:UC_10SFAP", "2025-10-27T00:00:00+03:00", func(m StageMove) bool {
		got = append(got, m)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].DealID != 101 || got[1].DealID != 102 || got[0].CreatedTime == "" {
		t.Fatalf("история: %+v", got)
	}
	params := p.callsTo("crm.stagehistory.list")[0].Params
	filter := params["filter"].(map[string]any)
	if params["entityTypeId"] != float64(2) || filter["CATEGORY_ID"] != float64(5) || filter["STAGE_ID"] != "C5:UC_10SFAP" ||
		filter[">=CREATED_TIME"] != "2025-10-27T00:00:00+03:00" {
		t.Fatalf("параметры: %v", params)
	}
}

func TestListDealEmails(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.activity.list", `{"result":[{"ID":"77","OWNER_ID":"101","SUBJECT":"Заявка","DESCRIPTION":"<p>Добрый день!</p>",
		"DESCRIPTION_TYPE":"3","CREATED":"2026-05-01T10:00:00+03:00","AUTHOR_ID":"12","RESPONSIBLE_ID":"12"}],"total":1}`)
	got, err := newTestClient(t, p).ListDealEmails(context.Background(), 101)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != 77 || got[0].DealID != 101 || got[0].DescriptionType != 3 || got[0].AuthorID != 12 {
		t.Fatalf("письма: %+v", got)
	}
	filter := p.callsTo("crm.activity.list")[0].Params["filter"].(map[string]any)
	if filter["OWNER_TYPE_ID"] != float64(2) || filter["OWNER_ID"] != float64(101) || filter["TYPE_ID"] != float64(4) || filter["DIRECTION"] != float64(2) {
		t.Fatalf("фильтр: %v", filter)
	}
}
