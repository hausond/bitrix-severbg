package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSecret = "topsecrettoken123"

// fakePortal — httptest-мок портала: отвечает по имени метода из URL
// и запоминает все запросы.
type fakePortal struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []fakeCall
	handlers map[string]func(n int, params map[string]any) (status int, body string)
}

type fakeCall struct {
	Method string
	Params map[string]any
}

func newFakePortal(t *testing.T) *fakePortal {
	t.Helper()
	p := &fakePortal{t: t, handlers: map[string]func(int, map[string]any) (int, string){}}
	p.srv = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePortal) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/rest/1/"+testSecret+"/") {
		http.Error(w, `{"error":"INVALID_CREDENTIALS","error_description":"bad webhook"}`, http.StatusUnauthorized)
		return
	}
	method := strings.TrimSuffix(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], ".json")
	body, _ := io.ReadAll(r.Body)
	var params map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &params); err != nil {
			p.t.Errorf("тело запроса не JSON: %v", err)
		}
	}

	p.mu.Lock()
	p.calls = append(p.calls, fakeCall{Method: method, Params: params})
	n := 0
	for _, c := range p.calls {
		if c.Method == method {
			n++
		}
	}
	h := p.handlers[method]
	p.mu.Unlock()

	if h == nil {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"ERROR_METHOD_NOT_FOUND","error_description":"Method not found!"}`)
		return
	}
	status, resp := h(n, params)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, resp)
}

// on задаёт фиксированный ответ 200 на метод.
func (p *fakePortal) on(method, body string) {
	p.handlers[method] = func(int, map[string]any) (int, string) { return http.StatusOK, body }
}

func (p *fakePortal) callsTo(method string) []fakeCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []fakeCall
	for _, c := range p.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (p *fakePortal) totalCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *fakePortal) webhookURL() string {
	return p.srv.URL + "/rest/1/" + testSecret + "/"
}

func testOptions() Options {
	return Options{
		RateLimitRPS:   1000,
		RateLimitBurst: 100,
		MaxAttempts:    4,
		RetryBaseDelay: time.Millisecond,
		RetryMaxDelay:  5 * time.Millisecond,
		RequestTimeout: 5 * time.Second,
		Logger:         discardLogger(),
	}
}

func newTestClient(t *testing.T, p *fakePortal) *Client {
	t.Helper()
	c, err := New(p.webhookURL(), testOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestIsMethodAllowed(t *testing.T) {
	allowed := []string{"crm.category.list", "crm.status.list", "crm.item.fields", "crm.item.list",
		"crm.contact.get", "user.get", "CRM.ITEM.LIST", " crm.item.list.json", "crm.activity.list", "crm.stagehistory.list"}
	for _, m := range allowed {
		if !IsMethodAllowed(m) {
			t.Errorf("%q должен быть разрешён", m)
		}
	}
	denied := []string{"crm.deal.add", "crm.deal.update", "crm.deal.delete", "crm.item.add", "crm.item.update",
		"crm.item.delete", "crm.contact.update", "crm.activity.add", "crm.activity.update", "crm.activity.delete", "bizproc.workflow.start",
		"batch", "crm.deal.list", "user.update", "", "crm.item.list.update"}
	for _, m := range denied {
		if IsMethodAllowed(m) {
			t.Errorf("%q должен быть запрещён", m)
		}
	}
}

func TestCallRejectsNonWhitelistedMethodWithoutRequest(t *testing.T) {
	p := newFakePortal(t)
	c := newTestClient(t, p)

	for _, m := range []string{"crm.deal.update", "crm.item.add", "crm.activity.add", "bizproc.workflow.start", "batch"} {
		_, err := c.call(context.Background(), m, map[string]any{"id": 1})
		if !errors.Is(err, ErrMethodNotAllowed) {
			t.Errorf("%s: ожидалась ErrMethodNotAllowed, получено %v", m, err)
		}
		var be *Error
		if !errors.As(err, &be) || be.Kind != KindMethodNotAllowed || be.Retryable() {
			t.Errorf("%s: ожидалась *Error{Kind: KindMethodNotAllowed}, получено %#v", m, err)
		}
	}
	if n := p.totalCalls(); n != 0 {
		t.Fatalf("на портал ушло %d запросов, ожидалось 0", n)
	}
}

func TestGuardTransportBlocksDirectRequests(t *testing.T) {
	nextCalled := false
	g := &guardTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
		nextCalled = true
		return nil, errors.New("не должно вызываться")
	})}
	req := httptest.NewRequest(http.MethodPost, "https://example.bitrix24.ru/rest/1/x/crm.deal.add.json", nil)
	_, err := g.RoundTrip(req)
	if !errors.Is(err, ErrMethodNotAllowed) {
		t.Fatalf("ожидалась ErrMethodNotAllowed, получено %v", err)
	}
	if nextCalled {
		t.Fatal("запрос к запрещённому методу ушёл в сеть")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRetryOnQueryLimitExceeded(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.category.list"] = func(n int, _ map[string]any) (int, string) {
		if n <= 2 {
			return http.StatusServiceUnavailable, `{"error":"QUERY_LIMIT_EXCEEDED","error_description":"Too many requests"}`
		}
		return http.StatusOK, `{"result":{"categories":[{"id":0,"name":"Общая","sort":100,"isDefault":"Y"}]},"total":1}`
	}
	cats, err := newTestClient(t, p).ListCategories(context.Background())
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	if len(cats) != 1 || cats[0].Name != "Общая" {
		t.Fatalf("неожиданный результат: %+v", cats)
	}
	if n := len(p.callsTo("crm.category.list")); n != 3 {
		t.Fatalf("ожидалось 3 попытки, было %d", n)
	}
}

func TestRetryOnOperationTimeLimit(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.item.fields"] = func(n int, _ map[string]any) (int, string) {
		if n == 1 {
			return http.StatusTooManyRequests, `{"error":"OPERATION_TIME_LIMIT","error_description":"Method is blocked due to operation time limit."}`
		}
		return http.StatusOK, `{"result":{"fields":{"id":{"type":"integer","title":"ID","upperName":"ID"}}}}`
	}
	fields, err := newTestClient(t, p).DealFields(context.Background())
	if err != nil {
		t.Fatalf("DealFields: %v", err)
	}
	if len(fields) != 1 {
		t.Fatalf("ожидалось 1 поле, получено %d", len(fields))
	}
	if n := len(p.callsTo("crm.item.fields")); n != 2 {
		t.Fatalf("ожидалось 2 попытки, было %d", n)
	}
}

func TestRetryGivesUpAfterMaxAttempts(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["crm.category.list"] = func(int, map[string]any) (int, string) {
		return http.StatusServiceUnavailable, `{"error":"QUERY_LIMIT_EXCEEDED","error_description":"Too many requests"}`
	}
	_, err := newTestClient(t, p).ListCategories(context.Background())
	if !errors.Is(err, ErrQueryLimit) {
		t.Fatalf("ожидалась ErrQueryLimit, получено %v", err)
	}
	var be *Error
	if !errors.As(err, &be) || be.Code != "QUERY_LIMIT_EXCEEDED" || be.HTTPStatus != 503 {
		t.Fatalf("ожидалась *Error с кодом и статусом, получено %#v", err)
	}
	if n := len(p.callsTo("crm.category.list")); n != testOptions().MaxAttempts {
		t.Fatalf("ожидалось %d попыток, было %d", testOptions().MaxAttempts, n)
	}
}

func TestNoRetryOnPermanentErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"нет прав у вебхука", 401, `{"error":"insufficient_scope","error_description":"The request requires higher privileges than provided by the webhook token"}`, ErrInsufficientScope},
		{"доступ запрещён", 403, `{"error":"ACCESS_DENIED","error_description":"Access denied"}`, ErrAccessDenied},
		{"неверный вебхук", 401, `{"error":"INVALID_CREDENTIALS","error_description":"Invalid request credentials"}`, ErrUnauthorized},
		{"не найдено", 400, `{"error":"","error_description":"Not found"}`, ErrNotFound},
		{"ошибка запроса", 400, `{"error":"INVALID_ARG_VALUE","error_description":"bad filter"}`, ErrBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newFakePortal(t)
			p.handlers["crm.contact.get"] = func(int, map[string]any) (int, string) { return tc.status, tc.body }
			_, err := newTestClient(t, p).GetContact(context.Background(), 7)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ожидалась %v, получено %v", tc.want, err)
			}
			if n := len(p.callsTo("crm.contact.get")); n != 1 {
				t.Fatalf("постоянная ошибка не должна повторяться, попыток: %d", n)
			}
		})
	}
}

func TestRetryOnGatewayError(t *testing.T) {
	p := newFakePortal(t)
	p.handlers["user.get"] = func(n int, _ map[string]any) (int, string) {
		if n == 1 {
			return http.StatusBadGateway, `<html>502 Bad Gateway</html>`
		}
		return http.StatusOK, `{"result":[{"ID":"17","NAME":"Иван","LAST_NAME":"Петров"}],"total":1}`
	}
	u, err := newTestClient(t, p).GetUser(context.Background(), 17)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if u.FullName() != "Петров Иван" {
		t.Fatalf("неожиданное имя: %q", u.FullName())
	}
}

func TestErrorsDoNotLeakWebhook(t *testing.T) {
	p := newFakePortal(t)
	url := p.webhookURL()
	p.srv.Close() // сетевая ошибка: соединение отклонено

	c, err := New(url, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListCategories(context.Background())
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("ожидалась ErrTransport, получено %v", err)
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Fatalf("секрет вебхука попал в текст ошибки: %s", err)
	}
}

func TestNewValidatesWebhookWithoutLeaking(t *testing.T) {
	for _, bad := range []string{"", "not a url", "ftp://x.bitrix24.ru/rest/1/" + testSecret + "/", "https://x.bitrix24.ru/" + testSecret} {
		_, err := New(bad, testOptions())
		if err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
			continue
		}
		if strings.Contains(err.Error(), testSecret) {
			t.Errorf("секрет попал в текст ошибки: %s", err)
		}
	}
}

func TestMaskWebhookURL(t *testing.T) {
	got := MaskWebhookURL("https://example.bitrix24.ru/rest/1/" + testSecret + "/")
	if got != "https://example.bitrix24.ru/rest/***/***/" {
		t.Fatalf("неожиданная маска: %s", got)
	}
	if MaskWebhookURL("::::") != "***" {
		t.Fatal("некорректный URL должен маскироваться целиком")
	}
}

func TestClassifyCode(t *testing.T) {
	cases := []struct {
		code, desc string
		status     int
		want       Kind
	}{
		{"QUERY_LIMIT_EXCEEDED", "", 503, KindQueryLimit},
		{"OPERATION_TIME_LIMIT", "", 429, KindOperationTimeLimit},
		{"insufficient_scope", "", 401, KindInsufficientScope},
		{"expired_token", "", 401, KindUnauthorized},
		{"ACCESS_DENIED", "", 403, KindAccessDenied},
		{"ERROR_METHOD_NOT_FOUND", "", 404, KindMethodNotFound},
		{"OVERLOAD_LIMIT", "", 503, KindBlocked},
		{"INTERNAL_SERVER_ERROR", "", 500, KindServer},
		{"", "", 502, KindServer},
		{"", "", 429, KindQueryLimit},
		{"", "Not found", 400, KindNotFound},
		{"SOMETHING", "", 400, KindBadRequest},
	}
	for _, tc := range cases {
		if got := classifyCode(tc.code, tc.desc, tc.status); got != tc.want {
			t.Errorf("classifyCode(%q, %q, %d) = %v, ожидалось %v", tc.code, tc.desc, tc.status, got, tc.want)
		}
	}
}

func TestRateLimiterSpacesRequests(t *testing.T) {
	p := newFakePortal(t)
	p.on("crm.status.list", `{"result":[],"total":0}`)
	opts := testOptions()
	opts.RateLimitRPS = 20 // 50 мс между запросами
	opts.RateLimitBurst = 1
	c, err := New(p.webhookURL(), opts)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := c.ListStages(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(started); elapsed < 90*time.Millisecond {
		t.Fatalf("3 запроса при 20 rps заняли %v, лимит не работает", elapsed)
	}
}
