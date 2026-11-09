package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Ошибки реестра.
var (
	// ErrNotFound — машины с таким id нет.
	ErrNotFound = errors.New("машина не найдена")
	// ErrIPTaken — машина с таким IP уже есть.
	ErrIPTaken = errors.New("машина с таким IP уже есть")
)

// sqliteConstraintUnique — расширенный код SQLITE_CONSTRAINT_UNIQUE.
const sqliteConstraintUnique = 2067

// machineSelect — машина вместе с состоянием из последнего снимка (machine_status):
// online определяется снимком, а не столбцом machines.is_online (он не используется);
// last_error_code — причина последнего неудачного снимка (ms.error_code). Пароль
// машины (ssh_password) — секрет: наружу только через Machine.SSHPassword.
//
// status_attempted_at — время последней попытки опроса состояния (collected_at снимка пишется и при неудаче);
// poll_paused_reason — причина паузы автоопроса (poll_pause).
const machineSelect = `SELECT m.id, m.name, m.ip, m.group_name, m.assignee, m.is_read_only, ms.online, m.last_seen_at,
	m.ssh_key_installed, m.ssh_host_key_sha256, m.ssh_password, ms.error_code, ms.collected_at, pp.reason,
	m.created_at, m.updated_at
	FROM machines m LEFT JOIN machine_status ms ON ms.machine_id = m.id
	LEFT JOIN poll_pause pp ON pp.machine_id = m.id`

// MachineFilter — условия списка машин. AfterID — курсор (машины с большим id).
type MachineFilter struct {
	Group   *string
	Online  *bool
	AfterID string
	Limit   int
}

// CreateMachine добавляет машину и пишет запись аудита в одной транзакции.
// Занятый IP — ErrIPTaken.
func (s *Store) CreateMachine(ctx context.Context, m domain.Machine, a domain.AuditRecord) error {
	pw, err := s.sealPassword(m.SSHPassword)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO machines
			(id, name, ip, group_name, assignee, is_read_only, ssh_password, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, m.Name, m.IP, nullText(m.Group), nullText(m.Assignee), boolInt(m.ReadOnly), nullString(pw),
			formatTime(m.CreatedAt), formatTime(m.UpdatedAt)); err != nil {
			return mapWriteError(err)
		}
		return appendAudit(ctx, tx, a, m.ID, m.CreatedAt)
	})
}

// GetMachine возвращает машину; нет такой — ErrNotFound.
func (s *Store) GetMachine(ctx context.Context, id string) (domain.Machine, error) {
	return scanMachine(s.db.QueryRowContext(ctx, machineSelect+" WHERE m.id = ?", id))
}

// ListMachines возвращает машины по возрастанию id (порядок добавления).
func (s *Store) ListMachines(ctx context.Context, f MachineFilter) ([]domain.Machine, error) {
	var (
		where []string
		args  []any
	)
	if f.AfterID != "" {
		where, args = append(where, "m.id > ?"), append(args, f.AfterID)
	}
	if f.Group != nil {
		where, args = append(where, "m.group_name = ?"), append(args, *f.Group)
	}
	if f.Online != nil {
		where, args = append(where, "ms.online = ?"), append(args, boolInt(*f.Online))
	}
	q := machineSelect
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY m.id LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("список машин: %w", err)
	}
	defer rows.Close()
	var out []domain.Machine
	for rows.Next() {
		m, err := scanMachine(rows)
		if err != nil {
			return nil, fmt.Errorf("список машин: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список машин: %w", err)
	}
	return out, nil
}

// UpdateMachine применяет изменения к машине и пишет аудит в одной транзакции.
// Нет машины — ErrNotFound, занятый IP — ErrIPTaken. Пустая строка в Group и
// Assignee сбрасывает значение.
func (s *Store) UpdateMachine(ctx context.Context, id string, p domain.MachinePatch, now time.Time,
	a domain.AuditRecord) (domain.Machine, error) {
	var out domain.Machine
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		m, err := scanMachine(tx.QueryRowContext(ctx, machineSelect+" WHERE m.id = ?", id))
		if err != nil {
			return err
		}
		applyPatch(&m, p)
		// Столбец пароля: из PATCH — шифруем новое значение (пустое сбрасывает), иначе
		// остаётся прочитанное из базы значение как есть (повторно не шифруется).
		if p.Password != nil {
			pw, err := s.sealPassword(m.SSHPassword)
			if err != nil {
				return err
			}
			m.SSHPassword = domain.Secret(pw)
		}
		m.UpdatedAt = now.UTC()
		if _, err := tx.ExecContext(ctx, `UPDATE machines
			SET name = ?, ip = ?, group_name = ?, assignee = ?, is_read_only = ?, ssh_password = ?, updated_at = ? WHERE id = ?`,
			m.Name, m.IP, nullText(m.Group), nullText(m.Assignee), boolInt(m.ReadOnly), secretOrNil(m.SSHPassword),
			formatTime(m.UpdatedAt), id); err != nil {
			return mapWriteError(err)
		}
		if err := appendAudit(ctx, tx, a, id, m.UpdatedAt); err != nil {
			return err
		}
		if p.Password != nil {
			// Новый пароль — новый шанс: пауза автоопроса после отказа во входе снимается.
			if err := resumePoll(ctx, tx, id, m.UpdatedAt, a.RequestID, "пароль машины изменён"); err != nil {
				return err
			}
			m.PollPausedReason = nil
		}
		out = m
		return nil
	})
	return out, err
}

