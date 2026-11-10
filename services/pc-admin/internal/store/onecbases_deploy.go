package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Назначение баз машинам и состояние прописывания общего списка (шаг 10.17b). Значений баз в этих таблицах нет:
// набор машины читается из каталога по идентификаторам.

// ErrBaseAssigned — запись каталога назначена машине: сначала снимите назначения (409 base_assigned).
var ErrBaseAssigned = errors.New("база назначена машинам: сначала снимите назначения")

// ErrBaseLimit — машине назначено больше баз, чем допускает предел.
var ErrBaseLimit = errors.New("слишком много баз у одной машины")

const assignedColumns = `c.id, c.name, c.srvr, c.ref, c.folder, c.order_in_list, c.guid, c.enabled, c.created_at, c.updated_at, c.created_by`

// ListMachineAssignedBases возвращает базы каталога, назначенные машине, по порядку в списке.
func (s *Store) ListMachineAssignedBases(ctx context.Context, machineID string) ([]domain.OneCBaseCatalogItem, error) {
	all, err := s.ListAssignedBases(ctx)
	if err != nil {
		return nil, err
	}
	return all[machineID], nil
}

// ListAssignedBases возвращает назначенные базы всех машин (ключ — id машины).
func (s *Store) ListAssignedBases(ctx context.Context) (map[string][]domain.OneCBaseCatalogItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.machine_id, `+assignedColumns+` FROM machine_onec_base_assignments a
		JOIN onec_base_catalog c ON c.id = a.base_id ORDER BY a.machine_id, c.order_in_list, c.name_key, c.id`)
	if err != nil {
		return nil, fmt.Errorf("назначения баз 1С: %w", err)
	}
	defer rows.Close()
	out := map[string][]domain.OneCBaseCatalogItem{}
	for rows.Next() {
		var mid string
		var (
			c                    domain.OneCBaseCatalogItem
			enabled              int
			createdAt, updatedAt string
		)
		if err := rows.Scan(&mid, &c.ID, &c.Name, &c.Srvr, &c.Ref, &c.Folder, &c.OrderInList, &c.GUID, &enabled, &createdAt, &updatedAt, &c.CreatedBy); err != nil {
			return nil, fmt.Errorf("назначения баз 1С: %w", err)
		}
		c.Enabled = enabled == 1
		if c.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, fmt.Errorf("назначения баз 1С: %w", err)
		}
		if c.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
			return nil, fmt.Errorf("назначения баз 1С: %w", err)
		}
		out[mid] = append(out[mid], c)
	}
	return out, rows.Err()
}

func machineExistsTx(ctx context.Context, tx *sql.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM machines WHERE id = ?", id).Scan(&n); err != nil {
		return fmt.Errorf("машина: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func baseExistsTx(ctx context.Context, tx *sql.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM onec_base_catalog WHERE id = ?", id).Scan(&n); err != nil {
		return fmt.Errorf("каталог баз 1С: %w", err)
	}
	if n == 0 {
		return ErrBaseNotFound
	}
	return nil
}

func assignedSetTx(ctx context.Context, tx *sql.Tx, machineID string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT base_id FROM machine_onec_base_assignments WHERE machine_id = ?", machineID)
	if err != nil {
		return nil, fmt.Errorf("назначения баз 1С: %w", err)
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("назначения баз 1С: %w", err)
		}
		set[id] = true
	}
	return set, rows.Err()
}

// SetMachineAssignments задаёт набор баз машины целиком (идемпотентно) и пишет аудит в одной транзакции. Возвращает,
// сколько баз добавлено и снято. Нет машины — ErrNotFound, нет базы в каталоге — ErrBaseNotFound.
func (s *Store) SetMachineAssignments(ctx context.Context, machineID string, baseIDs []string, actor string, now time.Time,
	audit func(added, removed int) domain.AuditRecord) (added, removed int, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		added, removed = 0, 0
		if err := machineExistsTx(ctx, tx, machineID); err != nil {
			return err
		}
		want := map[string]bool{}
		for _, id := range baseIDs {
			if err := baseExistsTx(ctx, tx, id); err != nil {
				return err
			}
			want[id] = true
		}
		if len(want) > domain.MaxOneCBasesAssignedPerMachine {
			return ErrBaseLimit
		}
		have, err := assignedSetTx(ctx, tx, machineID)
		if err != nil {
			return err
		}
		for id := range want {
			if have[id] {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO machine_onec_base_assignments (machine_id, base_id, assigned_at, assigned_by)
				VALUES (?, ?, ?, ?)`, machineID, id, formatTime(now), actor); err != nil {
				return fmt.Errorf("назначение базы 1С: %w", err)
			}
			added++
		}
		for id := range have {
			if want[id] {
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM machine_onec_base_assignments WHERE machine_id = ? AND base_id = ?", machineID, id); err != nil {
				return fmt.Errorf("снятие назначения базы 1С: %w", err)
			}
			removed++
		}
		return appendAudit(ctx, tx, audit(added, removed), machineID, now)
	})
	return added, removed, err
}

