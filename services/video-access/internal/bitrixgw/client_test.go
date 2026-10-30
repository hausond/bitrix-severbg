package bitrixgw

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

const testToken = "example-token-video-0001"

// fakeGateway — мок bitrix-gateway: ответы по пути, учёт запросов.
type fakeGateway struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []*http.Request
	bodys []string
	route map[string]func(n int, r *http.Request, body string) (int, string)
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{t: t, route: map[string]func(int, *http.Request, string) (int, string){}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"x","status":401,"code":"unauthorized"}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		g.mu.Lock()
		g.reqs = append(g.reqs, r)
		g.bodys = append(g.bodys, string(b))
		n := 0
		for _, q := range g.reqs {
			if q.Method+" "+q.URL.Path == key {
				n++
			}
		}
		h := g.route[key]
		g.mu.Unlock()
		if h == nil {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"x","status":404,"code":"deal_not_found"}`)
			return
		}
		status, resp := h(n, r, string(b))
		if status >= 400 {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		if status == 429 {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) on(method, path string, h func(n int, r *http.Request, body string) (int, string)) {
	g.route[method+" "+path] = h
}

func (g *fakeGateway) count(method, path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, r := range g.reqs {
		if r.Method == method && r.URL.Path == path {
			n++
		}
	}
	return n
}

func newTestClient(t *testing.T, g *fakeGateway) *Client {
	t.Helper()
	c, err := New(Options{BaseURL: g.srv.URL, Token: testToken, RetryBaseDelay: time.Millisecond, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const gwDeal = `{"id":9001,"title":"Заполнение CRM-формы \"example\"","category_id":5,"stage_id":"C5:NEW","assignee_id":12,` +
	`"created_at":"2026-10-20T09:00:00Z","moved_at":"2026-10-21T06:30:00Z","contact_ids":[77],` +
	`"files":[{"id":501,"field":"UF_CRM_PASSPORT"}],` +
	`"fields":{"id":9001,"title":"Заполнение CRM-формы \"example\"","stageId":"C5:NEW","opportunity":1500.5,` +
	`"currencyId":"RUB","createdTime":"2026-10-20T12:00:00+03:00","movedTime":"2026-10-21T09:30:00+03:00",` +
	`"UF_CRM_FLAT":"12","UF_CRM_PASSPORT":[{"id":501}]}}`

func TestNew_Validation(t *testing.T) {
	for _, o := range []Options{
		{BaseURL: "", Token: testToken},
		{BaseURL: "ftp://x", Token: testToken},
		{BaseURL: "http://127.0.0.1:8083", Token: " "},
	} {
		if _, err := New(o); err == nil || strings.Contains(err.Error(), testToken) {
			t.Errorf("%+v: ожидалась ошибка без токена в тексте, получено %v", o.BaseURL, err)
		}
	}
}

func TestListDeals_PagesAndMapsLikeDirectClient(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET", "/v1/deals", func(n int, r *http.Request, _ string) (int, string) {
		q := r.URL.Query()
		if q.Get("category_id") != "5" || q.Get("order") != "id_desc" || q.Get("limit") != "500" ||
			strings.Join(q["stage_id"], ",") != "C5:WON,C5:FINAL_INVOICE" || q.Get("select") != "id,title,movedTime" {
			t.Errorf("параметры: %v", q)
		}
		if n == 1 {
			return 200, `{"items":[` + gwDeal + `],"next_cursor":"c2"}`
		}
		if q.Get("cursor") != "c2" {
			t.Errorf("курсор второй страницы: %q", q.Get("cursor"))
		}
		return 200, `{"items":[` + strings.Replace(gwDeal, `"id":9001`, `"id":9002`, 1) + `]}`
	})
	c := newTestClient(t, g)
	cat := int64(5)
	var got []bitrix.Deal
	err := c.ListDeals(context.Background(), bitrix.DealQuery{CategoryID: &cat, StageIDs: []string{"C5:WON", "C5:FINAL_INVOICE"},
		Select: []string{"id", "title", "movedTime"}, NewestFirst: true}, func(d bitrix.Deal) bool {
		got = append(got, d)
		return true
	})
	if err != nil || len(got) != 2 {
		t.Fatalf("сделок %d, err %v", len(got), err)
	}
	d := got[0]
	if d.ID != 9001 || d.CategoryID != 5 || d.StageID != "C5:NEW" || d.AssignedByID != 12 || d.CurrencyID != "RUB" ||
		d.Opportunity != 1500.5 || d.CreatedTime != "2026-10-20T12:00:00+03:00" || d.MovedTime != "2026-10-21T09:30:00+03:00" ||
		len(d.ContactIDs) != 1 || d.ContactIDs[0] != 77 {
		t.Errorf("сделка: %+v", d)
	}
	if string(d.Fields["UF_CRM_FLAT"]) != `"12"` {
		t.Errorf("сырое значение поля изменено: %s", d.Fields["UF_CRM_FLAT"])
	}
	files := bitrix.DealFiles(d, "UF_CRM_PASSPORT")
	if len(files) != 1 || files[0].ID != 501 {
		t.Fatalf("файлы сделки: %v", files)
	}
}

func TestListDeals_StopsWhenVisitReturnsFalse(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET", "/v1/deals", func(int, *http.Request, string) (int, string) {
		return 200, `{"items":[` + gwDeal + `],"next_cursor":"c2"}`
	})
	err := newTestClient(t, g).ListDeals(context.Background(), bitrix.DealQuery{IDs: []int64{9001}},
		func(bitrix.Deal) bool { return false })
	if err != nil || g.count("GET", "/v1/deals") != 1 {
		t.Errorf("остановка обхода: err %v, запросов %d", err, g.count("GET", "/v1/deals"))
	}
}

func TestRead_RetriesRateLimitAndUnavailable(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET", "/v1/contacts/77", func(n int, _ *http.Request, _ string) (int, string) {
		switch n {
		case 1:
			return 429, `{"type":"about:blank","title":"x","status":429,"code":"upstream_rate_limited"}`
		case 2:
			return 502, `{"type":"about:blank","title":"x","status":502,"code":"upstream_unavailable"}`
		}
		return 200, `{"id":77,"name":"Иван","emails":[{"id":1,"value":"resident@example.com"}],"phones":[]}`
	})
	c, err := newTestClient(t, g).GetContact(context.Background(), 77)
	if err != nil || c.Name != "Иван" || len(c.Emails) != 1 || g.count("GET", "/v1/contacts/77") != 3 {
		t.Fatalf("контакт %+v, err %v, запросов %d", c, err, g.count("GET", "/v1/contacts/77"))
	}
}

func TestErrors_MappedToBitrixErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		check  func(error) bool
	}{
		{404, "contact_not_found", func(err error) bool { return errors.Is(err, bitrix.ErrNotFound) }},
		{403, "forbidden_by_guard", func(err error) bool { return errors.Is(err, bitrix.ErrMethodNotAllowed) }},
		{401, "unauthorized", func(err error) bool { return errors.Is(err, bitrix.ErrUnauthorized) }},
		{400, "validation_failed", func(err error) bool { return errors.Is(err, bitrix.ErrBadRequest) }},
		{502, "upstream_unavailable", func(err error) bool {
			var be *bitrix.Error
			return errors.As(err, &be) && be.Retryable()
		}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			g := newFakeGateway(t)
			g.on("GET", "/v1/contacts/77", func(int, *http.Request, string) (int, string) {
				return tc.status, `{"type":"about:blank","title":"x","status":0,"code":"` + tc.code + `"}`
			})
			_, err := newTestClient(t, g).GetContact(context.Background(), 77)
			if !tc.check(err) {
				t.Errorf("ошибка %v не того вида", err)
			}
		})
	}
}

func TestWrites_IdempotencyKeyAndOutcomeUnknown(t *testing.T) {
	g := newFakeGateway(t)
	var keys []string
	g.on("PATCH", "/v1/deals/9001/stage", func(n int, r *http.Request, _ string) (int, string) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if n == 1 {
			return 200, `{"deal_id":9001,"stage_id":"C5:UC_10SFAP","verified_after_error":false}`
		}
		return 504, `{"type":"about:blank","title":"x","status":504,"code":"outcome_unknown"}`
	})
	c := newTestClient(t, g)
	ctx := actions.WithOperation(context.Background(), "moving_stage", 2)
	if err := c.MoveStage(ctx, 9001, "C5:UC_10SFAP"); err != nil {
		t.Fatal(err)
	}
	err := c.MoveStage(ctx, 9001, "C5:UC_10SFAP")
	if !errors.Is(err, bitrix.ErrOutcomeUnknown) {
		t.Fatalf("504 — ожидался ErrOutcomeUnknown, получено %v", err)
	}
	if g.count("PATCH", "/v1/deals/9001/stage") != 2 {
		t.Errorf("запись не должна повторяться адаптером: %d", g.count("PATCH", "/v1/deals/9001/stage"))
	}
	if keys[0] != "video-access:deal:9001:move-stage:moving_stage.2" || keys[0] != keys[1] {
		t.Errorf("ключи идемпотентности: %v", keys)
	}
	noOp := idempotencyKey(context.Background(), 9001, "comment", map[string]string{"text": "a"})
	if !strings.HasPrefix(noOp, "video-access:deal:9001:comment:h") ||
		noOp == idempotencyKey(context.Background(), 9001, "comment", map[string]string{"text": "b"}) {
		t.Errorf("ключ без метки автомата: %q", noOp)
	}
}

func TestSendEmail_ForbiddenIsNotApplied(t *testing.T) {
	g := newFakeGateway(t)
	g.on("POST", "/v1/deals/9001/emails", func(_ int, _ *http.Request, body string) (int, string) {
		var m map[string]any
		_ = json.Unmarshal([]byte(body), &m)
		if _, ok := m["from"]; ok {
			t.Error("отправителя задаёт политика шлюза, в запросе его быть не должно")
		}
		return 403, `{"type":"about:blank","title":"x","status":403,"code":"forbidden_by_guard","detail":"запись выключена (режим off)"}`
	})
	crm := actions.LiveCRM{W: newTestClient(t, g), From: "УК Пример <sender@example.com>", ResponsibleID: 89, Log: discardLogger()}
	err := crm.SendEmail(context.Background(), actions.Email{DealID: 9001, ContactID: 77, To: "resident@example.com",
		Subject: "Тема example", Body: "Код доступа: example-pass-0001"})
	if !errors.Is(err, actions.ErrNotApplied) {
		t.Fatalf("отказ защиты шлюза — запись точно не выполнена (ErrNotApplied), получено %v", err)
	}
}

func TestWrite_TransportErrorIsOutcomeUnknown(t *testing.T) {
	g := newFakeGateway(t)
	url := g.srv.URL
	g.srv.Close()
	c, err := New(Options{BaseURL: url, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.AddTimelineComment(context.Background(), 9001, "текст example")
	if !errors.Is(err, bitrix.ErrOutcomeUnknown) || strings.Contains(err.Error(), url) {
		t.Fatalf("сеть при записи — ErrOutcomeUnknown без адреса, получено %v", err)
	}
}

func TestDownloadFile(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET", "/v1/deals", func(int, *http.Request, string) (int, string) { return 200, `{"items":[` + gwDeal + `]}` })
	g.on("GET", "/v1/deals/9001/files/501", func(_ int, r *http.Request, _ string) (int, string) {
		if r.URL.Query().Get("field") != "UF_CRM_PASSPORT" {
			t.Errorf("field: %q", r.URL.Query().Get("field"))
		}
		return 200, "example-scan-bytes"
	})
	c := newTestClient(t, g)
	var d bitrix.Deal
	_ = c.ListDeals(context.Background(), bitrix.DealQuery{IDs: []int64{9001}}, func(x bitrix.Deal) bool { d = x; return false })
	ref := bitrix.DealFiles(d, "UF_CRM_PASSPORT")[0]
	f, err := c.DownloadFile(context.Background(), ref, 1<<20)
	if err != nil || string(f.Data) != "example-scan-bytes" {
		t.Fatalf("файл %q, err %v", f.Data, err)
	}
	if _, err := c.DownloadFile(context.Background(), ref, 4); !errors.Is(err, bitrix.ErrFileTooLarge) {
		t.Errorf("больше предела — ожидался ErrFileTooLarge, получено %v", err)
	}
}

func TestCatalog(t *testing.T) {
	g := newFakeGateway(t)
	g.on("GET", "/v1/categories/5/stages", func(int, *http.Request, string) (int, string) {
		return 200, `{"items":[{"stage_id":"C5:NEW","name":"Новая","sort":10,"semantics":"in_progress","category_id":5},` +
			`{"stage_id":"C5:WON","name":"Успех","sort":20,"semantics":"success","category_id":5}]}`
	})
	g.on("GET", "/v1/deal-fields", func(int, *http.Request, string) (int, string) {
		return 200, `{"items":[{"code":"UF_CRM_FLAT","upper_name":"UF_CRM_FLAT","type":"string","title":"Квартира",` +
			`"is_multiple":false,"is_required":false,"is_read_only":false}]}`
	})
	c := newTestClient(t, g)
	stages, err := c.ListStages(context.Background(), 5)
	if err != nil || len(stages) != 2 || stages[1].Semantics != "S" || stages[0].Semantics != "" {
		t.Errorf("стадии %+v, err %v", stages, err)
	}
	fields, err := c.DealFields(context.Background())
	if err != nil || len(fields) != 1 || fields[0].Title != "Квартира" {
		t.Errorf("поля %+v, err %v", fields, err)
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
