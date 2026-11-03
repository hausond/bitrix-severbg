package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix/bitrixtest"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

const (
	videoToken   = "example-token-video-0001"
	parkingToken = "example-token-parking-0001"
	examplePass  = "example-pass-0001"
)

// syncBuffer — журнал шлюза для проверки, что в нём нет тел запросов.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	t      *testing.T
	portal *bitrixtest.Server
	store  *store.Store
	srv    *httptest.Server
	logs   *syncBuffer
}

type envOptions struct {
	mode        string
	rps         float64
	maxWait     time.Duration
	testObjects bool
	testSources map[int64]bool
	dealIDs     []int64
	readCats    []int64
}

func newEnv(t *testing.T, o envOptions) *env {
	t.Helper()
	if o.rps == 0 {
		o.rps, o.maxWait = 1000, time.Second
	}
	p := bitrixtest.NewServer(t)
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	q, err := limiter.New(limiter.Options{RPS: o.rps, Burst: 1, MaxWait: o.maxWait})
	if err != nil {
		t.Fatal(err)
	}
	client, err := bitrix.New(p.WebhookURL(), bitrix.Options{Limiter: q, Logger: log, RetryBaseDelay: time.Millisecond,
		RetryMaxDelay: time.Millisecond, MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "gw.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	auth, err := bearer.New(map[string]string{"video-access": videoToken, "parking": parkingToken})
	if err != nil {
		t.Fatal(err)
	}
	video, err := domain.NewPolicy("video-access", domain.PolicySpec{
		Operations: []string{"listDeals", "getDeal", "downloadDealFile", "getContact", "updateDealStage",
			"createDealComment", "sendDealEmail", "createDealTodo", "completeDealTodo", "listDealProductRows",
			"createTestContact", "createTestDeal", "deleteTestDeal"},
		Categories: []int64{5}, ReadCategories: o.readCats, TargetStages: []string{"C5:UC_10SFAP", "C5:FINAL_INVOICE"},
		WriteMode: o.mode, DealIDs: o.dealIDs,
		Email: domain.EmailSender{Address: "sender@example.com", Name: "УК Пример", ResponsibleID: 89},
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := httpapi.NewHandler(httpapi.Options{
		Portal: client, Store: st, Auth: auth, Policies: map[string]domain.Policy{"video-access": video},
		TestCategoryID: 5, TestObjects: o.testObjects, TestSourceDeals: o.testSources, MaxFileBytes: 1 << 20, MaxBodyBytes: 1 << 20,
		IdempotencyTTL: 24 * time.Hour, Metrics: metrics.New(), Logger: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e := &env{t: t, portal: p, store: st, srv: srv, logs: logs}
	e.dealStage("C5:NEW")
	p.OnJSON("crm.contact.get", `{"ID":"77","NAME":"Иван","LAST_NAME":"Пример","EMAIL":[{"ID":"1","VALUE":"resident@example.com","VALUE_TYPE":"WORK"}]}`)
	return e
}

func dealJSON(p *bitrixtest.Server, id, stage string) string {
	return `{"id":` + id + `,"title":"Заполнение CRM-формы \"example\"","categoryId":5,"stageId":"` + stage +
		`","assignedById":12,"currencyId":"RUB","createdTime":"2026-10-20T12:00:00+03:00","movedTime":"2026-10-21T09:30:00+03:00",` +
		`"contactIds":[77],"UF_CRM_CITY":"example-city","UF_CRM_PASSPORT":[` + p.FileValue(501, "examplesig1") + `]}`
}

// dealStage — crm.item.get отдаёт сделку 9001 на стадии stage.
func (e *env) dealStage(stage string) {
	e.portal.OnJSON("crm.item.get", `{"item":`+dealJSON(e.portal, "9001", stage)+`}`)
}

func (e *env) do(method, path, token, key string, body any) (*http.Response, []byte) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func code(t *testing.T, body []byte) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Code
}

func TestListDealsAndGetDeal_EndToEnd(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.portal.On("crm.item.list", func(_ int, params map[string]any) (int, string) {
		filter := params["filter"].(map[string]any)
		if filter["categoryId"] != float64(5) || filter["stageId"] != "C5:NEW" {
			t.Errorf("фильтр портала: %v", filter)
		}
		if params["start"] == float64(0) {
			return 200, `{"result":{"items":[` + dealJSON(e.portal, "9001", "C5:NEW") + `,` + dealJSON(e.portal, "9002", "C5:NEW") + `]},"next":2}`
		}
		return 200, `{"result":{"items":[` + dealJSON(e.portal, "9003", "C5:NEW") + `]}}`
	})
	resp, body := e.do("GET", "/v1/deals?category_id=5&stage_id=C5:NEW&limit=2&select=id,title,UF_CRM_PASSPORT", videoToken, "", nil)
	if resp.StatusCode != 200 || resp.Header.Get("X-Request-ID") == "" {
		t.Fatalf("статус %d, X-Request-ID %q: %s", resp.StatusCode, resp.Header.Get("X-Request-ID"), body)
	}
	var page struct {
		Items []struct {
			ID     int64                      `json:"id"`
			Fields map[string]json.RawMessage `json:"fields"`
			Files  []map[string]any           `json:"files"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &page); err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("страница: %s", body)
	}
	if _, ok := page.Items[0].Fields["UF_CRM_CITY"]; ok {
		t.Error("select не ограничил поля")
	}
	if got := string(page.Items[0].Fields["UF_CRM_PASSPORT"]); got != `[{"id":501}]` || len(page.Items[0].Files) != 1 {
		t.Errorf("файловое поле: %s, files %v", got, page.Items[0].Files)
	}
	if strings.Contains(string(body), bitrixtest.Token) || strings.Contains(string(body), "examplesig1") {
		t.Error("в ответе токен вебхука или подпись ссылки")
	}
	resp, body = e.do("GET", "/v1/deals?category_id=5&stage_id=C5:NEW&limit=2&cursor="+page.NextCursor, videoToken, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"id":9003`) || strings.Contains(string(body), "next_cursor") {
		t.Fatalf("страница 2: %d %s", resp.StatusCode, body)
	}

	resp, body = e.do("GET", "/v1/deals/9001", videoToken, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"moved_at":"2026-10-21T06:30:00Z"`) {
		t.Fatalf("getDeal: %d %s", resp.StatusCode, body)
	}
}

func TestListDeals_ForbiddenCategoryAndOperation(t *testing.T) {
	e := newEnv(t, envOptions{})
	resp, body := e.do("GET", "/v1/deals?category_id=1", videoToken, "", nil)
	if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
		t.Errorf("чужая воронка: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("GET", "/v1/categories", videoToken, "", nil)
	if resp.StatusCode != 403 {
		t.Errorf("эндпоинт вне политики: %d %s", resp.StatusCode, body)
	}
	resp, _ = e.do("GET", "/v1/deals", parkingToken, "", nil)
	if resp.StatusCode != 403 {
		t.Errorf("вызывающий без политики: %d", resp.StatusCode)
	}
	if n := len(e.portal.Calls("")); n != 0 {
		t.Errorf("отказ защиты не должен доходить до портала: %d вызовов", n)
	}
}

func TestReadCategories_ReadOnly(t *testing.T) {
	e := newEnv(t, envOptions{mode: "all", readCats: []int64{1}})
	e.portal.OnJSON("crm.item.get", `{"item":`+strings.Replace(dealJSON(e.portal, "9001", "C1:WON"),
		`"categoryId":5`, `"categoryId":1`, 1)+`}`)
	e.portal.OnJSON("crm.item.list", `{"items":[]}`)
	e.portal.OnJSON("crm.deal.productrows.get", `[{"PRODUCT_NAME":"Пропуск example","PRICE":1500,"QUANTITY":1}]`)
	e.portal.OnJSON("crm.item.update", `{"item":{"id":9001}}`)

	for _, path := range []string{"/v1/deals?category_id=1", "/v1/deals/9001", "/v1/deals/9001/product-rows"} {
		if resp, body := e.do("GET", path, videoToken, "", nil); resp.StatusCode != 200 {
			t.Errorf("чтение %s: %d %s", path, resp.StatusCode, body)
		}
	}
	resp, body := e.do("GET", "/v1/deals?category_id=3", videoToken, "", nil)
	if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
		t.Errorf("воронка вне политики: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
	if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
		t.Errorf("запись в воронку только для чтения: %d %s", resp.StatusCode, body)
	}
	if n := len(e.portal.Calls("crm.item.update")); n != 0 {
		t.Errorf("запись в воронку только для чтения дошла до портала (%d)", n)
	}
}

func TestAuth_Required(t *testing.T) {
	e := newEnv(t, envOptions{})
	for _, token := range []string{"", "example-token-wrong-0001"} {
		resp, body := e.do("GET", "/v1/deals", token, "", nil)
		if resp.StatusCode != 401 || code(t, body) != "unauthorized" {
			t.Errorf("токен %q: %d %s", token, resp.StatusCode, body)
		}
	}
	resp, _ := e.do("GET", "/healthz", "", "", nil)
	if resp.StatusCode != 200 {
		t.Errorf("/healthz без токена: %d", resp.StatusCode)
	}
	resp, body := e.do("GET", "/readyz", "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"name":"db"`) {
		t.Errorf("/readyz: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("GET", "/metrics", "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "bitrix_gw_http_requests_total") {
		t.Errorf("/metrics: %d %s", resp.StatusCode, body)
	}
}

func stageBody(stage string) map[string]string { return map[string]string{"stage_id": stage} }

func TestUpdateStage_ForbiddenByWriteMode(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		e := newEnv(t, envOptions{mode: mode})
		resp, body := e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
		if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
			t.Errorf("режим %q: %d %s", mode, resp.StatusCode, body)
		}
		if n := len(e.portal.Calls("crm.item.update")); n != 0 {
			t.Errorf("режим %q: запись дошла до портала (%d)", mode, n)
		}
	}
}

func TestUpdateStage_TestObjectsOnlyRegistered(t *testing.T) {
	e := newEnv(t, envOptions{mode: "test_objects"})
	e.portal.OnJSON("crm.item.update", `{"item":{"id":9001}}`)
	resp, body := e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
	if resp.StatusCode != 403 || len(e.portal.Calls("crm.item.update")) != 0 {
		t.Fatalf("сделка вне реестра: %d %s", resp.StatusCode, body)
	}
	if err := e.store.AddTestObject(context.Background(), store.KindDeal, 9001, "video-access"); err != nil {
		t.Fatal(err)
	}
	resp, body = e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
	if resp.StatusCode != 200 || len(e.portal.Calls("crm.item.update")) != 1 {
		t.Fatalf("сделка из реестра: %d %s", resp.StatusCode, body)
	}
	resp, _ = e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:2", stageBody("C5:WON"))
	if resp.StatusCode != 403 {
		t.Errorf("стадия вне политики: %d", resp.StatusCode)
	}
}

func TestWrites_DealIDsWhitelist(t *testing.T) {
	e := newEnv(t, envOptions{mode: "all", dealIDs: []int64{9001}})
	e.portal.OnJSON("crm.item.update", `{"item":{"id":9001}}`)
	e.portal.OnJSON("crm.timeline.comment.add", `701`)
	for _, w := range []struct {
		method, path, key string
		body              any
	}{
		{"PATCH", "/v1/deals/9002/stage", "video-access:deal:9002:moving_stage:1", stageBody("C5:UC_10SFAP")},
		{"POST", "/v1/deals/9002/comments", "video-access:deal:9002:commenting:1", map[string]string{"text": "текст example"}},
		{"POST", "/v1/deals/9002/emails", "video-access:deal:9002:emailing:1",
			map[string]any{"to": "resident@example.com", "contact_id": 77, "subject": "example", "html": "example"}},
		{"POST", "/v1/deals/9002/todos", "video-access:deal:9002:todo:1",
			map[string]any{"title": "example", "deadline": "2026-11-03T09:00:00Z"}},
		{"POST", "/v1/deals/9002/todos/55/complete", "video-access:deal:9002:todo-done:1", nil},
	} {
		resp, body := e.do(w.method, w.path, videoToken, w.key, w.body)
		if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
			t.Errorf("%s %s: %d %s", w.method, w.path, resp.StatusCode, body)
		}
	}
	if n := len(e.portal.Calls("")); n != 0 {
		t.Errorf("сделка вне deal_ids: обращений к порталу %d, ожидалось 0", n)
	}
	resp, body := e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
	if resp.StatusCode != 200 || len(e.portal.Calls("crm.item.update")) != 1 {
		t.Errorf("сделка из deal_ids: %d %s", resp.StatusCode, body)
	}
	// Отказ не занимает ключ: после добавления сделки в список тот же ключ сработал бы.
	resp, _ = e.do("PATCH", "/v1/deals/9002/stage", videoToken, "video-access:deal:9002:moving_stage:1", stageBody("C5:UC_10SFAP"))
	if resp.StatusCode != 403 {
		t.Errorf("повтор вне списка: %d", resp.StatusCode)
	}
}

func TestUpdateStage_AmbiguousOutcome(t *testing.T) {
	t.Run("verified_after_error", func(t *testing.T) {
		e := newEnv(t, envOptions{mode: "all"})
		e.portal.On("crm.item.update", func(int, map[string]any) (int, string) {
			e.dealStage("C5:UC_10SFAP") // запись прошла, а ответ потерялся
			return 502, "<html>bad gateway</html>"
		})
		resp, body := e.do("PATCH", "/v1/deals/9001/stage", videoToken, "video-access:deal:9001:moving_stage:1", stageBody("C5:UC_10SFAP"))
		if resp.StatusCode != 200 || !strings.Contains(string(body), `"verified_after_error":true`) {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	})
	t.Run("mismatch_is_outcome_unknown", func(t *testing.T) {
		e := newEnv(t, envOptions{mode: "all"})
		e.portal.On("crm.item.update", func(int, map[string]any) (int, string) {
			return 500, `{"error":"INTERNAL_SERVER_ERROR","error_description":"oops"}`
		})
		key := "video-access:deal:9001:moving_stage:1"
		resp, body := e.do("PATCH", "/v1/deals/9001/stage", videoToken, key, stageBody("C5:UC_10SFAP"))
		if resp.StatusCode != 504 || code(t, body) != "outcome_unknown" {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		resp, body = e.do("PATCH", "/v1/deals/9001/stage", videoToken, key, stageBody("C5:UC_10SFAP"))
		if resp.StatusCode != 504 || len(e.portal.Calls("crm.item.update")) != 1 {
			t.Errorf("повтор с тем же ключом не должен писать снова: %d %s, записей %d",
				resp.StatusCode, body, len(e.portal.Calls("crm.item.update")))
		}
	})
}

func TestIdempotency_ReplayAndConflict(t *testing.T) {
	e := newEnv(t, envOptions{mode: "all"})
	e.portal.OnJSON("crm.timeline.comment.add", `701`)
	key := "video-access:deal:9001:commenting:1"
	resp, first := e.do("POST", "/v1/deals/9001/comments", videoToken, key, map[string]string{"text": "текст example"})
	if resp.StatusCode != 201 {
		t.Fatalf("%d %s", resp.StatusCode, first)
	}
	resp, again := e.do("POST", "/v1/deals/9001/comments", videoToken, key, map[string]string{"text": "текст example"})
	if resp.StatusCode != 201 || string(again) != string(first) || len(e.portal.Calls("crm.timeline.comment.add")) != 1 {
		t.Errorf("повтор: %d %s, вызовов %d", resp.StatusCode, again, len(e.portal.Calls("crm.timeline.comment.add")))
	}
	resp, body := e.do("POST", "/v1/deals/9001/comments", videoToken, key, map[string]string{"text": "другой текст"})
	if resp.StatusCode != 409 || code(t, body) != "conflict" {
		t.Errorf("другое тело: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("POST", "/v1/deals/9001/comments", videoToken, "", map[string]string{"text": "x"})
	if resp.StatusCode != 400 {
		t.Errorf("без ключа: %d %s", resp.StatusCode, body)
	}
}

func TestSendEmail_LogsHaveNoBodiesPasswordOrWebhook(t *testing.T) {
	e := newEnv(t, envOptions{mode: "all"})
	var sent map[string]any
	e.portal.On("crm.activity.add", func(_ int, params map[string]any) (int, string) {
		sent = params["fields"].(map[string]any)
		return 200, `{"result":8801}`
	})
	email := map[string]any{"contact_id": 77, "to": "resident@example.com", "subject": "Доступ example",
		"html": "Логин: TEST1_kv1<br>Пароль: " + examplePass}
	resp, body := e.do("POST", "/v1/deals/9001/emails", videoToken, "video-access:deal:9001:emailing:1", email)
	if resp.StatusCode != 201 || !strings.Contains(string(body), `"activity_id":8801`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	settings := sent["SETTINGS"].(map[string]any)
	if settings["MESSAGE_FROM"] != "УК Пример <sender@example.com>" || sent["RESPONSIBLE_ID"] != float64(89) ||
		settings["DISABLE_SENDING_MESSAGE_COPY"] != "Y" {
		t.Errorf("отправитель и ответственный — из политики: %v, %v", settings, sent["RESPONSIBLE_ID"])
	}
	logs := e.logs.String()
	for _, secret := range []string{examplePass, "resident@example.com", "Доступ example", bitrixtest.Token, videoToken} {
		if strings.Contains(logs, secret) {
			t.Errorf("в журнале шлюза %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, `"msg":"запрос обработан"`) || !strings.Contains(logs, `"caller":"video-access"`) {
		t.Errorf("нет записи журнала запросов:\n%s", logs)
	}

	email["to"] = "other@example.com"
	resp, body = e.do("POST", "/v1/deals/9001/emails", videoToken, "video-access:deal:9001:emailing:2", email)
	if resp.StatusCode != 403 {
		t.Errorf("адрес не из контакта: %d %s", resp.StatusCode, body)
	}
}

func TestRateLimited_RetryAfter(t *testing.T) {
	e := newEnv(t, envOptions{rps: 0.01, maxWait: 50 * time.Millisecond})
	e.do("GET", "/v1/deals/9001", videoToken, "", nil)
	resp, body := e.do("GET", "/v1/deals/9001", videoToken, "", nil)
	if resp.StatusCode != 429 || code(t, body) != "upstream_rate_limited" || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("%d %s, Retry-After %q", resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}
}

func TestProductRows_MoneyAsString(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.portal.OnJSON("crm.deal.productrows.get", `[{"PRODUCT_NAME":"Пропуск example","PRICE":1500.5,"QUANTITY":2}]`)
	resp, body := e.do("GET", "/v1/deals/9001/product-rows", videoToken, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"price":"1500.50"`) || !strings.Contains(string(body), `"currency":"RUB"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestDownloadDealFile(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.portal.File("examplesig1", []byte("example-scan-bytes"))
	resp, body := e.do("GET", "/v1/deals/9001/files/501?field=UF_CRM_PASSPORT", videoToken, "", nil)
	if resp.StatusCode != 200 || string(body) != "example-scan-bytes" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment; filename*=UTF-8''") {
		t.Fatalf("%d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	resp, body = e.do("GET", "/v1/deals/9001/files/999?field=UF_CRM_PASSPORT", videoToken, "", nil)
	if resp.StatusCode != 404 || code(t, body) != "file_not_found" {
		t.Errorf("нет файла: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(e.logs.String(), "example-scan") {
		t.Error("имя или содержимое файла в журнале")
	}
}

func TestTestObjects_Guards(t *testing.T) {
	e := newEnv(t, envOptions{mode: "test_objects"})
	contact := map[string]any{"name": "Тест", "last_name": "Пример", "email": "test@example.com"}
	resp, _ := e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:1", contact)
	if resp.StatusCode != 403 {
		t.Errorf("тестовые объекты выключены: %d", resp.StatusCode)
	}
	e = newEnv(t, envOptions{mode: "test_objects", testObjects: true})
	e.portal.OnJSON("crm.contact.add", `78`)
	e.portal.OnJSON("crm.item.add", `{"item":{"id":9100}}`)
	e.portal.OnJSON("crm.item.delete", `true`)
	resp, body := e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:1", contact)
	if resp.StatusCode != 201 || !strings.Contains(string(body), `"id":78`) {
		t.Fatalf("создание контакта: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("POST", "/v1/test/deals", videoToken, "video-access:test:deal:1",
		map[string]any{"fields": map[string]any{"title": "Тест example", "contactIds": []int{77}}})
	if resp.StatusCode != 403 {
		t.Errorf("контакт не из реестра: %d %s", resp.StatusCode, body)
	}
	resp, body = e.do("POST", "/v1/test/deals", videoToken, "video-access:test:deal:2",
		map[string]any{"fields": map[string]any{"title": "Тест example", "contactIds": []int{78}}})
	if resp.StatusCode != 201 {
		t.Fatalf("создание сделки: %d %s", resp.StatusCode, body)
	}
	if calls := e.portal.Calls("crm.item.add"); len(calls) != 1 ||
		calls[0].Params["fields"].(map[string]any)["categoryId"] != float64(5) {
		t.Errorf("сделка — в тестовой воронке: %+v", calls)
	}
	resp, _ = e.do("DELETE", "/v1/test/deals/9001", videoToken, "video-access:test:deal:9001:delete", nil)
	if resp.StatusCode != 403 || len(e.portal.Calls("crm.item.delete")) != 0 {
		t.Errorf("удаление сделки вне реестра: %d", resp.StatusCode)
	}
	resp, _ = e.do("DELETE", "/v1/test/deals/9100", videoToken, "video-access:test:deal:9100:delete", nil)
	if resp.StatusCode != 204 {
		t.Errorf("удаление тестовой сделки: %d", resp.StatusCode)
	}
}

func TestValidation(t *testing.T) {
	e := newEnv(t, envOptions{})
	for _, path := range []string{"/v1/deals?limit=0", "/v1/deals?limit=501", "/v1/deals?stage_id=C5%20NEW",
		"/v1/deals?cursor=@@@", "/v1/deals/abc"} {
		resp, body := e.do("GET", path, videoToken, "", nil)
		if resp.StatusCode != 400 || code(t, body) != "validation_failed" {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
}

func TestTestDeals_CopyFilesOnlyFromSourceDeals(t *testing.T) {
	e := newEnv(t, envOptions{mode: "test_objects", testObjects: true, testSources: map[int64]bool{9001: true}})
	e.portal.File("examplesig1", []byte("example-scan-bytes"))
	e.portal.OnJSON("crm.item.fields", `{"fields":{"UF_CRM_PASSPORT":{"type":"file","isMultiple":true},`+
		`"UF_CRM_EGRN":{"type":"file","isMultiple":false}}}`)
	e.portal.OnJSON("crm.item.add", `{"item":{"id":9100}}`)
	copyFrom := func(deal int64) map[string]any {
		return map[string]any{"fields": map[string]any{"title": "Тест example"},
			"copy_files": []map[string]any{{"field": "UF_CRM_PASSPORT", "source_deal_id": deal, "name_prefix": "passport"}}}
	}
	resp, body := e.do("POST", "/v1/test/deals", videoToken, "video-access:test:deal:copy-other", copyFrom(9002))
	if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
		t.Fatalf("источник не из списка: %d %s", resp.StatusCode, body)
	}
	if n := len(e.portal.Calls("crm.item.get")) + len(e.portal.Calls("crm.controller.item.getFile")); n != 0 {
		t.Errorf("до отказа защиты было %d обращений к порталу", n)
	}
	resp, body = e.do("POST", "/v1/test/deals", videoToken, "video-access:test:deal:copy-ok", copyFrom(9001))
	if resp.StatusCode != 201 {
		t.Fatalf("копия из сделки-источника: %d %s", resp.StatusCode, body)
	}
	calls := e.portal.Calls("crm.item.add")
	if len(calls) != 1 {
		t.Fatalf("crm.item.add: %d вызовов", len(calls))
	}
	files, _ := calls[0].Params["fields"].(map[string]any)["UF_CRM_PASSPORT"].([]any)
	if len(files) != 1 {
		t.Fatalf("файлы поля: %#v", calls[0].Params["fields"])
	}
	pair, _ := files[0].([]any)
	want := base64.StdEncoding.EncodeToString([]byte("example-scan-bytes"))
	if len(pair) != 2 || pair[0] != "passport-1.jpg" || pair[1] != want {
		t.Errorf("файл: %#v", pair)
	}
	logs := e.logs.String()
	if strings.Contains(logs, "example-scan") || strings.Contains(logs, want) {
		t.Error("имя или содержимое файла в журнале")
	}
}

func TestFileExt(t *testing.T) {
	cases := map[[2]string]string{
		{"Иванов.PDF", ""}: ".pdf", {"", "application/pdf"}: ".pdf", {"x", "image/png; q=1"}: ".png", {"", ""}: ".jpg",
		{"scan.jpeg", "image/jpeg"}: ".jpeg", {"a.tar.gz.exe!", "image/jpeg"}: ".jpg",
	}
	for in, want := range cases {
		if got := httpapi.FileExt(in[0], in[1]); got != want {
			t.Errorf("fileExt(%q,%q) = %q, ожидалось %q", in[0], in[1], got, want)
		}
	}
}

func TestTestContacts_CopyNameOnlyFromSourceDeals(t *testing.T) {
	e := newEnv(t, envOptions{mode: "test_objects", testObjects: true, testSources: map[int64]bool{9001: true}})
	e.portal.OnJSON("crm.contact.add", `78`)
	copyFrom := func(deal int64) map[string]any {
		return map[string]any{"copy_name_from_deal_id": deal, "email": "user@example.com"}
	}
	resp, body := e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:other", copyFrom(9002))
	if resp.StatusCode != 403 || code(t, body) != "forbidden_by_guard" {
		t.Fatalf("источник не из списка: %d %s", resp.StatusCode, body)
	}
	if n := len(e.portal.Calls("crm.item.get")) + len(e.portal.Calls("crm.contact.get")); n != 0 {
		t.Errorf("до отказа защиты было %d обращений к порталу", n)
	}
	withName := copyFrom(9001)
	withName["name"] = "Тест"
	resp, _ = e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:both", withName)
	if resp.StatusCode != 400 {
		t.Errorf("ФИО и копия одновременно: %d", resp.StatusCode)
	}
	resp, _ = e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:noname",
		map[string]any{"email": "user@example.com"})
	if resp.StatusCode != 400 {
		t.Errorf("без ФИО и без копии: %d", resp.StatusCode)
	}
	resp, body = e.do("POST", "/v1/test/contacts", videoToken, "video-access:test:contact:copy", copyFrom(9001))
	if resp.StatusCode != 201 {
		t.Fatalf("копия ФИО: %d %s", resp.StatusCode, body)
	}
	calls := e.portal.Calls("crm.contact.add")
	if len(calls) != 1 {
		t.Fatalf("crm.contact.add: %d вызовов", len(calls))
	}
	f, _ := calls[0].Params["fields"].(map[string]any)
	if f["NAME"] != "Иван" || f["LAST_NAME"] != "Пример" {
		t.Errorf("ФИО не с контакта сделки-источника: %#v", f)
	}
	if logs := e.logs.String(); strings.Contains(logs, "Иван") || strings.Contains(logs, "Пример") {
		t.Error("ФИО в журнале")
	}
	if strings.Contains(string(body), "Иван") {
		t.Error("ФИО в ответе")
	}
}