// BulkAssignment — итог массового изменения назначений.
type BulkAssignment struct {
	Machines int
	Added    int
	Removed  int
}

// BulkAssign добавляет и снимает базы у нескольких машин в одной транзакции и пишет по одной записи аудита на машину.
// Нет машины или базы — отказ целиком (ErrNotFound / ErrBaseNotFound), ничего не меняется.
func (s *Store) BulkAssign(ctx context.Context, machineIDs, add, remove []string, actor string, now time.Time,
	audit func(machineID string, added, removed int) domain.AuditRecord) (BulkAssignment, error) {
	var out BulkAssignment
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		out = BulkAssignment{}
		for _, id := range append(append([]string{}, add...), remove...) {
			if err := baseExistsTx(ctx, tx, id); err != nil {
				return err
			}
		}
		for _, mid := range machineIDs {
			if err := machineExistsTx(ctx, tx, mid); err != nil {
				return err
			}
			have, err := assignedSetTx(ctx, tx, mid)
			if err != nil {
				return err
			}
			var a, r int
			for _, id := range add {
				if have[id] {
					continue
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO machine_onec_base_assignments (machine_id, base_id, assigned_at, assigned_by)
					VALUES (?, ?, ?, ?)`, mid, id, formatTime(now), actor); err != nil {
					return fmt.Errorf("назначение базы 1С: %w", err)
				}
				have[id] = true
				a++
			}
			for _, id := range remove {
				if !have[id] {
					continue
				}
				if _, err := tx.ExecContext(ctx, "DELETE FROM machine_onec_base_assignments WHERE machine_id = ? AND base_id = ?", mid, id); err != nil {
					return fmt.Errorf("снятие назначения базы 1С: %w", err)
				}
				delete(have, id)
				r++
			}
			if len(have) > domain.MaxOneCBasesAssignedPerMachine {
				return ErrBaseLimit
			}
			out.Machines++
			out.Added += a
			out.Removed += r
			if err := appendAudit(ctx, tx, audit(mid, a, r), mid, now); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// GetBasesDeploy возвращает состояние прописывания; записи нет — состояние never.
func (s *Store) GetBasesDeploy(ctx context.Context, machineID string) (domain.BasesDeploy, error) {
	all, err := s.queryDeploys(ctx, "WHERE machine_id = ?", machineID)
	if err != nil {
		return domain.BasesDeploy{}, err
	}
	if d, ok := all[machineID]; ok {
		return d, nil
	}
	return domain.BasesDeploy{MachineID: machineID, State: domain.DeployNever}, nil
}

// ListBasesDeploys возвращает состояния прописывания всех машин, у которых они есть.
func (s *Store) ListBasesDeploys(ctx context.Context) (map[string]domain.BasesDeploy, error) {
	return s.queryDeploys(ctx, "")
}

func (s *Store) queryDeploys(ctx context.Context, where string, args ...any) (map[string]domain.BasesDeploy, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT machine_id, state, applied_at, applied_set_hash, last_attempt_at, error_code, verified
		FROM machine_onec_bases_deploy `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("состояние прописывания баз 1С: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.BasesDeploy{}
	for rows.Next() {
		var (
			d                       domain.BasesDeploy
			applied, attempt, ecode sql.NullString
			verified                int
		)
		if err := rows.Scan(&d.MachineID, &d.State, &applied, &d.AppliedSetHash, &attempt, &ecode, &verified); err != nil {
			return nil, fmt.Errorf("состояние прописывания баз 1С: %w", err)
		}
		d.ErrorCode, d.Verified = ecode.String, verified == 1
		if d.AppliedAt, err = parseOptTime(applied); err != nil {
			return nil, err
		}
		if d.LastAttemptAt, err = parseOptTime(attempt); err != nil {
			return nil, err
		}
		out[d.MachineID] = d
	}
	return out, rows.Err()
}

// SaveBasesDeploy записывает состояние прописывания (создаёт или заменяет). Машины нет — ErrNotFound.
func (s *Store) SaveBasesDeploy(ctx context.Context, d domain.BasesDeploy) error {
	opt := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return formatTime(*t)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO machine_onec_bases_deploy
		(machine_id, state, applied_at, applied_set_hash, last_attempt_at, error_code, verified) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (machine_id) DO UPDATE SET state = excluded.state, applied_at = excluded.applied_at,
		applied_set_hash = excluded.applied_set_hash, last_attempt_at = excluded.last_attempt_at,
		error_code = excluded.error_code, verified = excluded.verified`,
		d.MachineID, d.State, opt(d.AppliedAt), d.AppliedSetHash, opt(d.LastAttemptAt), nullString(d.ErrorCode), boolInt(d.Verified))
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return ErrNotFound
		}
		return fmt.Errorf("состояние прописывания баз 1С: %w", err)
	}
	return nil
}
