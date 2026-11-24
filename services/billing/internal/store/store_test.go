package store

import (
	"context"
	"testing"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

func TestSave_ReplayAndFreshness(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	data := sampleAccount()
	batch := []AccountData{data}
	if err := s.Save(ctx, batch); err != nil {
		t.Fatal(err)
	}
	accounts, err := s.ListAccounts(ctx, 0, 10)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("первое чтение аккаунта: %v, %v", accounts, err)
	}
	firstID := accounts[0].ID
	for attempt := 0; attempt < 2; attempt++ {
		if err := s.Save(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	batch[0].Account.Name = "обновлённый аккаунт"
	batch[0].Account.Observation.ObservedAt = data.Account.Observation.ObservedAt.Add(time.Nanosecond)
	batch[0].Account.Balance = &domain.Balance{Observation: batch[0].Account.Observation}
	batch[0].Invoices[0].Observation = batch[0].Account.Observation
	batch[0].Invoices[0].Money = &domain.Money{Minor: 12001, Currency: "RUB"}
	if err := s.Save(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, []AccountData{sampleAccount()}); err != nil {
		t.Fatal(err)
	}
	accounts, err = s.ListAccounts(ctx, 0, 10)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("повторное чтение аккаунта: %v, %v", accounts, err)
	}
	got := accounts[0]
	if got.ID != firstID || got.Name != batch[0].Account.Name || got.Balance == nil || got.Balance.Money != nil {
		t.Fatalf("обновление аккаунта или неизвестного баланса: %+v", got)
	}
	if got.Terms == nil || got.Terms.PaidThroughDate == nil || got.Terms.NextChargeDate == nil ||
		*got.Terms.PaidThroughDate != "2026-11-30" || *got.Terms.NextChargeDate != "2026-12-02" {
		t.Fatalf("ожидались две календарные даты: %+v", got.Terms)
	}
	invoices, err := s.ListInvoices(ctx, 0, 10)
	if err != nil || len(invoices) != 1 || invoices[0].Money == nil || invoices[0].Money.Minor != 12001 {
		t.Fatalf("ожидался один актуальный счёт: %+v, %v", invoices, err)
	}
	ops, err := s.ListOperations(ctx, 0, 10)
	if err != nil || len(ops) != 1 || ops[0].Money == nil || ops[0].Money.Minor != -12000 {
		t.Fatalf("ожидалась одна денежная операция: %+v, %v", ops, err)
	}
	if at := ops[0].OccurredAt; at == nil || at.Format(time.RFC3339) != "2026-11-10T07:00:00Z" {
		t.Fatalf("время операции должно быть в UTC: %v", at)
	}
	checkValue(t, s.db, "SELECT typeof(amount_minor) FROM operations", "integer")
}

func TestSave_RollsBackInvalidBatch(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	valid, invalid := sampleAccount(), sampleAccount()
	invalid.Account.Provider = "bitrix24"
	invalid.Invoices[0].Money.Minor = -1
	if err := s.Save(ctx, []AccountData{valid, invalid}); err == nil {
		t.Fatal("порция с ошибкой прошла")
	}
	for _, query := range []string{
		"SELECT count(*) FROM accounts", "SELECT count(*) FROM balances", "SELECT count(*) FROM terms",
		"SELECT count(*) FROM invoices", "SELECT count(*) FROM operations",
	} {
		checkValue(t, s.db, query, "0")
	}
}

func sampleAccount() AccountData {
	obs := domain.Observation{Source: "fixture", ObservedAt: time.Date(2026, 11, 18, 7, 30, 0, 0, time.UTC)}
	operationTime := time.Date(2026, 11, 10, 12, 0, 0, 0, time.FixedZone("example-zone", 5*3600))
	paid, next := "2026-11-30", "2026-12-02"
	return AccountData{
		Account: domain.Account{
			Provider: "ipeye", ExternalID: "example-account", Name: "IPEYE", Observation: obs,
			Balance: &domain.Balance{Money: &domain.Money{Currency: "RUB"}, Observation: obs},
			Terms:   &domain.Terms{PaidThroughDate: &paid, NextChargeDate: &next, Observation: obs},
		},
		Invoices: []domain.Invoice{{ExternalID: "example-row", Money: &domain.Money{Minor: 12000, Currency: "RUB"}, Observation: obs}},
		Operations: []domain.Operation{{ExternalID: "example-row", Money: &domain.Money{Minor: -12000, Currency: "RUB"},
			OccurredAt: &operationTime, Observation: obs}},
	}
}
