package store

import (
	"context"
	"fmt"
)

// Виды тестовых объектов.
const (
	KindContact = "contact"
	KindDeal    = "deal"
)

// AddTestObject заносит объект в реестр тестовых объектов (повторно — без ошибки).
func (s *Store) AddTestObject(ctx context.Context, kind string, id int64, caller string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO test_objects (kind, id, caller, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (kind, id) DO UPDATE SET deleted_at = NULL`,
		kind, id, caller, formatTime(s.now()))
	if err != nil {
		return fmt.Errorf("реестр тестовых объектов: %s %d: %w", kind, id, err)
	}
	return nil
}

// IsTestObject — объект есть в реестре и не удалён.
func (s *Store) IsTestObject(ctx context.Context, kind string, id int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		"SELECT count(*) FROM test_objects WHERE kind = ? AND id = ? AND deleted_at IS NULL", kind, id).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("реестр тестовых объектов: %s %d: %w", kind, id, err)
	}
	return n > 0, nil
}

// MarkTestObjectDeleted помечает объект удалённым (после удаления в портале).
func (s *Store) MarkTestObjectDeleted(ctx context.Context, kind string, id int64) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE test_objects SET deleted_at = ? WHERE kind = ? AND id = ? AND deleted_at IS NULL",
		formatTime(s.now()), kind, id)
	if err != nil {
		return fmt.Errorf("реестр тестовых объектов: %s %d: %w", kind, id, err)
	}
	return nil
}
