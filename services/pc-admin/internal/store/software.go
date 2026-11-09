package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// ReplaceSoftware атомарно заменяет сохранённый список ПО машины новым и записывает
// состояние списка (время, число записей, обрезан ли, без ошибки). Старый список
// удаляется только в той же транзакции, что и запись нового: до фиксации читатели
// видят прежний. Машины нет (удалена во время опроса) — ErrNotFound.
func (s *Store) ReplaceSoftware(ctx context.Context, machineID string, at time.Time, inv domain.SoftwareInventory) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Сначала состояние: внешний ключ сразу покажет, что машины нет.
		if _, err := tx.ExecContext(ctx, `INSERT INTO machine_software_meta (machine_id, collected_at, count, truncated, error_code)
			VALUES (?, ?, ?, ?, NULL)
			ON CONFLICT (machine_id) DO UPDATE SET collected_at = excluded.collected_at, count = excluded.count,
				truncated = excluded.truncated, error_code = NULL`,
			machineID, formatTime(at), len(inv.Items), boolInt(inv.Truncated)); err != nil {
			return mapSoftwareError(err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM machine_software WHERE machine_id = ?", machineID); err != nil {
			return fmt.Errorf("замена списка ПО: удаление старого: %w", err)
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO machine_software (machine_id, name, version, publisher, install_date, arch)
			VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("замена списка ПО: %w", err)
		}
		defer stmt.Close()
		for _, it := range inv.Items {
			if _, err := stmt.ExecContext(ctx, machineID, it.Name, it.Version, it.Publisher, nullText(it.InstallDate), it.Arch); err != nil {
				return fmt.Errorf("замена списка ПО: запись: %w", err)
			}
		}
		return nil
	})
}

// MarkSoftwareError записывает причину неудачи опроса ПО, не трогая сохранённый список
// и его состояние (время, число записей). Опроса ещё не было — создаёт состояние с
// пустым временем. Машины нет — ErrNotFound.
func (s *Store) MarkSoftwareError(ctx context.Context, machineID, code string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO machine_software_meta (machine_id, collected_at, count, truncated, error_code)
		VALUES (?, NULL, 0, 0, ?)
		ON CONFLICT (machine_id) DO UPDATE SET error_code = excluded.error_code`, machineID, code)
	if err != nil {
		return mapSoftwareError(err)
	}
	return nil
}

func mapSoftwareError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintForeignKey {
		return ErrNotFound
	}
	return fmt.Errorf("состояние списка ПО: %w", err)
}

// GetSoftwareState возвращает состояние списка ПО машины; опросов не было — пустое
// состояние (CollectedAt nil, Count 0). Наличие машины проверяет вызывающий.
func (s *Store) GetSoftwareState(ctx context.Context, machineID string) (domain.SoftwareState, error) {
	st := domain.SoftwareState{MachineID: machineID}
	var (
		at, code  sql.NullString
		truncated int
	)
	err := s.db.QueryRowContext(ctx, "SELECT collected_at, count, truncated, error_code FROM machine_software_meta WHERE machine_id = ?",
		machineID).Scan(&at, &st.Count, &truncated, &code)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var aerr error
		st.AttemptedAt, aerr = s.attemptedAt(ctx, machineID, domain.PollSoftware, nil)
		return st, aerr
	case err != nil:
		return domain.SoftwareState{}, fmt.Errorf("чтение состояния списка ПО: %w", err)
	}
	st.Truncated, st.ErrorCode = truncated == 1, code.String
	if at.Valid {
		t, err := time.Parse(time.RFC3339Nano, at.String)
		if err != nil {
			return domain.SoftwareState{}, fmt.Errorf("чтение состояния списка ПО: collected_at: %w", err)
		}
		st.CollectedAt = &t
	}
	if st.AttemptedAt, err = s.attemptedAt(ctx, machineID, domain.PollSoftware, st.CollectedAt); err != nil {
		return domain.SoftwareState{}, err
	}
	return st, nil
}

// ListSoftware возвращает весь сохранённый список ПО машины в порядке domain.SortSoftware
// (не больше domain.MaxSoftwareItems записей). Фильтр и страницы — на вызывающем.
func (s *Store) ListSoftware(ctx context.Context, machineID string) ([]domain.SoftwareItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, version, publisher, install_date, arch FROM machine_software
		WHERE machine_id = ?`, machineID)
	if err != nil {
		return nil, fmt.Errorf("список ПО машины: %w", err)
	}
	defer rows.Close()
	out := []domain.SoftwareItem{}
	for rows.Next() {
		var (
			it   domain.SoftwareItem
			date sql.NullString
		)
		if err := rows.Scan(&it.Name, &it.Version, &it.Publisher, &date, &it.Arch); err != nil {
			return nil, fmt.Errorf("список ПО машины: %w", err)
		}
		if date.Valid {
			it.InstallDate = &date.String
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список ПО машины: %w", err)
	}
	domain.SortSoftware(out)
	return out, nil
}

