package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/httpapi/gen"
	"bitrix-auto/services/billing/internal/store"
)

const (
	billingPath    = "/api/v1/billing"
	operatorBearer = "Bearer example-billing-operator"
)

func TestManual_AccountsBalancesAndSubscriptions(t *testing.T) {
	h, _ := manualHandler(t, nil)
	b24 := createAccount(t, h, "account-b24", "bitrix24")
	ipeye := createAccount(t, h, "account-ipeye", "ipeye")
	if b24.Observation.Source != "manual" || !strings.HasPrefix(b24.ExternalId, "manual:") || ipeye.Id == b24.Id {
		t.Fatal("ожидались два рабочих аккаунта с серверными идентификаторами")
	}
	path := fmt.Sprintf("%s/accounts/%d/balance", billingPath, ipeye.Id)
	zero := manualJSON[gen.Balance](t, manualCall(h, http.MethodPut, path, operatorBearer, "",
		`{"money":{"amount":"0","currency":"RUB"},"effective_at":"2026-11-23T12:30:00+05:00"}`), 200)
	if zero.Money == nil || zero.Money.Amount != "0.00" || zero.Observation.Source != "manual" ||
		zero.Observation.ObservedAt.IsZero() || zero.EffectiveAt == nil ||
		zero.EffectiveAt.Format(time.RFC3339) != "2026-11-23T07:30:00Z" {
		t.Fatalf("нулевой баланс: %+v", zero)
	}
	unknown := manualJSON[gen.Balance](t, manualCall(h, http.MethodPut, path, operatorBearer, "", `{"money":null}`), 200)
	if unknown.Money != nil || unknown.Observation.ObservedAt.IsZero() {
		t.Fatal("неизвестный баланс должен сохранить наблюдение без суммы")
	}
	accounts := manualJSON[gen.AccountPage](t, get(h, billingPath+"/accounts", exampleBearer), 200)
	if len(accounts.Items) != 2 || accounts.Items[0].Terms != nil || accounts.Items[1].Balance == nil ||
		accounts.Items[1].Balance.Money != nil {
		t.Fatalf("выдача ручных аккаунтов: %+v", accounts)
	}

	path = billingPath + "/subscriptions"
	portalBody := fmt.Sprintf(`{"account_id":%d,"name":"Тариф портала","paid_through_date":"2026-12-10"}`, b24.Id)
	portal := manualJSON[gen.Subscription](t, manualCall(h, http.MethodPost, path, operatorBearer, "portal", portalBody), 201)
	marketBody := fmt.Sprintf(`{"account_id":%d,"name":"Маркетплейс","paid_through_date":"2027-01-10","next_charge_date":"2027-01-08"}`, b24.Id)
	market := manualJSON[gen.Subscription](t, manualCall(h, http.MethodPost, path, operatorBearer, "market", marketBody), 201)
	page := manualJSON[gen.SubscriptionPage](t, get(h, path+"?limit=1", exampleBearer), 200)
	if len(page.Items) != 1 || page.Items[0].Id != portal.Id || page.Items[0].NextChargeDate != nil || page.NextCursor == nil {
		t.Fatalf("первая подписка: %+v", page)
	}
	next := manualJSON[gen.SubscriptionPage](t, get(h, path+"?cursor="+*page.NextCursor, exampleBearer), 200)
	if len(next.Items) != 1 || next.Items[0].Id != market.Id || next.Items[0].AccountId != b24.Id || next.NextCursor != nil ||
		next.Items[0].PaidThroughDate != "2027-01-10" || next.Items[0].NextChargeDate == nil ||
		*next.Items[0].NextChargeDate != "2027-01-08" {
		t.Fatalf("вторая подписка: %+v", next)
	}
	updated := manualJSON[gen.Subscription](t, manualCall(h, http.MethodPut, fmt.Sprintf("%s/%d", path, market.Id),
		operatorBearer, "", `{"name":"Маркетплейс","paid_through_date":"2027-02-10"}`), 200)
	if updated.Id != market.Id || updated.AccountId != b24.Id || updated.NextChargeDate != nil ||
		updated.PaidThroughDate != "2027-02-10" {
		t.Fatalf("исправление подписки: %+v", updated)
	}
	checkProblem(t, manualCall(h, http.MethodPost, path, operatorBearer, "wrong-provider",
		fmt.Sprintf(`{"account_id":%d,"name":"Тариф","paid_through_date":"2027-01-10"}`, ipeye.Id)),
		403, problem.CodeForbiddenByGuard)
}

