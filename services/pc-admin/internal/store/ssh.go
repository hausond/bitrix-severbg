package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// sqliteConstraintForeignKey — расширенный код SQLITE_CONSTRAINT_FOREIGNKEY.
const sqliteConstraintForeignKey = 787

// SaveStatus сохраняет снимок состояния машины. Удачный опрос (Online) записывает
// характеристики и обновляет machines.last_seen_at; неудачный оставляет прежние
// характеристики. Машины нет (удалена во время опроса) — ErrNotFound.
func (s *Store) SaveStatus(ctx context.Context, st domain.MachineStatus) error {
	var data any
	if st.System != nil {
		raw, err := json.Marshal(st.System)
		if err != nil {
			return fmt.Errorf("снимок состояния: %w", err)
		}
		data = string(raw)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO machine_status (machine_id, collected_at, online, data, error_code)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (machine_id) DO UPDATE SET collected_at = excluded.collected_at, online = excluded.online,
				error_code = excluded.error_code, data = COALESCE(excluded.data, machine_status.data)`,
			st.MachineID, formatTime(st.CollectedAt), boolInt(st.Online), data, nullString(st.ErrorCode))
		if err != nil {
			var se *sqlite.Error
			if errors.As(err, &se) && se.Code() == sqliteConstraintForeignKey {
				return ErrNotFound
			}
			return fmt.Errorf("снимок состояния: %w", err)
		}
		if !st.Online {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE machines SET last_seen_at = ? WHERE id = ?",
			formatTime(st.CollectedAt), st.MachineID); err != nil {
			return fmt.Errorf("снимок состояния: last_seen_at: %w", err)
		}
		return nil
	})
}

// GetStatus возвращает последний снимок; ok == false — машину ещё не опрашивали
// (или её нет: наличие машины проверяет вызывающий).
func (s *Store) GetStatus(ctx context.Context, machineID string) (st domain.MachineStatus, ok bool, err error) {
	var (
		at, errCode, data sql.NullString
		online            int
	)
	err = s.db.QueryRowContext(ctx, "SELECT collected_at, online, data, error_code FROM machine_status WHERE machine_id = ?",
		machineID).Scan(&at, &online, &data, &errCode)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.MachineStatus{}, false, nil
	case err != nil:
		return domain.MachineStatus{}, false, fmt.Errorf("чтение снимка состояния: %w", err)
	}
	st = domain.MachineStatus{MachineID: machineID, Online: online == 1, ErrorCode: errCode.String}
	if st.CollectedAt, err = time.Parse(time.RFC3339Nano, at.String); err != nil {
		return domain.MachineStatus{}, false, fmt.Errorf("чтение снимка состояния: collected_at: %w", err)
	}
	if data.Valid {
		var sys domain.SystemStatus
		if err := json.Unmarshal([]byte(data.String), &sys); err != nil {
			return domain.MachineStatus{}, false, fmt.Errorf("чтение снимка состояния: data: %w", err)
		}
		st.System = &sys
	}
	return st, true, nil
}

// PinHostKey запоминает отпечаток ключа хоста, если он ещё не запомнен (TOFU).
// Возвращает pinned == false, когда отпечаток уже есть (другое подключение успело раньше).
func (s *Store) PinHostKey(ctx context.Context, machineID, fingerprint string) (pinned bool, err error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE machines SET ssh_host_key_sha256 = ? WHERE id = ? AND ssh_host_key_sha256 IS NULL", fingerprint, machineID)
	if err != nil {
		return false, fmt.Errorf("запоминание отпечатка хоста: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ClearHostKey сбрасывает запомненный отпечаток хоста и пишет аудит в одной
// транзакции. Нет машины — ErrNotFound.
func (s *Store) ClearHostKey(ctx context.Context, machineID string, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE machines SET ssh_host_key_sha256 = NULL, updated_at = ? WHERE id = ?",
			formatTime(now), machineID)
		if err != nil {
			return fmt.Errorf("сброс отпечатка хоста: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		if err := appendAudit(ctx, tx, a, machineID, now); err != nil {
			return err
		}
		return resumePoll(ctx, tx, machineID, now, a.RequestID, "отпечаток хоста сброшен")
	})
}

// MarkKeyInstalled ставит ssh_key_installed = 1 (ключ установлен и проверен входом
// по ключу), стирает пароль машины (ssh_password = NULL: вход дальше идёт по ключу) и
// пишет аудит в одной транзакции. Если пароль был — вторая запись аудита фиксирует
// только факт стирания, без значения. Нет машины — ErrNotFound.
func (s *Store) MarkKeyInstalled(ctx context.Context, machineID string, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var hadPassword int
		err := tx.QueryRowContext(ctx, "SELECT ssh_password IS NOT NULL FROM machines WHERE id = ?", machineID).Scan(&hadPassword)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("отметка об установке ключа: %w", err)
		}
		res, err := tx.ExecContext(ctx, "UPDATE machines SET ssh_key_installed = 1, ssh_password = NULL, updated_at = ? WHERE id = ?",
			formatTime(now), machineID)
		if err != nil {
			return fmt.Errorf("отметка об установке ключа: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		if err := appendAudit(ctx, tx, a, machineID, now); err != nil {
			return err
		}
		if err := resumePoll(ctx, tx, machineID, now, a.RequestID, "служебный ключ установлен"); err != nil {
			return err
		}
		if hadPassword == 0 {
			return nil
		}
		erased := a
		erased.Detail = "пароль машины стёрт после установки ключа"
		return appendAudit(ctx, tx, erased, machineID, now)
	})
}