// DeleteMachine удаляет машину из реестра и пишет аудит в одной транзакции.
// Записи аудита об этой машине остаются.
func (s *Store) DeleteMachine(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM machines WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("удаление машины: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		return appendAudit(ctx, tx, a, id, now)
	})
}

// ImportMachines добавляет машины, IP которых ещё нет в реестре (остальные
// считаются пропущенными), и пишет одну запись аудита с итогом. dryRun —
// только посчитать, ничего не записывая.
func (s *Store) ImportMachines(ctx context.Context, ms []domain.Machine, dryRun bool, now time.Time,
	a domain.AuditRecord) (created, skipped int, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		created, skipped = 0, 0
		for _, m := range ms {
			var taken int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM machines WHERE ip = ?", m.IP).Scan(&taken); err != nil {
				return fmt.Errorf("импорт: проверка IP: %w", err)
			}
			if taken > 0 {
				skipped++
				continue
			}
			created++
			if dryRun {
				continue
			}
			pw, err := s.sealPassword(m.SSHPassword)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO machines
				(id, name, ip, group_name, assignee, is_read_only, ssh_password, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				m.ID, m.Name, m.IP, nullText(m.Group), nullText(m.Assignee), boolInt(m.ReadOnly), nullString(pw),
				formatTime(m.CreatedAt), formatTime(m.UpdatedAt)); err != nil {
				return mapWriteError(err)
			}
		}
		if dryRun {
			return nil
		}
		a.Detail = fmt.Sprintf("создано %d, пропущено %d", created, skipped)
		return appendAudit(ctx, tx, a, "", now)
	})
	return created, skipped, err
}

func applyPatch(m *domain.Machine, p domain.MachinePatch) {
	if p.Name != nil {
		m.Name = *p.Name
	}
	if p.IP != nil {
		m.IP = *p.IP
	}
	if p.Group != nil {
		m.Group = textOrNil(*p.Group)
	}
	if p.Assignee != nil {
		m.Assignee = textOrNil(*p.Assignee)
	}
	if p.ReadOnly != nil {
		m.ReadOnly = *p.ReadOnly
	}
	if p.Password != nil {
		m.SSHPassword = *p.Password
	}
}

type rowScanner interface{ Scan(dest ...any) error }

func scanMachine(r rowScanner) (domain.Machine, error) {
	var (
		m                       domain.Machine
		group, assignee, seen   sql.NullString
		hostKey, sshPw, lastErr sql.NullString
		attempted, paused       sql.NullString
		readOnly, keyInstall    int
		online                  sql.NullInt64
		createdAt, updatedAt    string
	)
	err := r.Scan(&m.ID, &m.Name, &m.IP, &group, &assignee, &readOnly, &online, &seen, &keyInstall, &hostKey, &sshPw,
		&lastErr, &attempted, &paused, &createdAt, &updatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.Machine{}, ErrNotFound
	case err != nil:
		return domain.Machine{}, fmt.Errorf("чтение машины: %w", err)
	}
	m.ReadOnly, m.SSHKeyInstalled, m.SSHHostKeySHA256 = readOnly == 1, keyInstall == 1, hostKey.String
	m.SSHPassword = domain.Secret(sshPw.String)
	if lastErr.Valid {
		m.LastErrorCode = &lastErr.String
	}
	if paused.Valid {
		m.PollPausedReason = &paused.String
	}
	if attempted.Valid {
		t, err := time.Parse(time.RFC3339Nano, attempted.String)
		if err != nil {
			return domain.Machine{}, fmt.Errorf("чтение машины: collected_at: %w", err)
		}
		m.StatusAttemptedAt = &t
	}
	if group.Valid {
		m.Group = &group.String
	}
	if assignee.Valid {
		m.Assignee = &assignee.String
	}
	if online.Valid {
		v := online.Int64 == 1
		m.Online = &v
	}
	if seen.Valid {
		t, err := time.Parse(time.RFC3339Nano, seen.String)
		if err != nil {
			return domain.Machine{}, fmt.Errorf("чтение машины: last_seen_at: %w", err)
		}
		m.LastSeenAt = &t
	}
	if m.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return domain.Machine{}, fmt.Errorf("чтение машины: created_at: %w", err)
	}
	if m.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return domain.Machine{}, fmt.Errorf("чтение машины: updated_at: %w", err)
	}
	return m, nil
}

// mapWriteError переводит нарушение уникальности IP в ErrIPTaken.
func mapWriteError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
		return ErrIPTaken
	}
	return fmt.Errorf("запись машины: %w", err)
}

func textOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullText(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// secretOrNil — секрет для SQL: пустой (не задан) — NULL.
func secretOrNil(s domain.Secret) any {
	return nullText(s.Ptr())
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// inTx выполняет fn в транзакции: ошибка — откат, успех — фиксация.
func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("транзакция: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("транзакция: %w", err)
	}
	return nil
}

// ListMachineOSNames возвращает название ОС из последнего снимка состояния каждой машины (карта по id машины; машины
// без названия в карту не попадают). Читается одним запросом из сохранённых данных, по SSH не ходит.
func (s *Store) ListMachineOSNames(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT machine_id, json_extract(data, '$.os.name') FROM machine_status
		WHERE data IS NOT NULL AND json_extract(data, '$.os.name') IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("названия ОС машин: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("названия ОС машин: %w", err)
		}
		if name != "" {
			out[id] = name
		}
	}
	return out, rows.Err()
}
