package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/config"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/fixture"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/httpapi/gen"
	"bitrix-auto/services/billing/internal/store"
)

const (
	testUISKey        = "example-uis-token"
	testRegruPassword = "example-regru-password"
	testMangoKey      = "example-mango-key"
	testMangoSalt     = "example-mango-salt"
	testResponse      = "example-private-response"
)

func TestSync_ProviderContractsAndLastSuccessfulData(t *testing.T) {
	ctx := context.Background()
	db := openTestStore(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	var round atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(reqid.Header)
		if r.Method != http.MethodPost || !reqid.Valid(id) || id[14] != '7' || r.URL.RawQuery != "" {
			t.Error("некорректный метод, request_id или параметры URL")
		}
		writeProviderResponse(t, w, r, round.Load())
	}))
	defer server.Close()

	moscow, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testSyncConfig(server.URL)
	cfg.Mango.Location = moscow
	providers := integrations(cfg, server.Client())
	refresh := func(n int32) {
		round.Store(n)
		for _, p := range providers {
			p.refresh(ctx, db, log)
		}
	}
	refresh(0)
	accounts, err := db.ListAccounts(ctx, 0, 10)
	if err != nil || len(accounts) != 0 {
		t.Fatalf("ошибки первого чтения не должны создавать наблюдения: %v, %v", accounts, err)
	}

	beforeRefresh := time.Now()
	refresh(1)
	afterRefresh := time.Now()
	first := readAccounts(t, db)
	if got := first["regru"].Balance.Money; got.Minor != 9007199254740993 || got.Currency != "RUB" {
		t.Fatalf("точный баланс Рег.ру: %+v", got)
	}
	mango := first["mango_office"].Balance
	if mango.Money.Minor != -124 || mango.Money.Currency != "RUB" || mango.EffectiveAt == nil ||
		mango.EffectiveAt.Format(time.RFC3339) != "2019-01-24T12:55:24Z" ||
		mango.Observation.ObservedAt.Before(beforeRefresh) || mango.Observation.ObservedAt.After(afterRefresh) {
		t.Fatalf("баланс MANGO OFFICE: %+v", mango)
	}
	if got := first["uis"].Balance.Money; got.Minor != 0 || got.Currency != "RUB" {
		t.Fatalf("баланс UIS без бонусов с валютой из настройки: %+v", got)
	}
	services := readServices(t, db, 2)
	if services[0].Type != "domain" || services[1].Type != "srv_hosting_ispmgr" ||
		services[0].ServiceID != "111" || services[1].ServiceID != "222" ||
		*services[0].ExpirationDate != "2027-01-24" || *services[1].ExpirationDate != "2027-07-23" ||
		first["regru"].Terms != nil {
		t.Fatalf("услуги Рег.ру: %+v", services)
	}

	number, status, kind := "example-manual-invoice", "issued", "payment"
	accountID := first["regru"].ID
	invoiceKey := domain.ManualKey{Caller: "operator", Key: "invoice-for-reg"}
	operationKey := domain.ManualKey{Caller: "operator", Key: "operation-for-reg"}
	manualInvoice, err := db.SaveManualInvoice(ctx, &invoiceKey, accountID, 0, domain.Invoice{
		Number: &number, Status: &status, Money: &domain.Money{Minor: 200, Currency: "RUB"},
	})
	if err != nil {
		t.Fatal(err)
	}
	manualOperation, err := db.SaveManualOperation(ctx, &operationKey, accountID, 0, domain.Operation{
		Kind: &kind, InvoiceID: &manualInvoice.ID, Money: &domain.Money{Minor: -200, Currency: "RUB"},
	})
	if err != nil {
		t.Fatal(err)
	}

	refresh(2)
	partial := readAccounts(t, db)
	if partial["regru"].Balance.Money.Minor != 0 ||
		!partial["regru"].Balance.Observation.ObservedAt.After(first["regru"].Balance.Observation.ObservedAt) {
		t.Fatal("частичный сбой не должен препятствовать сохранению нулевого баланса")
	}
	for i, service := range readServices(t, db, 2) {
		if service.ID != services[i].ID || service.Observation != services[i].Observation {
			t.Fatal("частичный сбой изменил предыдущее наблюдение услуги")
		}
	}
	if partial["mango_office"].Balance.Observation != mango.Observation {
		t.Fatal("ошибка MANGO OFFICE изменила предыдущее наблюдение")
	}
	if got := partial["uis"].Balance.Money; got.Minor != 725 || got.Currency != "USD" {
		t.Fatalf("сбой других поставщиков помешал сохранить баланс UIS: %+v", got)
	}

	refresh(3)
	repeated := readAccounts(t, db)
	for key, account := range repeated {
		if account.ID != first[key].ID || account.Balance.Observation != partial[key].Balance.Observation ||
			*account.Balance.Money != *partial[key].Balance.Money {
			t.Fatalf("последний баланс %s изменился после ошибки или устаревшего ответа", key)
		}
	}
	for i, service := range readServices(t, db, 2) {
		if service.ID != services[i].ID || !service.Observation.ObservedAt.After(services[i].Observation.ObservedAt) {
			t.Fatal("повторное обновление списка должно сохранить ID и обновить время наблюдения")
		}
	}
	invoices, err := db.ListInvoices(ctx, 0, 10)
	if err != nil || len(invoices) != 1 || invoices[0].ID != manualInvoice.ID || invoices[0].AccountID != accountID ||
		invoices[0].Observation != manualInvoice.Value.Observation || invoices[0].Status == nil || *invoices[0].Status != status {
		t.Fatalf("синхронизация затронула ручной счёт: %+v, %v", invoices, err)
	}
	operations, err := db.ListOperations(ctx, 0, 10)
	if err != nil || len(operations) != 1 || operations[0].ID != manualOperation.ID ||
		operations[0].Observation != manualOperation.Value.Observation || operations[0].InvoiceID == nil ||
		*operations[0].InvoiceID != manualInvoice.ID {
		t.Fatalf("синхронизация затронула ручную операцию: %+v, %v", operations, err)
	}
	checkBillingAPI(t, db, mango)
	sign := fmt.Sprintf("%x", sha256.Sum256([]byte(testMangoKey+"{}"+testMangoSalt)))
	for _, value := range []string{testUISKey, testRegruPassword, testMangoKey, testMangoSalt, testResponse, sign} {
		if strings.Contains(logs.String(), value) {
			t.Fatal("конфиденциальные данные попали в журнал")
		}
	}
	if !strings.Contains(logs.String(), `"operation":"services"`) || !strings.Contains(logs.String(), `"request_id":`) {
		t.Fatal("отсутствует структурированная запись о частичном сбое")
	}
}

