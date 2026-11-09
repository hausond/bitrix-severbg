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

// Снимки портов и брандмауэра (этап б, часть 1) хранятся по образцу списка ПО: заменяются
// целиком в одной транзакции только после удачного опроса, при неудаче прежний остаётся.

// Таблицы состояния снимков (имена — константы, в запросы не попадает ничего из запросов API).
const (
	metaPorts    = "machine_ports_meta"
	metaFirewall = "machine_firewall_meta"
)

func mapSnapshotError(err error, what string) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintForeignKey {
		return ErrNotFound
	}
	return fmt.Errorf("%s: %w", what, err)
}

// upsertMeta записывает состояние снимка: время, число записей, обрезан ли, без ошибки.
func upsertMeta(ctx context.Context, tx *sql.Tx, table, machineID string, at time.Time, count int, truncated bool) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (machine_id, collected_at, count, truncated, error_code)
		VALUES (?, ?, ?, ?, NULL)
		ON CONFLICT (machine_id) DO UPDATE SET collected_at = excluded.collected_at, count = excluded.count,
			truncated = excluded.truncated, error_code = NULL`,
		machineID, formatTime(at), count, boolInt(truncated))
	return err
}

func markMetaError(ctx context.Context, db *sql.DB, table, machineID, code string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO `+table+` (machine_id, collected_at, count, truncated, error_code)
		VALUES (?, NULL, 0, 0, ?)
		ON CONFLICT (machine_id) DO UPDATE SET error_code = excluded.error_code`, machineID, code)
	return err
}

func readMeta(ctx context.Context, db *sql.DB, table, machineID, what string) (domain.SoftwareState, error) {
	st := domain.SoftwareState{MachineID: machineID}
	var (
		at, code  sql.NullString
		truncated int
	)
	err := db.QueryRowContext(ctx, "SELECT collected_at, count, truncated, error_code FROM "+table+" WHERE machine_id = ?",
		machineID).Scan(&at, &st.Count, &truncated, &code)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return st, nil
	case err != nil:
		return domain.SoftwareState{}, fmt.Errorf("чтение состояния %s: %w", what, err)
	}
	st.Truncated, st.ErrorCode = truncated == 1, code.String
	if at.Valid {
		t, err := time.Parse(time.RFC3339Nano, at.String)
		if err != nil {
			return domain.SoftwareState{}, fmt.Errorf("чтение состояния %s: collected_at: %w", what, err)
		}
		st.CollectedAt = &t
	}
	return st, nil
}

// ReplacePorts атомарно заменяет сохранённый снимок портов машины новым и записывает его состояние.
// Машины нет (удалена во время опроса) — ErrNotFound.
func (s *Store) ReplacePorts(ctx context.Context, machineID string, at time.Time, inv domain.PortInventory) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Сначала состояние: внешний ключ сразу покажет, что машины нет.
		if err := upsertMeta(ctx, tx, metaPorts, machineID, at, len(inv.Items), inv.Truncated); err != nil {
			return mapSnapshotError(err, "состояние снимка портов")
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM machine_ports WHERE machine_id = ?", machineID); err != nil {
			return fmt.Errorf("замена снимка портов: удаление старого: %w", err)
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO machine_ports (machine_id, proto, address, port, process, services)
			VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("замена снимка портов: %w", err)
		}
		defer stmt.Close()
		for _, e := range inv.Items {
			services, err := json.Marshal(append([]string{}, e.Services...))
			if err != nil {
				return fmt.Errorf("замена снимка портов: %w", err)
			}
			if _, err := stmt.ExecContext(ctx, machineID, e.Protocol, e.Address, e.Port, e.Process, string(services)); err != nil {
				return fmt.Errorf("замена снимка портов: запись: %w", err)
			}
		}
		return nil
	})
}

// MarkPortsError записывает причину неудачи опроса портов, не трогая сохранённый снимок и его состояние.
func (s *Store) MarkPortsError(ctx context.Context, machineID, code string) error {
	if err := markMetaError(ctx, s.db, metaPorts, machineID, code); err != nil {
		return mapSnapshotError(err, "состояние снимка портов")
	}
	return nil
}

