package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// AuditEntry — сохранённая запись журнала аудита.
type AuditEntry struct {
	ID int64
	At time.Time
	domain.AuditRecord
}

// AuditFilter — условия выборки журнала. BeforeID — курсор (записи с меньшим
// номером; 0 — с самой новой).
type AuditFilter struct {
	MachineID string
	Actor     string
	BeforeID  int64
	Limit     int
}

// AppendAudit пишет запись аудита отдельно от изменения: для отказов и ошибок,
// после которых изменения реестра нет.
func (s *Store) AppendAudit(ctx context.Context, a domain.AuditRecord, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return appendAudit(ctx, tx, a, a.MachineID, now)
	})
}

// appendAudit пишет запись в транзакции tx; machineID пуст — действие над реестром целиком.
func appendAudit(ctx context.Context, tx *sql.Tx, a domain.AuditRecord, machineID string, now time.Time) error {
	// Пустое действие — «тихая» запись (фоновый автоопрос): в журнал не пишем.
	if a.Action == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log
		(at, actor, caller, action, machine_id, result, detail, request_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(now), a.Actor, a.Caller, a.Action, nullString(machineID), a.Result, nullString(a.Detail), a.RequestID); err != nil {
		return fmt.Errorf("запись аудита: %w", err)
	}
	return nil
}

// ListAudit возвращает записи журнала от новых к старым.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	var (
		where []string
		args  []any
	)
	if f.BeforeID > 0 {
		where, args = append(where, "id < ?"), append(args, f.BeforeID)
	}
	if f.MachineID != "" {
		where, args = append(where, "machine_id = ?"), append(args, f.MachineID)
	}
	if f.Actor != "" {
		where, args = append(where, "actor = ?"), append(args, f.Actor)
	}
	q := "SELECT id, at, actor, caller, action, machine_id, result, detail, request_id FROM audit_log"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY id DESC LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("журнал аудита: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var (
			e           AuditEntry
			at          string
			machine, dt sql.NullString
		)
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.Caller, &e.Action, &machine, &e.Result, &dt, &e.RequestID); err != nil {
			return nil, fmt.Errorf("журнал аудита: %w", err)
		}
		if e.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("журнал аудита: at: %w", err)
		}
		e.MachineID, e.Detail = machine.String, dt.String
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("журнал аудита: %w", err)
	}
	return out, nil
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