func writeProviderResponse(t *testing.T, w http.ResponseWriter, r *http.Request, round int32) {
	t.Helper()
	if r.URL.Path == "/v2.0" {
		checkUISRequest(t, r)
		switch round {
		case 1:
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"data":[{"app_id":500,"balance":0,"virtual_balance":1000}]}}`)
		case 2:
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"data":[{"app_id":500,"balance":"7.25","currency":"USD"}]}}`)
		default:
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"message":"`+testResponse+` `+testUISKey+`"}}`)
		}
		return
	}
	if err := r.ParseForm(); err != nil || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		t.Error("ожидалась POST-форма")
	}
	switch r.URL.Path {
	case "/regru/user/get_balance":
		checkRegruRequest(t, r)
		if r.PostForm.Get("currency") != "RUR" {
			t.Error("ожидался запрос баланса Рег.ру в RUR")
		}
		switch round {
		case 1:
			io.WriteString(w, `{"result":"success","answer":{"prepay":"90071992547409.93","credit":"100","currency":"RUR"}}`)
		case 2:
			io.WriteString(w, `{"result":"success","answer":{"prepay":0,"currency":"RUR"}}`)
		default:
			io.WriteString(w, `{"result":"success","answer":{"prepay":null,"currency":"RUR"}}`)
		}
	case "/regru/service/get_list":
		checkRegruRequest(t, r)
		if r.PostForm.Has("servtype") {
			t.Error("запрошены услуги только одного типа")
		}
		switch round {
		case 1, 3:
			io.WriteString(w, `{"result":"success","answer":{"services":[
				{"service_id":"111","servtype":"domain","dname":"example.org","expiration_date":"2027-01-24"},
				{"service_id":222,"servtype":"srv_hosting_ispmgr","expiration_date":"2027-07-23"}]}}`)
		default:
			io.WriteString(w, `{"result":"error","error_text":"`+testResponse+` `+testRegruPassword+`"}`)
		}
	case "/vpbx/account/balance":
		sign := fmt.Sprintf("%x", sha256.Sum256([]byte(testMangoKey+"{}"+testMangoSalt)))
		if r.PostForm.Get("vpbx_api_key") != testMangoKey || r.PostForm.Get("json") != "{}" || r.PostForm.Get("sign") != sign {
			t.Error("некорректный подписанный запрос MANGO OFFICE")
		}
		switch round {
		case 1:
			io.WriteString(w, `{"result":1000,"balance":-1.235e0,"currency":"RUB","response_at":"2019-01-24 15:55:24"}`)
		case 3:
			io.WriteString(w, `{"result":1000,"balance":9,"currency":"RUB","response_at":"2019-01-24T12:55:23Z"}`)
		default:
			io.WriteString(w, `{"result":9999,"message":"`+testResponse+` `+sign+`"}`)
		}
	default:
		t.Error("неожиданный маршрут поставщика")
		w.WriteHeader(http.StatusNotFound)
	}
}

func checkRegruRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.PostForm.Get("username") != "test" || r.PostForm.Get("password") != testRegruPassword ||
		r.PostForm.Get("output_format") != "json" || r.PostForm.Has("show_input_params") {
		t.Error("некорректный запрос Рег.ру")
	}
}

func checkUISRequest(t *testing.T, r *http.Request) {
	t.Helper()
	var request struct {
		JSONRPC string            `json:"jsonrpc"`
		ID      int               `json:"id"`
		Method  string            `json:"method"`
		Params  map[string]string `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.JSONRPC != "2.0" || request.ID != 1 ||
		request.Method != "get.account" || request.Params["access_token"] != testUISKey ||
		r.Header.Get("Content-Type") != "application/json; charset=UTF-8" {
		t.Error("некорректный запрос UIS")
	}
}

