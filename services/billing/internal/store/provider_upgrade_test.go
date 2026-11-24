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

func TestOpen_ProviderMigrationPreservesExistingBalance(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "billing.db")
	baseDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer baseDB.Close()
	initial, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, baseDB, fstest.MapFS{"migrations/0001_init.sql": {Data: initial}}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	if _, err := baseDB.ExecContext(ctx, `INSERT INTO accounts VALUES (1, 'mango_office', 'existing', 'MANGO OFFICE', 'fixture', ?);
		INSERT INTO balances VALUES (1, 0, 'RUB', 'fixture', ?)`, formatTime(at), formatTime(at)); err != nil {
		t.Fatal(err)
	}
	if err := baseDB.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	accounts, err := db.ListAccounts(ctx, 0, 10)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("чтение аккаунта после миграции: %+v, %v", accounts, err)
	}
	b := accounts[0].Balance
	if b == nil || b.EffectiveAt != nil || b.Money == nil || *b.Money != (domain.Money{Minor: 0, Currency: "RUB"}) ||
		!b.Observation.ObservedAt.Equal(at) {
		t.Fatalf("миграция изменила предыдущий баланс: %+v", b)
	}
}
