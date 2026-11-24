package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

func TestCreateManualAccount_ConcurrentReplayAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "billing.db")
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	first, second := open(), open()
	key := domain.ManualKey{Caller: "operator", Key: "example-create"}
	account := domain.Account{Provider: "ipeye", Name: "Пример"}
	type response struct {
		result domain.ManualResult[domain.Account]
		err    error
	}
	start := make(chan struct{})
	results := make(chan response, 2)
	for _, db := range []*Store{first, second} {
		go func(db *Store) {
			<-start
			result, err := db.CreateManualAccount(ctx, key, account)
			results <- response{result, err}
		}(db)
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.result.ID < 1 || a.result.ID != b.result.ID ||
		a.result.Value != b.result.Value || a.result.Replayed == b.result.Replayed {
		t.Fatalf("параллельные результаты создания: %+v и %+v", a, b)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	result, err := reopened.CreateManualAccount(ctx, key, account)
	if err != nil || !result.Replayed || result.Value != a.result.Value || result.ID != a.result.ID {
		t.Fatalf("результат повтора после повторного открытия: %+v, %v", result, err)
	}
	key.Caller = "another-operator"
	independent, err := reopened.CreateManualAccount(ctx, key, account)
	if err != nil || independent.Replayed || independent.ID == result.ID {
		t.Fatalf("один ключ у разных вызывающих: %+v, %v", independent, err)
	}
}

func TestOpen_ManualMigrationPreservesVersionTwoData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "billing.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	files := fstest.MapFS{}
	for _, name := range []string{"migrations/0001_init.sql", "migrations/0002_provider_observations.sql"} {
		data, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	if err := migrate(ctx, old, files); err != nil {
		t.Fatal(err)
	}
	obs := domain.Observation{Source: ProviderSource, ObservedAt: time.Date(2026, 11, 21, 6, 0, 0, 0, time.UTC)}
	account := domain.Account{Provider: "regru", ExternalID: "example-reg", Name: "Рег.ру", Observation: obs}
	if err := (&Store{db: old}).Save(ctx, []AccountData{{
		Account: account,
		Invoices: []domain.Invoice{{ExternalID: "example-existing-invoice", Observation: obs,
			Money: &domain.Money{Minor: 100, Currency: "RUB"}}},
		Operations: []domain.Operation{{ExternalID: "example-existing-operation", Observation: obs}},
		Services:   []domain.Service{{ServiceID: "42", Type: "domain"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	invoices, err := db.ListInvoices(ctx, 0, 10)
	if err != nil || len(invoices) != 1 || invoices[0].Status != nil || invoices[0].Number != nil ||
		invoices[0].Money == nil || invoices[0].Money.Minor != 100 {
		t.Fatalf("счета после миграции: %+v, %v", invoices, err)
	}
	operations, err := db.ListOperations(ctx, 0, 10)
	if err != nil || len(operations) != 1 || operations[0].Kind != nil || operations[0].InvoiceID != nil {
		t.Fatalf("операции после миграции: %+v, %v", operations, err)
	}
	services, err := db.ListServices(ctx, 0, 10)
	if err != nil || len(services) != 1 || services[0].ServiceID != "42" {
		t.Fatalf("сроки Рег.ру после миграции: %+v, %v", services, err)
	}
}
