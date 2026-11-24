package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/fixture"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/httpapi/gen"
	"bitrix-auto/services/billing/internal/store"
)

const exampleBearer = "Bearer example-token-panel"

func TestHandler_FixtureLists(t *testing.T) {
	h, _ := fixtureHandler(t)
	var first gen.AccountPage
	readJSON(t, get(h, "/api/v1/billing/accounts?limit=1", exampleBearer), &first)
	if len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatalf("первая страница: %+v", first)
	}
	account := first.Items[0]
	if account.Provider != gen.Ipeye || account.Balance == nil || account.Balance.Money == nil ||
		account.Balance.Money.Amount != "0.00" || account.Balance.Observation.Source != "fixture" {
		t.Fatalf("ожидался известный нулевой баланс: %+v", account)
	}
	if account.Terms == nil || account.Terms.PaidThroughDate == nil || account.Terms.NextChargeDate == nil ||
		*account.Terms.PaidThroughDate != "2026-11-30" || *account.Terms.NextChargeDate != "2026-12-02" {
		t.Fatalf("ожидались две разные даты: %+v", account.Terms)
	}
	var last gen.AccountPage
	readJSON(t, get(h, "/api/v1/billing/accounts?cursor="+*first.NextCursor, exampleBearer), &last)
	if len(last.Items) != 4 || last.NextCursor != nil || last.Items[0].Balance == nil || last.Items[0].Balance.Money != nil {
		t.Fatalf("ожидалось четыре аккаунта и неизвестный баланс Битрикс24: %+v", last)
	}
	var invoices gen.InvoicePage
	readJSON(t, get(h, "/api/v1/billing/invoices", exampleBearer), &invoices)
	if len(invoices.Items) != 2 || invoices.Items[0].AccountId != account.Id || invoices.Items[0].Money.Amount != "1500.75" {
		t.Fatalf("список счетов: %+v", invoices)
	}
	var operations gen.OperationPage
	readJSON(t, get(h, "/api/v1/billing/operations", exampleBearer), &operations)
	if len(operations.Items) != 2 || operations.Items[0].AccountId != account.Id || operations.Items[0].Money.Amount != "-1500.75" {
		t.Fatalf("список операций: %+v", operations)
	}
	var empty gen.OperationPage
	readJSON(t, get(h, "/api/v1/billing/operations?cursor=9223372036854775807", exampleBearer), &empty)
	if empty.Items == nil || len(empty.Items) != 0 || empty.NextCursor != nil {
		t.Fatalf("пустая страница: %+v", empty)
	}
}

func TestHandler_Problems(t *testing.T) {
	h, _ := fixtureHandler(t)
	for _, tc := range []struct {
		path   string
		auth   string
		status int
		code   problem.Code
	}{
		{"/api/v1/billing/accounts", "", 401, problem.CodeUnauthorized},
		{"/api/v1/billing/accounts?limit=0", exampleBearer, 400, problem.CodeValidationFailed},
		{"/api/v1/billing/accounts?limit=501", exampleBearer, 400, problem.CodeValidationFailed},
		{"/api/v1/billing/invoices?limit=abc", exampleBearer, 400, problem.CodeValidationFailed},
		{"/api/v1/billing/operations?cursor=01", exampleBearer, 400, problem.CodeValidationFailed},
		{"/api/v1/billing/operations?cursor=9223372036854775808", exampleBearer, 400, problem.CodeValidationFailed},
		{"/absent", "", 404, problem.NotFoundCode("route")},
	} {
		t.Run(tc.path, func(t *testing.T) { checkProblem(t, get(h, tc.path, tc.auth), tc.status, tc.code) })
	}
}

func TestHandler_Observability(t *testing.T) {
	h, db := fixtureHandler(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		var health gen.Health
		readJSON(t, get(h, path, ""), &health)
		if health.Status != gen.Ok {
			t.Fatalf("%s: %+v", path, health)
		}
	}
	metrics := get(h, "/metrics", "")
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Header().Get("Content-Type"), "version=0.0.4") ||
		!strings.Contains(metrics.Body.String(), "billing_http_requests_total 3\n") {
		t.Fatalf("/metrics: %d %v %s", metrics.Code, metrics.Header(), metrics.Body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if status := get(h, "/healthz", "").Code; status != http.StatusOK {
		t.Fatalf("/healthz при закрытой базе: %d", status)
	}
	checkProblem(t, get(h, "/readyz", ""), 503, problem.CodeInternal)
	checkProblem(t, get(h, "/api/v1/billing/invoices", exampleBearer), 500, problem.CodeInternal)
}

func fixtureHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	batch, err := fixture.Load()
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := db.Save(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	auth, err := bearer.New(map[string]string{"panel": "example-token-panel"})
	if err != nil {
		t.Fatal(err)
	}
	h, err := httpapi.NewHandler(db, auth, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return h, db
}

func get(h http.Handler, path, auth string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", auth)
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	return recorder
}

func readJSON(t *testing.T, r *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if r.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", r.Code, r.Body)
	}
	if err := json.Unmarshal(r.Body.Bytes(), dst); err != nil {
		t.Fatal(err)
	}
}

func checkProblem(t *testing.T, r *httptest.ResponseRecorder, status int, code problem.Code) {
	t.Helper()
	if r.Code != status || r.Header().Get("Content-Type") != problem.ContentType {
		t.Fatalf("HTTP %d %v: %s", r.Code, r.Header(), r.Body)
	}
	var details problem.Details
	if err := json.Unmarshal(r.Body.Bytes(), &details); err != nil {
		t.Fatal(err)
	}
	if details.Type != problem.TypeBlank || details.Code != code || details.Status != status ||
		!reqid.Valid(details.RequestID) || details.RequestID != r.Header().Get(reqid.Header) {
		t.Fatalf("некорректный problem+json: %+v", details)
	}
}
