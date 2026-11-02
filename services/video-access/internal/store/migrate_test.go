package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/requests"
)

// initSQL — текст 0001_init.sql: такую схему создавал код до миграций.
func initSQL(t *testing.T) string {
	t.Helper()
	data, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// legacyDB создаёт базу «как до миграций»: схема ddl, одна заявка, без schema_migrations.
func legacyDB(t *testing.T, ddl string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests (deal_id, mode, status, created_at, updated_at) VALUES (7, 'shadow', 'done', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	return path
}

// allMigrations — все миграции по порядку.
const allMigrations = "0001_init,0002_idempotency_keys"

func versions(t *testing.T, s *Store) []string {
	t.Helper()
	v, err := queryStrings(context.Background(), s.db, "SELECT name FROM schema_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrate_EmptyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(t, s); strings.Join(got, ",") != allMigrations {
		t.Fatalf("применённые миграции: %v", got)
	}
	s.Close()
	// Повторное открытие ничего не применяет заново.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := versions(t, s); strings.Join(got, ",") != allMigrations {
		t.Fatalf("после повторного открытия: %v", got)
	}
}

func TestMigrate_LegacyDatabaseAdopted(t *testing.T) {
	path := legacyDB(t, initSQL(t))
	s, err := Open(path)
	if err != nil {
		t.Fatalf("база в прежней схеме должна признаваться: %v", err)
	}
	defer s.Close()
	// 0001 отмечена применённой (схема совпала), следующие применены поверх.
	if got := versions(t, s); strings.Join(got, ",") != allMigrations {
		t.Fatalf("0001 не отмечена применённой: %v", got)
	}
	r, ok, err := s.Get(context.Background(), 7)
	if err != nil || !ok || r.Status != requests.StatusDone {
		t.Fatalf("данные базы потеряны: %+v %v %v", r, ok, err)
	}
}

func TestMigrate_LegacyDatabaseMismatch(t *testing.T) {
	base := initSQL(t)
	// База до шага 6 (без колонок напоминаний) и база с посторонней колонкой — отказ.
	old := strings.Replace(base, `
	request_ref     TEXT    NOT NULL DEFAULT '',
	waiting_since   INTEGER NOT NULL DEFAULT 0,`, "", 1)
	extra := strings.Replace(base, "	label      TEXT    NOT NULL DEFAULT '',", "	label      TEXT    NOT NULL DEFAULT '',\n	note       TEXT,", 1)
	if old == base || extra == base {
		t.Fatal("в 0001_init.sql не найдены строки для подмены")
	}
	for name, c := range map[string]struct {
		ddl  string
		want []string
	}{
		"нет колонок":    {old, []string{"requests: нет колонка request_ref", "requests: нет колонка waiting_since"}},
		"лишняя колонка": {extra, []string{"test_objects: лишняя колонка note"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Open(legacyDB(t, c.ddl))
			if !errors.Is(err, ErrSchemaMismatch) {
				t.Fatalf("ожидался ErrSchemaMismatch, получено %v", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("в ошибке нет %q: %v", w, err)
				}
			}
		})
	}
}