func TestManual_FinanceReplayCorrectionAndAudit(t *testing.T) {
	var logs bytes.Buffer
	h, _ := manualHandler(t, &logs)
	a := createAccount(t, h, "account-first", "ipeye")
	b := createAccount(t, h, "account-second", "bitrix24")
	invoices, operations := billingPath+"/invoices", billingPath+"/operations"
	const key = "manual-example-original-key"
	const original = `"number":"example-private-invoice","money":{"currency":"RUB","amount":"90071992547409.93"},"status":"paid","issued_on":"2026-11-01","due_on":"2026-12-01"`
	create := manualCall(h, http.MethodPost, invoices, operatorBearer, key, fmt.Sprintf(`{"account_id":%d,%s}`, a.Id, original))
	invoice := manualJSON[gen.Invoice](t, create, 201)
	if invoice.Money == nil || invoice.Money.Amount != "90071992547409.93" || invoice.Status == nil ||
		*invoice.Status != gen.Paid || invoice.Observation.Source != "manual" || invoice.Number == nil ||
		*invoice.Number != "example-private-invoice" || invoice.DueOn == nil || *invoice.DueOn != "2026-12-01" {
		t.Fatalf("счёт: %+v", invoice)
	}
	if page := manualJSON[gen.OperationPage](t, get(h, operations, exampleBearer), 200); len(page.Items) != 0 {
		t.Fatal("статус paid создал денежную операцию")
	}
	const corrected = `"number":"example-private-corrected","money":{"amount":"10.50","currency":"RUB"},"status":"issued"`
	updated := manualJSON[gen.Invoice](t, manualCall(h, http.MethodPut, fmt.Sprintf("%s/%d", invoices, invoice.Id),
		operatorBearer, "", "{"+corrected+"}"), 200)
	if updated.Id != invoice.Id || updated.ExternalId != invoice.ExternalId || updated.DueOn != nil ||
		updated.Money == nil || updated.Money.Amount != "10.50" || updated.Status == nil || *updated.Status != gen.Issued {
		t.Fatalf("исправление счёта: %+v", updated)
	}

	reordered := fmt.Sprintf(`{%s,"account_id":%d}`, strings.Replace(original, ".93", ".930", 1), a.Id)
	replay := manualCall(h, http.MethodPost, invoices, operatorBearer, key, reordered)
	if replay.Code != 201 || replay.Body.String() != create.Body.String() {
		t.Fatal("повтор после исправления должен вернуть исходный ответ")
	}
	checkProblem(t, manualCall(h, http.MethodPost, invoices, operatorBearer, key,
		fmt.Sprintf(`{"account_id":%d,%s}`, a.Id, corrected)), 409, problem.CodeConflict)
	checkProblem(t, manualCall(h, http.MethodPost, invoices, operatorBearer, "missing-account",
		fmt.Sprintf(`{"account_id":99999,%s}`, original)), 404, problem.NotFoundCode("account"))

	operationBody := func(accountID, invoiceID int64) string {
		return fmt.Sprintf(`{"account_id":%d,"invoice_id":%d,"kind":"payment","money":{"amount":"-10.50","currency":"RUB"},"occurred_at":"2026-11-23T12:00:00+05:00"}`, accountID, invoiceID)
	}
	checkProblem(t, manualCall(h, http.MethodPost, operations, operatorBearer, "payment", operationBody(b.Id, invoice.Id)),
		409, problem.CodeConflict)
	checkProblem(t, manualCall(h, http.MethodPost, operations, operatorBearer, "payment", operationBody(a.Id, 99999)),
		404, problem.NotFoundCode("invoice"))
	operation := manualJSON[gen.Operation](t, manualCall(h, http.MethodPost, operations, operatorBearer, "payment",
		operationBody(a.Id, invoice.Id)), 201)
	if operation.Kind == nil || *operation.Kind != gen.Payment || operation.InvoiceId == nil || *operation.InvoiceId != invoice.Id ||
		operation.Money == nil || operation.Money.Amount != "-10.50" || operation.OccurredAt == nil ||
		operation.OccurredAt.Format(time.RFC3339) != "2026-11-23T07:00:00Z" {
		t.Fatalf("операция: %+v", operation)
	}
	other := manualJSON[gen.Invoice](t, manualCall(h, http.MethodPost, invoices, operatorBearer, "other-invoice",
		fmt.Sprintf(`{"account_id":%d,%s}`, b.Id, original)), 201)
	opPath := fmt.Sprintf("%s/%d", operations, operation.Id)
	checkProblem(t, manualCall(h, http.MethodPut, opPath, operatorBearer, "",
		fmt.Sprintf(`{"kind":"refund","money":{"amount":"10.50","currency":"RUB"},"invoice_id":%d}`, other.Id)), 409, problem.CodeConflict)
	correctedOp := manualJSON[gen.Operation](t, manualCall(h, http.MethodPut, opPath, operatorBearer, "",
		`{"kind":"refund","money":{"amount":"10.50","currency":"RUB"}}`), 200)
	if correctedOp.Id != operation.Id || correctedOp.AccountId != a.Id || correctedOp.InvoiceId != nil ||
		correctedOp.Kind == nil || *correctedOp.Kind != gen.Refund || correctedOp.Money == nil || correctedOp.Money.Amount != "10.50" {
		t.Fatalf("исправление операции: %+v", correctedOp)
	}
	page := manualJSON[gen.OperationPage](t, get(h, operations, exampleBearer), 200)
	if len(page.Items) != 1 || page.Items[0].Kind == nil || *page.Items[0].Kind != gen.Refund {
		t.Fatalf("выдача операций: %+v", page)
	}

	checkAudit(t, logs.String(), invoice.Id, create.Header().Get(reqid.Header))
	for _, secret := range []string{key, "example-billing-operator", "example-private-invoice", "example-private-corrected",
		"90071992547409.93", `"amount"`, "spoofed-caller"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("журнал содержит данные ручной записи или недоверенного вызывающего")
		}
	}
}

