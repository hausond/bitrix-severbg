package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestOpen_MigrationsAndPragmas(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "billing #1.db")
	for attempt := 0; attempt < 2; attempt++ {
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Ready(ctx); err != nil {
			t.Fatal(err)
		}
		checkValue(t, store.db, "SELECT count(*) FROM schema_migrations", "3")
		checkValue(t, store.db, "PRAGMA journal_mode", "wal")
		checkValue(t, store.db, "PRAGMA busy_timeout", "5000")
		checkValue(t, store.db, "PRAGMA foreign_keys", "1")
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrate_UpgradeAndRollback(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	first, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	second, err := migrationFiles.ReadFile("migrations/0002_provider_observations.sql")
	if err != nil {
		t.Fatal(err)
	}
	third, err := migrationFiles.ReadFile("migrations/0003_manual_billing.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"migrations/0003_manual_billing.sql":        {Data: third},
		"migrations/0001_init.sql":                  {Data: first},
		"migrations/0002_provider_observations.sql": {Data: second},
		"migrations/0004_test.sql":                  {Data: []byte("CREATE TABLE test_upgrade (id INTEGER PRIMARY KEY)")},
		"migrations/0005_test.sql":                  {Data: []byte("INVALID SQL")},
	}
	if err := migrate(ctx, s.db, files); err == nil {
		t.Fatal("миграция с невалидным SQL прошла")
	}
	checkValue(t, s.db, "SELECT count(*) FROM schema_migrations", "3")
	checkValue(t, s.db, "SELECT count(*) FROM sqlite_schema WHERE name = 'test_upgrade'", "0")
	delete(files, "migrations/0005_test.sql")
	if err := migrate(ctx, s.db, files); err != nil {
		t.Fatal(err)
	}
	checkValue(t, s.db, "SELECT max(version) FROM schema_migrations", "4")
	checkValue(t, s.db, "SELECT count(*) FROM sqlite_schema WHERE name = 'test_upgrade'", "1")
	if err := migrate(ctx, s.db, migrationFiles); err == nil {
		t.Fatal("приложение приняло более новую схему")
	}
}

func checkValue(t *testing.T, db *sql.DB, query, want string) {
	t.Helper()
	var got string
	if err := db.QueryRowContext(context.Background(), query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: получено %q, %v, ожидалось %q", query, got, err, want)
	}
}

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