func testSyncConfig(url string) config.Sync {
	return config.Sync{
		Interval: 10 * time.Millisecond, HTTPTimeout: 2 * time.Second,
		Regru: &config.Regru{Account: config.Account{ID: "registrar-main", URL: url + "/regru"},
			Username: "test", Password: testRegruPassword},
		Mango: &config.Mango{Account: config.Account{ID: "vpbx-main", URL: url},
			APIKey: testMangoKey, APISalt: testMangoSalt},
		UIS: &config.UIS{Account: config.Account{ID: "500", URL: url + "/v2.0"}, Token: testUISKey, Currency: "RUB"},
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func readAccounts(t *testing.T, db *store.Store) map[string]domain.Account {
	t.Helper()
	accounts, err := db.ListAccounts(context.Background(), 0, 10)
	if err != nil || len(accounts) != 3 {
		t.Fatalf("ожидались три аккаунта: %v, %v", accounts, err)
	}
	result := make(map[string]domain.Account)
	for _, account := range accounts {
		if account.Balance == nil || account.Balance.Money == nil || account.Balance.Observation.Source != store.ProviderSource {
			t.Fatalf("неполное наблюдение: %+v", account)
		}
		result[account.Provider] = account
	}
	return result
}

func readServices(t *testing.T, db *store.Store, expected int) []domain.Service {
	t.Helper()
	services, err := db.ListServices(context.Background(), 0, 10)
	if err != nil || len(services) != expected {
		t.Fatalf("ожидалось услуг: %d, получено: %v, %v", expected, services, err)
	}
	return services
}

func checkBillingAPI(t *testing.T, db *store.Store, mango *domain.Balance) {
	t.Helper()
	auth, err := bearer.New(map[string]string{"panel": "example-panel-token"})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.NewHandler(db, auth, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	request := func(path string, authenticated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if authenticated {
			r.Header.Set("Authorization", "Bearer example-panel-token")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	const path = "/api/v1/billing/services"
	if w := request(path, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("маршрут услуг без авторизации: HTTP %d", w.Code)
	}
	var page gen.ServicePage
	w := request(path+"?limit=1", true)
	if err := json.Unmarshal(w.Body.Bytes(), &page); w.Code != http.StatusOK || err != nil || len(page.Items) != 1 ||
		page.NextCursor == nil || page.Items[0].ServiceId != "111" || page.Items[0].ExpirationDate == nil ||
		*page.Items[0].ExpirationDate != "2027-01-24" {
		t.Fatalf("выдача срока услуги: %d %s (%v)", w.Code, w.Body, err)
	}
	var next gen.ServicePage
	w = request(path+"?cursor="+*page.NextCursor, true)
	if err := json.Unmarshal(w.Body.Bytes(), &next); w.Code != http.StatusOK || err != nil || len(next.Items) != 1 ||
		next.NextCursor != nil || next.Items[0].ServiceId != "222" || next.Items[0].AccountId != page.Items[0].AccountId {
		t.Fatalf("вторая страница услуг: %d %s (%v)", w.Code, w.Body, err)
	}

	var accounts gen.AccountPage
	w = request("/api/v1/billing/accounts", true)
	if err := json.Unmarshal(w.Body.Bytes(), &accounts); w.Code != http.StatusOK || err != nil || len(accounts.Items) != 3 {
		t.Fatalf("выдача аккаунтов: %d %s (%v)", w.Code, w.Body, err)
	}
	for _, item := range accounts.Items {
		if item.Provider == gen.MangoOffice && (item.Balance == nil || item.Balance.EffectiveAt == nil ||
			!item.Balance.EffectiveAt.Equal(*mango.EffectiveAt) || !item.Balance.Observation.ObservedAt.Equal(mango.Observation.ObservedAt)) {
			t.Fatal("API потерял время актуальности или получения баланса")
		}
	}
}

func TestSync_SeparatesFixtureFiles(t *testing.T) {
	ctx := context.Background()
	fixtures, err := fixture.Load()
	if err != nil {
		t.Fatal(err)
	}
	demoDB, liveDB := openTestStore(t), openTestStore(t)
	p := integration{account: domain.Account{Provider: "regru", ExternalID: "example-account", Name: "Рег.ру"}}
	live := []store.AccountData{{Account: p.observedAccount()}}
	if err := demoDB.Save(ctx, fixtures); err != nil {
		t.Fatal(err)
	}
	if err := liveDB.Save(ctx, live); err != nil {
		t.Fatal(err)
	}
	if demoDB.CheckDataMode(ctx, false) == nil || liveDB.CheckDataMode(ctx, true) == nil {
		t.Fatal("разные режимы прошли проверку одного SQLite-файла")
	}
	if demoDB.Save(ctx, live) == nil || liveDB.Save(ctx, fixtures) == nil {
		t.Fatal("данные разных режимов записались в один SQLite-файл")
	}
}

func TestSync_WorkersRunIndependentlyAndStop(t *testing.T) {
	blocked := make(chan struct{})
	repeated := make(chan struct{})
	aborted := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2.0" {
			n := calls.Add(1)
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"data":[{"app_id":500,"balance":0}]}}`)
			if n == 2 {
				close(repeated)
			}
			return
		}
		// Прочитать тело перед ожиданием отмены, чтобы net/http увидел закрытие соединения.
		_, _ = io.Copy(io.Discard, r.Body)
		close(blocked)
		<-r.Context().Done()
		close(aborted)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := testSyncConfig(server.URL)
	cfg.Mango = nil
	cfg.HTTPTimeout = 10 * time.Second
	stop := startSync(ctx, cfg, openTestStore(t), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	defer stop()
	waitSignal(t, blocked)
	waitSignal(t, repeated)
	cancel()
	waitSignal(t, aborted)
	stop()
}

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("фоновой процесс не достиг ожидаемого состояния")
	}
}