func checkAudit(t *testing.T, logs string, id int64, requestID string) {
	t.Helper()
	creates := 0
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var row struct {
			Action    string `json:"action"`
			Caller    string `json:"caller"`
			RequestID string `json:"request_id"`
			RecordID  int64  `json:"record_id"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Action == "create_invoice" && row.RecordID == id {
			creates++
			if row.Caller != "operator" || row.RequestID != requestID || !reqid.Valid(row.RequestID) {
				t.Fatal("аудит не связывает изменение с аутентифицированным вызывающим и запросом")
			}
		}
	}
	if creates != 1 {
		t.Fatalf("ожидалась одна запись аудита создания счёта, получено %d", creates)
	}
}

func TestManual_AuthorizationAndRecordSource(t *testing.T) {
	h, db := manualHandler(t, nil)
	path := billingPath + "/accounts"
	body := `{"provider":"ipeye","name":"Пример"}`
	checkProblem(t, manualCall(h, http.MethodPost, path, "", "account", body), 401, problem.CodeUnauthorized)
	spoof := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	spoof.Header.Set("Authorization", exampleBearer)
	spoof.Header.Set("X-Caller", "operator")
	spoof.Header.Set("Idempotency-Key", "account")
	denied := httptest.NewRecorder()
	h.ServeHTTP(denied, spoof)
	checkProblem(t, denied, 403, problem.CodeForbiddenByGuard)
	checkProblem(t, manualCall(h, http.MethodPost, path, operatorBearer, "", body), 400, problem.CodeValidationFailed)
	checkProblem(t, manualCall(h, http.MethodPost, path, operatorBearer, "account", body+"{}"), 400, problem.CodeValidationFailed)
	checkProblem(t, manualCall(h, http.MethodPost, path, operatorBearer, "account", strings.Repeat(" ", 17000)),
		413, problem.CodePayloadTooLarge)
	checkProblem(t, get(h, billingPath+"/subscriptions", ""), 401, problem.CodeUnauthorized)
	checkProblem(t, manualCall(h, http.MethodPut, billingPath+"/invoices/999", "", "", "{}"), 401, problem.CodeUnauthorized)
	checkProblem(t, manualCall(h, http.MethodPut, billingPath+"/invoices/999", exampleBearer, "", "{}"), 403, problem.CodeForbiddenByGuard)

	obs := domain.Observation{Source: store.ProviderSource, ObservedAt: time.Now().UTC()}
	data := store.AccountData{
		Account:    domain.Account{Provider: "regru", ExternalID: "example-reg", Name: "Рег.ру", Observation: obs},
		Invoices:   []domain.Invoice{{ExternalID: "example-reg-invoice", Observation: obs}},
		Operations: []domain.Operation{{ExternalID: "example-reg-operation", Observation: obs}},
	}
	if err := db.Save(context.Background(), []store.AccountData{data}); err != nil {
		t.Fatal(err)
	}
	invoiceBody := `{"number":"example","money":{"amount":"1","currency":"RUB"},"status":"draft"}`
	opBody := `{"kind":"charge","money":{"amount":"-1","currency":"RUB"}}`
	checkProblem(t, manualCall(h, http.MethodPut, billingPath+"/invoices/1", operatorBearer, "", invoiceBody), 403, problem.CodeForbiddenByGuard)
	checkProblem(t, manualCall(h, http.MethodPut, billingPath+"/operations/1", operatorBearer, "", opBody), 403, problem.CodeForbiddenByGuard)
	checkProblem(t, manualCall(h, http.MethodPut, billingPath+"/invoices/999", operatorBearer, "", invoiceBody), 404, problem.NotFoundCode("invoice"))
	legacy := manualJSON[gen.InvoicePage](t, get(h, billingPath+"/invoices", exampleBearer), 200)
	if len(legacy.Items) != 1 || legacy.Items[0].Number != nil || legacy.Items[0].Status != nil {
		t.Fatal("исторический счёт получил ручные реквизиты")
	}
	fixtures, fixtureDB := fixtureHandler(t)
	checkProblem(t, manualCall(fixtures, http.MethodPost, path, exampleBearer, "account", body), 403, problem.CodeForbiddenByGuard)
	fixtureWriter := manualHandlerForStore(t, fixtureDB, nil)
	checkProblem(t, manualCall(fixtureWriter, http.MethodPost, path, operatorBearer, "account", body), 403, problem.CodeForbiddenByGuard)
}

func createAccount(t *testing.T, h http.Handler, key, provider string) gen.Account {
	t.Helper()
	body := fmt.Sprintf(`{"provider":%q,"name":"Лицевой счёт"}`, provider)
	return manualJSON[gen.Account](t, manualCall(h, http.MethodPost, billingPath+"/accounts", operatorBearer, key, body), 201)
}

func manualHandler(t *testing.T, logs *bytes.Buffer) (http.Handler, *store.Store) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return manualHandlerForStore(t, db, logs), db
}

func manualHandlerForStore(t *testing.T, db *store.Store, logs *bytes.Buffer) http.Handler {
	t.Helper()
	if logs == nil {
		logs = new(bytes.Buffer)
	}
	auth, err := bearer.New(map[string]string{"panel": "example-token-panel", "operator": "example-billing-operator"})
	if err != nil {
		t.Fatal(err)
	}
	h, err := httpapi.NewHandler(db, auth, slog.New(slog.NewJSONHandler(logs, nil)), "operator")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func manualCall(h http.Handler, method, path, auth, key, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", auth)
	request.Header.Set("X-Caller", "spoofed-caller")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	return recorder
}

func manualJSON[T any](t *testing.T, r *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var result T
	if r.Code != status {
		t.Fatalf("HTTP %d, ожидался %d: %s", r.Code, status, r.Body)
	}
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
