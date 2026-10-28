package store

import (
	"context"
	"time"
)

// TestObject — тестовый объект CRM, созданный командой testdeals (шаг 7.11).
// Только ID и метка вида «A», «контакт A» — без ПДн.
type TestObject struct {
	Kind      string // deal | contact
	ID        int64
	Label     string
	CreatedAt time.Time
	DeletedAt time.Time // нулевое — ещё в портале
}

// AddTestObject записывает созданный тестовый объект; повторная запись не меняет существующую.
func (s *Store) AddTestObject(ctx context.Context, kind string, id int64, label string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO test_objects (kind, id, label, created_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(kind, id) DO NOTHING`, kind, id, label, ms(s.now()))
	return err
}

// MarkTestObjectDeleted отмечает, что объект удалён из портала.
func (s *Store) MarkTestObjectDeleted(ctx context.Context, kind string, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE test_objects SET deleted_at = ? WHERE kind = ? AND id = ?`,
		ms(s.now()), kind, id)
	return err
}

// TestObjects возвращает тестовые объекты в порядке создания; onlyLive — только не удалённые.
func (s *Store) TestObjects(ctx context.Context, onlyLive bool) ([]TestObject, error) {
	q := `SELECT kind, id, label, created_at, deleted_at FROM test_objects`
	if onlyLive {
		q += ` WHERE deleted_at = 0`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TestObject
	for rows.Next() {
		var o TestObject
		var created, deleted int64
		if err := rows.Scan(&o.Kind, &o.ID, &o.Label, &created, &deleted); err != nil {
			return nil, err
		}
		o.CreatedAt, o.DeletedAt = fromMS(created), fromMS(deleted)
		out = append(out, o)
	}
	return out, rows.Err()
}
