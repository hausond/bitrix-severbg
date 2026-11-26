package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/config"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/httpapi"
	"bitrix-auto/services/billing/internal/httpapi/gen"
	"bitrix-auto/services/billing/internal/store"
)

func TestIPEYESync(t *testing.T) {
	const observed = "2026-11-26T08:00:01.123456789Z"
	const newer = "2026-11-26T08:00:02Z"
	const older = "2026-11-26T08:00:01Z"
	valid := func(amount, at string) string {
		return fmt.Sprintf(`{"amount":%q,"observed_at":%q}`, amount, at)
	}
	ctx := context.Background()
	db := openTestStore(t)
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	auth, err := bearer.New(map[string]string{"panel": "example-panel-token"})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.NewHandler(db, auth, log)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		body    string
		status  int
		wantErr bool
		amount  string
		at      string
	}{
		{name: "initial outage", status: http.StatusBadGateway, wantErr: true},
		{name: "initial missing time", body: `{"amount":"0"}`, wantErr: true},
		{name: "exact kopecks", body: valid("90071992547409.93", observed), amount: "90071992547409.93", at: observed},
		{name: "outage retains balance", status: http.StatusBadGateway, wantErr: true, amount: "90071992547409.93", at: observed},
		{name: "fractional kopeck", body: valid("0.001", newer), wantErr: true, amount: "90071992547409.93", at: observed},
		{name: "invalid amount", body: valid("1,25", newer), wantErr: true, amount: "90071992547409.93", at: observed},
		{name: "invalid time", body: valid("0", "invalid"), wantErr: true, amount: "90071992547409.93", at: observed},
		{name: "missing time retains balance", body: `{"amount":"0"}`, wantErr: true, amount: "90071992547409.93", at: observed},
		{name: "older reply", body: valid("10", older), amount: "90071992547409.93", at: observed},
		{name: "duplicate timestamp", body: valid("20", observed), amount: "90071992547409.93", at: observed},
		{name: "newer zero", body: valid("0", newer), amount: "0.00", at: newer},
	}
	var round atomic.Int32
	p := testIPEYEIntegration(t, func(w http.ResponseWriter) {
		tc := cases[round.Load()]
		w.Header().Set("Content-Type", "application/json")
		if tc.status != 0 {
			w.WriteHeader(tc.status)
		}
		_, _ = io.WriteString(w, tc.body)
	})
	var id int64
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			round.Store(int32(i))
			err := p.refreshBalance(reqid.WithID(ctx, reqid.New()), db)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ошибка обновления: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/billing/accounts", nil)
			req.Header.Set("Authorization", "Bearer example-panel-token")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			var page gen.AccountPage
			if rec.Code != http.StatusOK {
				t.Fatalf("GET accounts: %d", rec.Code)
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if tc.at == "" {
				if len(page.Items) != 0 {
					t.Fatal("неуспешное чтение создало аккаунт")
				}
				return
			}
			if len(page.Items) != 1 {
				t.Fatalf("ожидался один аккаунт, получено %d", len(page.Items))
			}
			account := page.Items[0]
			if id == 0 {
				id = account.Id
			}
			wantAt, err := time.Parse(time.RFC3339Nano, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			balance := account.Balance
			if account.Id != id || account.Provider != "ipeye" || account.ExternalId != "ipeye-main" ||
				account.Observation.Source != store.ProviderSource || !account.Observation.ObservedAt.Equal(wantAt) ||
				balance == nil || balance.Money == nil || balance.Money.Amount != tc.amount ||
				balance.Money.Currency != "RUB" || balance.Observation.Source != store.ProviderSource ||
				!balance.Observation.ObservedAt.Equal(wantAt) {
				t.Fatalf("неожиданные данные API: %s", rec.Body.Bytes())
			}
		})
	}
}

func TestIPEYESyncPreservesExistingAccount(t *testing.T) {
	ctx := reqid.WithID(context.Background(), reqid.New())
	p := testIPEYEIntegration(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"amount":"42.25","observed_at":"2026-11-26T08:00:02Z"}`)
	})
	for _, source := range []string{domain.ManualSource, store.ProviderSource} {
		t.Run(source, func(t *testing.T) {
			db := openTestStore(t)
			name := "Существующий IPEYE"
			var manualID int64
			if source == domain.ManualSource {
				account, err := db.CreateManualAccount(ctx, domain.ManualKey{Caller: "panel", Key: "existing-ipeye"},
					domain.Account{Provider: "ipeye", Name: name})
				if err != nil {
					t.Fatal(err)
				}
				manualID = account.ID
				if _, err := db.SetManualBalance(ctx, account.ID, domain.Balance{Money: &domain.Money{Minor: 123, Currency: "RUB"}}); err != nil {
					t.Fatal(err)
				}
			} else {
				obs := domain.Observation{Source: source, ObservedAt: time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)}
				err := db.Save(ctx, []store.AccountData{{Account: domain.Account{
					Provider: "ipeye", ExternalID: "other-ipeye", Name: name, Observation: obs,
					Balance: &domain.Balance{Money: &domain.Money{Minor: 123, Currency: "RUB"}, Observation: obs},
				}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := p.refreshBalance(ctx, db); err == nil {
				t.Fatal("ожидался конфликт с существующим аккаунтом")
			}
			accounts, err := db.ListAccounts(ctx, 0, 10)
			if err != nil || len(accounts) != 1 {
				t.Fatalf("ожидался один аккаунт: %v, %v", accounts, err)
			}
			a := accounts[0]
			if a.Name != name || a.Observation.Source != source || a.Balance == nil || a.Balance.Money == nil ||
				a.Balance.Money.Minor != 123 || a.Balance.Observation.Source != source ||
				(manualID != 0 && a.ID != manualID) {
				t.Fatalf("существующий аккаунт изменился: %+v", a)
			}
		})
	}
}

func testIPEYEIntegration(t *testing.T, respond func(http.ResponseWriter)) integration {
	t.Helper()
	const token = "example-account-balance-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(reqid.Header)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/account/balance" || r.URL.RawQuery != "" ||
			r.Header.Get("Authorization") != "Bearer "+token || !reqid.Valid(id) || id[14] != '7' {
			t.Error("неверный запрос к ipeye-gateway")
		}
		respond(w)
	}))
	t.Cleanup(server.Close)
	cfg := config.Sync{IPEYE: &config.IPEYE{Account: config.Account{ID: "ipeye-main", URL: server.URL}, Token: token}}
	return integrations(cfg, server.Client())[0]
}
