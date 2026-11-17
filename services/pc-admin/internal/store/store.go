package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // драйвер "sqlite"

	"bitrix-auto/services/pc-admin/internal/secretbox"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store — база сервиса. Безопасна для горутин.
type Store struct {
	db  *sql.DB
	now func() time.Time
	// box шифрует пароли машин; nil — ключ шифрования не задан (пароль машине не задать).
	box *secretbox.Box
	// mon — пороги мониторинга роутеров (шаг 10.18c); нулевые значения заменяются значениями по умолчанию.
	mon MonitorConfig
}

// Option — необязательная настройка Open.
type Option func(*Store)

// WithSecretBox включает шифрование паролей машин в базе.
func WithSecretBox(b *secretbox.Box) Option { return func(s *Store) { s.box = b } }

// Open открывает базу (создаёт файл при необходимости) и применяет миграции.
// now — часы (для тестов); nil — time.Now.
func Open(ctx context.Context, path string, now func() time.Time, opts ...Option) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("не задан путь к базе")
	}
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("каталог базы %s: %w", filepath.Dir(path), err)
	}
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	// Одна запись за раз: SQLite всё равно сериализует запись, а так нет SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: now}
	for _, o := range opts {
		o(s)
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close закрывает базу.
func (s *Store) Close() error { return s.db.Close() }

// Ping проверяет, что база доступна (для /readyz).
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&n)
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		"CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
		return fmt.Errorf("миграции: %w", err)
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("миграции: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if err := s.apply(ctx, name); err != nil {
			return fmt.Errorf("миграция %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) apply(ctx context.Context, name string) error {
	version := strings.TrimSuffix(name, ".sql")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations WHERE version = ?", version).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	body, err := migrations.ReadFile("migrations/" + name)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)",
		version, formatTime(s.now())); err != nil {
		return err
	}
	return tx.Commit()
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