// SoftwareVersions возвращает сводку по всем машинам: для каждой пары «название, версия» —
// на скольких машинах она стоит, и для каждого названия — число различных машин (любая версия).
// Фильтр и группировка — в domain.GroupSoftware.
func (s *Store) SoftwareVersions(ctx context.Context) (rows []domain.SoftwareVersionRow, machinesByName map[string]int, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	vr, err := tx.QueryContext(ctx, "SELECT name, version, count(DISTINCT machine_id) FROM machine_software GROUP BY name, version")
	if err != nil {
		return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
	}
	defer vr.Close()
	for vr.Next() {
		var r domain.SoftwareVersionRow
		if err := vr.Scan(&r.Name, &r.Version, &r.Machines); err != nil {
			return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
		}
		rows = append(rows, r)
	}
	if err := vr.Err(); err != nil {
		return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
	}

	nr, err := tx.QueryContext(ctx, "SELECT name, count(DISTINCT machine_id) FROM machine_software GROUP BY name")
	if err != nil {
		return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
	}
	defer nr.Close()
	machinesByName = make(map[string]int)
	for nr.Next() {
		var (
			name string
			n    int
		)
		if err := nr.Scan(&name, &n); err != nil {
			return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
		}
		machinesByName[name] = n
	}
	if err := nr.Err(); err != nil {
		return nil, nil, fmt.Errorf("сводка по ПО: %w", err)
	}
	return rows, machinesByName, nil
}

// SoftwareMachines возвращает машины, на которых стоит программа с точным названием name
// (и версией version, если она задана; пустая строка — версия не указана). Машина с двумя
// версиями даёт две строки. Не больше domain.MaxSoftwareMachines строк. Ответственный в выборку не входит.
func (s *Store) SoftwareMachines(ctx context.Context, name string, version *string) ([]domain.SoftwareMachine, error) {
	q := `SELECT DISTINCT m.id, m.name, m.ip, m.group_name, sw.version
		FROM machine_software sw JOIN machines m ON m.id = sw.machine_id
		WHERE sw.name = ?`
	args := []any{name}
	if version != nil {
		q += " AND sw.version = ?"
		args = append(args, *version)
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY m.name, m.ip, sw.version LIMIT ?", append(args, domain.MaxSoftwareMachines)...)
	if err != nil {
		return nil, fmt.Errorf("машины с программой: %w", err)
	}
	defer rows.Close()
	out := []domain.SoftwareMachine{}
	for rows.Next() {
		var (
			m     domain.SoftwareMachine
			group sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.Name, &m.IP, &group, &m.Version); err != nil {
			return nil, fmt.Errorf("машины с программой: %w", err)
		}
		if group.Valid {
			m.Group = &group.String
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("машины с программой: %w", err)
	}
	return out, nil
}
