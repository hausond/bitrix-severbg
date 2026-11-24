package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store владеет подключением к локальной базе биллинга.
type Store struct {
	db *sql.DB
}

// Open открывает SQLite и применяет встроенные миграции до приёма запросов.
func Open(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" || strings.HasPrefix(filepath.ToSlash(path), "//") {
		return nil, errors.New("BILLING_DB_PATH должен указывать на локальный файл")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("путь SQLite: %w", err)
	}
	uriPath := filepath.ToSlash(abs)
	if filepath.VolumeName(abs) != "" {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_txlock=immediate"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("открытие SQLite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, migrationFiles); err != nil {
		db.Close()
		return nil, fmt.Errorf("миграции SQLite: %w", err)
	}
	return &Store{db: db}, nil
}

// Close закрывает подключение к базе.
func (s *Store) Close() error { return s.db.Close() }

// Ready проверяет доступность таблиц, с которыми работает API.
func (s *Store) Ready(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT 1 FROM accounts, balances, terms, invoices, operations, services, service_snapshots, subscriptions, manual_creates LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

// В строках фиксирована точность, чтобы сравнение в SQLite сохраняло порядок времени.
const timestamp = "2006-01-02T15:04:05.000000000Z"

func formatTime(t time.Time) string { return t.UTC().Format(timestamp) }

func timeValue(t *time.Time) *string {
	if t == nil {
		return nil
	}
	value := formatTime(*t)
	return &value
}