// GetPortsState возвращает состояние снимка портов; опросов не было — пустое состояние.
func (s *Store) GetPortsState(ctx context.Context, machineID string) (domain.PortsState, error) {
	return s.metaState(ctx, metaPorts, domain.PollPorts, machineID, "снимка портов")
}

// ListPorts возвращает весь снимок портов машины в порядке domain.SortPorts (не больше domain.MaxPortItems).
func (s *Store) ListPorts(ctx context.Context, machineID string) ([]domain.PortEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT proto, address, port, process, services FROM machine_ports
		WHERE machine_id = ?`, machineID)
	if err != nil {
		return nil, fmt.Errorf("снимок портов машины: %w", err)
	}
	defer rows.Close()
	out := []domain.PortEntry{}
	for rows.Next() {
		var (
			e        domain.PortEntry
			services string
		)
		if err := rows.Scan(&e.Protocol, &e.Address, &e.Port, &e.Process, &services); err != nil {
			return nil, fmt.Errorf("снимок портов машины: %w", err)
		}
		if err := json.Unmarshal([]byte(services), &e.Services); err != nil {
			return nil, fmt.Errorf("снимок портов машины: службы: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("снимок портов машины: %w", err)
	}
	domain.SortPorts(out)
	return out, nil
}

// PortMachines возвращает слушающие точки порта по всем машинам (proto пусто — любой протокол): по строке на
// точку, порядок — имя машины, IP, протокол, адрес. Не больше domain.MaxPortMachines строк. Ответственный не входит.
func (s *Store) PortMachines(ctx context.Context, port int, proto string) ([]domain.PortMachine, error) {
	q := `SELECT m.id, m.name, m.ip, m.group_name, p.proto, p.address, p.port, p.process
		FROM machine_ports p JOIN machines m ON m.id = p.machine_id
		WHERE p.port = ?`
	args := []any{port}
	if proto != "" {
		q += " AND p.proto = ?"
		args = append(args, proto)
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY m.name, m.ip, p.proto, p.address LIMIT ?", append(args, domain.MaxPortMachines)...)
	if err != nil {
		return nil, fmt.Errorf("машины с портом: %w", err)
	}
	defer rows.Close()
	out := []domain.PortMachine{}
	for rows.Next() {
		var (
			m     domain.PortMachine
			group sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.Name, &m.IP, &group, &m.Protocol, &m.Address, &m.Port, &m.Process); err != nil {
			return nil, fmt.Errorf("машины с портом: %w", err)
		}
		if group.Valid {
			m.Group = &group.String
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("машины с портом: %w", err)
	}
	return out, nil
}

// ReplaceFirewall атомарно заменяет сохранённый снимок брандмауэра машины (профили и правила) новым.
// Машины нет — ErrNotFound.
func (s *Store) ReplaceFirewall(ctx context.Context, machineID string, at time.Time, snap domain.FirewallSnapshot) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := upsertMeta(ctx, tx, metaFirewall, machineID, at, len(snap.Rules), snap.Truncated); err != nil {
			return mapSnapshotError(err, "состояние снимка брандмауэра")
		}
		for _, t := range []string{"machine_firewall_rules", "machine_firewall_profiles"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+t+" WHERE machine_id = ?", machineID); err != nil {
				return fmt.Errorf("замена снимка брандмауэра: удаление старого: %w", err)
			}
		}
		for _, p := range snap.Profiles {
			if _, err := tx.ExecContext(ctx, `INSERT INTO machine_firewall_profiles
				(machine_id, profile, enabled, default_inbound, default_outbound) VALUES (?, ?, ?, ?, ?)`,
				machineID, p.Profile, boolInt(p.Enabled), p.DefaultInbound, p.DefaultOutbound); err != nil {
				return fmt.Errorf("замена снимка брандмауэра: профиль: %w", err)
			}
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO machine_firewall_rules (machine_id, name, display_name, direction,
			action, enabled, profile, protocol, local_ports, remote_ports, program, grp) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("замена снимка брандмауэра: %w", err)
		}
		defer stmt.Close()
		for _, r := range snap.Rules {
			if _, err := stmt.ExecContext(ctx, machineID, r.Name, r.DisplayName, r.Direction, r.Action, boolInt(r.Enabled),
				r.Profile, r.Protocol, r.LocalPorts, r.RemotePorts, r.Program, r.Group); err != nil {
				return fmt.Errorf("замена снимка брандмауэра: запись: %w", err)
			}
		}
		return nil
	})
}

// MarkFirewallError записывает причину неудачи опроса брандмауэра, не трогая сохранённый снимок.
func (s *Store) MarkFirewallError(ctx context.Context, machineID, code string) error {
	if err := markMetaError(ctx, s.db, metaFirewall, machineID, code); err != nil {
		return mapSnapshotError(err, "состояние снимка брандмауэра")
	}
	return nil
}

// GetFirewallState возвращает состояние снимка брандмауэра; опросов не было — пустое состояние.
func (s *Store) GetFirewallState(ctx context.Context, machineID string) (domain.FirewallState, error) {
	return s.metaState(ctx, metaFirewall, domain.PollFirewall, machineID, "снимка брандмауэра")
}

// metaState читает состояние снимка и добавляет время последней попытки опроса (AttemptedAt).
func (s *Store) metaState(ctx context.Context, table string, kind domain.PollKind, machineID, what string) (domain.SoftwareState, error) {
	st, err := readMeta(ctx, s.db, table, machineID, what)
	if err != nil {
		return domain.SoftwareState{}, err
	}
	if st.AttemptedAt, err = s.attemptedAt(ctx, machineID, kind, st.CollectedAt); err != nil {
		return domain.SoftwareState{}, err
	}
	return st, nil
}

// ListFirewall возвращает профили и все правила снимка машины (правила — в порядке domain.SortFirewallRules).
func (s *Store) ListFirewall(ctx context.Context, machineID string) ([]domain.FirewallProfile, []domain.FirewallRule, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("снимок брандмауэра: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	profiles := []domain.FirewallProfile{}
	pr, err := tx.QueryContext(ctx, `SELECT profile, enabled, default_inbound, default_outbound FROM machine_firewall_profiles
		WHERE machine_id = ? ORDER BY CASE profile WHEN 'domain' THEN 0 WHEN 'private' THEN 1 ELSE 2 END`, machineID)
	if err != nil {
		return nil, nil, fmt.Errorf("снимок брандмауэра: профили: %w", err)
	}
	defer pr.Close()
	for pr.Next() {
		var (
			p domain.FirewallProfile
			e int
		)
		if err := pr.Scan(&p.Profile, &e, &p.DefaultInbound, &p.DefaultOutbound); err != nil {
			return nil, nil, fmt.Errorf("снимок брандмауэра: профили: %w", err)
		}
		p.Enabled = e == 1
		profiles = append(profiles, p)
	}
	if err := pr.Err(); err != nil {
		return nil, nil, fmt.Errorf("снимок брандмауэра: профили: %w", err)
	}

	rules := []domain.FirewallRule{}
	rr, err := tx.QueryContext(ctx, `SELECT name, display_name, direction, action, enabled, profile, protocol, local_ports,
		remote_ports, program, grp FROM machine_firewall_rules WHERE machine_id = ?`, machineID)
	if err != nil {
		return nil, nil, fmt.Errorf("снимок брандмауэра: правила: %w", err)
	}
	defer rr.Close()
	for rr.Next() {
		var (
			r domain.FirewallRule
			e int
		)
		if err := rr.Scan(&r.Name, &r.DisplayName, &r.Direction, &r.Action, &e, &r.Profile, &r.Protocol, &r.LocalPorts,
			&r.RemotePorts, &r.Program, &r.Group); err != nil {
			return nil, nil, fmt.Errorf("снимок брандмауэра: правила: %w", err)
		}
		r.Enabled = e == 1
		rules = append(rules, r)
	}
	if err := rr.Err(); err != nil {
		return nil, nil, fmt.Errorf("снимок брандмауэра: правила: %w", err)
	}
	domain.SortFirewallRules(rules)
	return profiles, rules, nil
}
