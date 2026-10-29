package bitrix_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix/bitrixtest"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
)

func newClient(t *testing.T, p *bitrixtest.Server) *bitrix.Client {
	t.Helper()
	q, err := limiter.New(limiter.Options{RPS: 1000, Burst: 100, MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	c, err := bitrix.New(p.WebhookURL(), bitrix.Options{Limiter: q, RetryBaseDelay: time.Millisecond,
		RetryMaxDelay: 2 * time.Millisecond, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const dealRow = `{"id":%d,"title":"Заявка example","categoryId":5,"stageId":"C5:NEW","createdTime":"2026-10-20T12:00:00+03:00"}`

func TestNew_RequiresLimiterAndWebhook(t *testing.T) {
	if _, err := bitrix.New("https://example.bitrix24.ru/rest/1/exampletoken0001/", bitrix.Options{}); err == nil {
		t.Error("без лимитера — ожидалась ошибка")
	}
	q, _ := limiter.New(limiter.Options{RPS: 1, MaxWait: time.Second})
	for _, bad := range []string{"", "ftp://x", "https://example.bitrix24.ru/api/"} {
		if _, err := bitrix.New(bad, bitrix.Options{Limiter: q}); err == nil || strings.Contains(err.Error(), "exampletoken") {
			t.Errorf("%q: ожидалась ошибка без значения вебхука, получено %v", bad, err)
		}
	}
}

func TestListDeals_PagesAndCursor(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.On("crm.item.list", func(_ int, params map[string]any) (int, string) {
		start := int(params["start"].(float64))
		if params["useOriginalUfNames"] != "Y" {
			t.Errorf("useOriginalUfNames не передан")
		}
		switch start {
		case 0:
			return 200, `{"result":{"items":[` + row(1) + `,` + row(2) + `,` + row(3) + `]},"next":3}`
		case 3:
			return 200, `{"result":{"items":[` + row(4) + `]}}`
		}
		return 200, `{"result":{"items":[]}}`
	})
	c := newClient(t, p)
	deals, next, err := c.ListDeals(context.Background(), bitrix.DealQuery{CategoryIDs: []int64{5}}, bitrix.Cursor{}, 2)
	if err != nil || len(deals) != 2 || next == nil || *next != (bitrix.Cursor{Start: 0, Skip: 2}) {
		t.Fatalf("страница 1: %d сделок, next=%v, err=%v", len(deals), next, err)
	}
	deals, next, err = c.ListDeals(context.Background(), bitrix.DealQuery{CategoryIDs: []int64{5}}, *next, 2)
	if err != nil || len(deals) != 2 || deals[0].ID != 3 || deals[1].ID != 4 || next != nil {
		t.Fatalf("страница 2: %+v, next=%v, err=%v", deals, next, err)
	}
}

func row(id int) string { return strings.Replace(dealRow, "%d", strconv.Itoa(id), 1) }

func TestCall_RetriesReadsOnServerErrors(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.On("crm.category.list", func(n int, _ map[string]any) (int, string) {
		if n < 3 {
			return http.StatusServiceUnavailable, `{"error":"QUERY_LIMIT_EXCEEDED","error_description":"Too many requests"}`
		}
		return 200, `{"result":{"categories":[{"id":5,"name":"Видео","sort":10,"isDefault":"N"}]}}`
	})
	cats, err := newClient(t, p).ListCategories(context.Background())
	if err != nil || len(cats) != 1 || len(p.Calls("crm.category.list")) != 3 {
		t.Fatalf("ожидались 3 попытки и успех: %v, %d вызовов", err, len(p.Calls("crm.category.list")))
	}
}

func TestWrite_NotRetriedAndOutcomeUnknown(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.On("crm.item.update", func(int, map[string]any) (int, string) {
		return http.StatusInternalServerError, `{"error":"INTERNAL_SERVER_ERROR","error_description":"oops"}`
	})
	err := newClient(t, p).UpdateStage(context.Background(), 9001, "C5:WON")
	if !errors.Is(err, bitrix.ErrOutcomeUnknown) {
		t.Fatalf("5xx после отправки записи — ожидался ErrOutcomeUnknown, получено %v", err)
	}
	if n := len(p.Calls("crm.item.update")); n != 1 {
		t.Errorf("запись повторена: %d вызовов", n)
	}
}

func TestWrite_PortalErrorIsNotAmbiguous(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.On("crm.timeline.comment.add", func(int, map[string]any) (int, string) {
		return http.StatusServiceUnavailable, `{"error":"QUERY_LIMIT_EXCEEDED","error_description":"Too many requests"}`
	})
	_, err := newClient(t, p).AddTimelineComment(context.Background(), 9001, "текст example")
	if errors.Is(err, bitrix.ErrOutcomeUnknown) || !errors.Is(err, bitrix.ErrQueryLimit) {
		t.Fatalf("QUERY_LIMIT_EXCEEDED — запись точно не выполнена, получено %v", err)
	}
}

func TestErrors_DoNotContainWebhookToken(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.On("crm.item.get", func(int, map[string]any) (int, string) {
		return http.StatusBadRequest, `{"error":"BAD","error_description":"see ` + p.WebhookURL() + `"}`
	})
	_, err := newClient(t, p).GetDeal(context.Background(), 1)
	if err == nil || strings.Contains(err.Error(), bitrixtest.Token) {
		t.Fatalf("токен вебхука в тексте ошибки: %v", err)
	}
}

func TestGetDeal_RedactsTokenInFileLinks(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.OnJSON("crm.item.get", `{"item":{"id":7,"categoryId":5,"stageId":"C5:NEW","createdTime":"2026-10-20T12:00:00+03:00",`+
		`"UF_CRM_FILE":[`+p.FileValue(55, "examplesig")+`]}}`)
	d, err := newClient(t, p).GetDeal(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Fields["UF_CRM_FILE"]), bitrixtest.Token) {
		t.Error("токен вебхука остался в данных сделки")
	}
	if ref, ok := bitrix.FindFile(d, "UF_CRM_FILE", 55); !ok || ref.ID != 55 {
		t.Errorf("файл 55 не найден: %v", ref)
	}
	if !bitrix.IsFileValue(d.Fields["UF_CRM_FILE"]) || bitrix.IsFileValue(d.Fields["stageId"]) {
		t.Error("IsFileValue: неверное определение файлового поля")
	}
}

func TestDownloadFile_LimitAndContent(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.OnJSON("crm.item.get", `{"item":{"id":7,"categoryId":5,"stageId":"C5:NEW","createdTime":"2026-10-20T12:00:00+03:00",`+
		`"UF_CRM_FILE":`+p.FileValue(55, "examplesig")+`}}`)
	p.File("examplesig", []byte("example-bytes"))
	c := newClient(t, p)
	d, err := c.GetDeal(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := bitrix.FindFile(d, "UF_CRM_FILE", 55)
	f, err := c.DownloadFile(context.Background(), ref, 1<<20)
	if err != nil || string(f.Data) != "example-bytes" {
		t.Fatalf("скачивание: %q, %v", f.Data, err)
	}
	if _, err := c.DownloadFile(context.Background(), ref, 4); !errors.Is(err, bitrix.ErrFileTooLarge) {
		t.Errorf("файл больше предела — ожидался ErrFileTooLarge, получено %v", err)
	}
}

func TestQueueRejection_IsRateLimited(t *testing.T) {
	p := bitrixtest.NewServer(t)
	p.OnJSON("user.current", `{"ID":"1"}`)
	q, _ := limiter.New(limiter.Options{RPS: 0.001, MaxWait: 10 * time.Millisecond})
	c, err := bitrix.New(p.WebhookURL(), bitrix.Options{Limiter: q})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CurrentUser(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = c.CurrentUser(context.Background())
	var we *limiter.WaitError
	if !errors.Is(err, bitrix.ErrRateLimited) || !errors.As(err, &we) {
		t.Fatalf("ожидался отказ очереди, получено %v", err)
	}
	if n := len(p.Calls("user.current")); n != 1 {
		t.Errorf("отказ очереди не должен доходить до портала: %d вызовов", n)
	}
}
