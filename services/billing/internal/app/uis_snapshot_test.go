package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/services/billing/internal/config"
	"bitrix-auto/services/billing/internal/provider"
	"bitrix-auto/services/billing/internal/store"
)

func TestUISSnapshotKeepsLastObservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "uis-balance.json")
	dbPath := filepath.Join(dir, "billing.db")
	open := func() *store.Store {
		db, err := store.Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	p := integrations(config.Sync{UIS: &config.UIS{
		Account: config.Account{ID: "42"}, Currency: "RUB", SnapshotDir: dir,
	}}, nil)[0]
	first := time.Now().UTC().Add(-2 * time.Hour)
	second := first.Add(time.Hour)
	valid := func(at time.Time, minor int64) string {
		return fmt.Sprintf(`{"app_id":42,"currency":"RUB","balance_minor":%d,"observed_at":%q}`, minor, at.Format(time.RFC3339Nano))
	}
	apply := func(payload string, wantError bool) {
		t.Helper()
		if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.refreshBalance(ctx, db); (err != nil) != wantError {
			t.Fatalf("unexpected refresh result: %v", err)
		}
	}
	check := func(at time.Time, minor int64) {
		t.Helper()
		accounts, err := db.ListAccounts(ctx, 0, 10)
		if err != nil || len(accounts) != 1 {
			t.Fatalf("list accounts: len=%d, err=%v", len(accounts), err)
		}
		a := accounts[0]
		if a.Balance == nil || a.Balance.Money == nil || a.Balance.Money.Minor != minor ||
			a.Balance.Money.Currency != "RUB" || a.Observation.Source != provider.UISSnapshotSource ||
			a.Balance.Observation.Source != provider.UISSnapshotSource ||
			!a.Observation.ObservedAt.Equal(at) || !a.Balance.Observation.ObservedAt.Equal(at) {
			t.Fatalf("unexpected UIS observation: %+v", a)
		}
	}
	apply(valid(first, 0), false)
	check(first, 0)
	apply(valid(second, -12), false)
	check(second, -12)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	defer db.Close()
	apply(valid(second, 52), false)
	apply(valid(first, 43), false)
	apply("{", true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := p.refreshBalance(ctx, db); err == nil {
		t.Fatal("missing snapshot must return an error")
	}
	check(second, -12)
}
