package store

import (
	"context"
	"database/sql"
	"errors"
)

const (
	fixtureSource  = "fixture"
	ProviderSource = "provider_api"
)

var errDataMode = errors.New("для демонстрационных и рабочих данных нужны отдельные SQLite-файлы")

type modeReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// CheckDataMode проверяет, что для записи выбран SQLite-файл нужного режима.
func (s *Store) CheckDataMode(ctx context.Context, demo bool) error {
	return checkDataMode(ctx, s.db, demo)
}

func checkDataMode(ctx context.Context, db modeReader, demo bool) error {
	var conflict bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM accounts WHERE (source = ?) <> ?
	)`, fixtureSource, demo).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return errDataMode
	}
	return nil
}
