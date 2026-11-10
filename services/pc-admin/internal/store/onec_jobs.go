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

// ErrJobActive — у машины уже есть задача обновления в очереди или в работе.
var ErrJobActive = errors.New("у машины уже есть активная задача обновления 1С")

const jobColumns = `id, machine_id, kind, version, mode, state, phase, created_at, started_at, finished_at, exit_code, error_code,
	warning, reboot_required, verified, actor, remote_job_id`

// CreateJob добавляет задачу в очередь и пишет запись аудита «начато» в одной транзакции. Активная задача у машины
// уже есть — ErrJobActive; машины нет — ErrNotFound.
func (s *Store) CreateJob(ctx context.Context, j domain.Job, a domain.AuditRecord, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO onec_update_jobs
			(id, machine_id, kind, version, mode, state, phase, created_at, reboot_required, actor)
			VALUES (?, ?, ?, ?, ?, 'queued', 'queued', ?, 0, ?)`,
			j.ID, j.MachineID, string(j.Kind), j.Version, string(j.Mode), formatTime(now), j.Actor)
		if err != nil {
			var se *sqlite.Error
			switch {
			case errors.As(err, &se) && se.Code() == sqliteConstraintUnique:
				return ErrJobActive
			case errors.As(err, &se) && se.Code() == sqliteConstraintForeignKey:
				return ErrNotFound
			}
			return fmt.Errorf("задача обновления 1С: %w", err)
		}
		return appendAudit(ctx, tx, a, a.MachineID, now)
	})
}

// GetJob возвращает задачу по id; нет такой — ErrNotFound.
func (s *Store) GetJob(ctx context.Context, id string) (domain.Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM onec_update_jobs WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Job{}, ErrNotFound
	}
	return j, err
}

// LatestJob возвращает последнюю задачу машины; ok == false — задач не было.
func (s *Store) LatestJob(ctx context.Context, machineID string) (domain.Job, bool, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, "SELECT "+jobColumns+
		" FROM onec_update_jobs WHERE machine_id = ? ORDER BY created_at DESC, id DESC LIMIT 1", machineID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Job{}, false, nil
	}
	return j, err == nil, err
}

// ListLatestJobs возвращает по последней задаче каждой машины (карта по id машины).
func (s *Store) ListLatestJobs(ctx context.Context) (map[string]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM onec_update_jobs j
		WHERE NOT EXISTS (SELECT 1 FROM onec_update_jobs n WHERE n.machine_id = j.machine_id
			AND (n.created_at > j.created_at OR (n.created_at = j.created_at AND n.id > j.id)))`)
	if err != nil {
		return nil, fmt.Errorf("задачи обновления 1С: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out[j.MachineID] = j
	}
	return out, rows.Err()
}

// ListJobs возвращает задачи от новых к старым; state пусто — любое состояние.
func (s *Store) ListJobs(ctx context.Context, state domain.JobState, limit, offset int) ([]domain.Job, error) {
	q := "SELECT " + jobColumns + " FROM onec_update_jobs"
	var args []any
	if state != "" {
		q += " WHERE state = ?"
		args = append(args, string(state))
	}
	q += " ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	return s.queryJobs(ctx, q, args...)
}

// JobsInStates возвращает задачи в заданных состояниях, старые первыми (порядок очереди).
func (s *Store) JobsInStates(ctx context.Context, states ...domain.JobState) ([]domain.Job, error) {
	q := "SELECT " + jobColumns + " FROM onec_update_jobs WHERE state IN ("
	args := make([]any, 0, len(states))
	for i, st := range states {
		if i > 0 {
			q += ", "
		}
		q += "?"
		args = append(args, string(st))
	}
	return s.queryJobs(ctx, q+") ORDER BY created_at, id", args...)
}

// CountActiveJobs — сколько задач в очереди или в работе.
func (s *Store) CountActiveJobs(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM onec_update_jobs WHERE state IN ('queued', 'running')").Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("задачи обновления 1С: %w", err)
	}
	return n, nil
}

// ClaimQueuedJobs переводит до n старейших задач из queued в running (фаза preflight) одной транзакцией и возвращает их.
func (s *Store) ClaimQueuedJobs(ctx context.Context, n int, now time.Time) ([]domain.Job, error) {
	if n <= 0 {
		return nil, nil
	}
	var out []domain.Job
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, "SELECT "+jobColumns+" FROM onec_update_jobs WHERE state = 'queued' ORDER BY created_at, id LIMIT ?", n)
		if err != nil {
			return fmt.Errorf("задачи обновления 1С: %w", err)
		}
		for rows.Next() {
			j, serr := scanJob(rows)
			if serr != nil {
				_ = rows.Close()
				return serr
			}
			out = append(out, j)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for i := range out {
			if _, err := tx.ExecContext(ctx, "UPDATE onec_update_jobs SET state = 'running', phase = 'preflight', started_at = ? WHERE id = ?",
				formatTime(now), out[i].ID); err != nil {
				return fmt.Errorf("задача обновления 1С: взятие в работу: %w", err)
			}
			t := now.UTC()
			out[i].State, out[i].Phase, out[i].StartedAt = domain.JobRunning, domain.PhasePreflight, &t
		}
		return nil
	})
	return out, err
}

// UpdateJob записывает изменяемые поля задачи (состояние, фаза, время, коды, признаки). Нет задачи — ErrNotFound.
// audit не nil — запись аудита в той же транзакции (итог задачи).
func (s *Store) UpdateJob(ctx context.Context, j domain.Job, audit *domain.AuditRecord, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE onec_update_jobs SET state = ?, phase = ?, started_at = ?, finished_at = ?, exit_code = ?,
			error_code = ?, warning = ?, reboot_required = ?, verified = ?, remote_job_id = ? WHERE id = ?`,
			string(j.State), string(j.Phase), formatOptTimePtr(j.StartedAt), formatOptTimePtr(j.FinishedAt), intOrNil(j.ExitCode),
			nullString(j.ErrorCode), nullString(j.Warning), boolInt(j.RebootRequired), boolOrNil(j.Verified),
			nullString(j.RemoteJobID), j.ID)
		if err != nil {
			return fmt.Errorf("задача обновления 1С: запись: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if audit != nil {
			return appendAudit(ctx, tx, *audit, audit.MachineID, now)
		}
		return nil
	})
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolOrNil(p *bool) any {
	if p == nil {
		return nil
	}
	return boolInt(*p)
}

func (s *Store) queryJobs(ctx context.Context, q string, args ...any) ([]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("задачи обновления 1С: %w", err)
	}
	defer rows.Close()
	var out []domain.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func scanJob(r rowScanner) (domain.Job, error) {
	var (
		j                                    domain.Job
		kind, mode, state, phase, created    string
		started, finished, code, warn, remID sql.NullString
		exit, verified                       sql.NullInt64
		reboot                               int
	)
	if err := r.Scan(&j.ID, &j.MachineID, &kind, &j.Version, &mode, &state, &phase, &created, &started, &finished, &exit, &code,
		&warn, &reboot, &verified, &j.Actor, &remID); err != nil {
		return domain.Job{}, err
	}
	j.Kind = domain.JobKind(kind)
	j.Mode, j.State, j.Phase = domain.JobMode(mode), domain.JobState(state), domain.JobPhase(phase)
	j.ErrorCode, j.Warning, j.RemoteJobID, j.RebootRequired = code.String, warn.String, remID.String, reboot == 1
	var err error
	if j.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return domain.Job{}, fmt.Errorf("задача обновления 1С: время: %w", err)
	}
	for _, p := range []struct {
		src sql.NullString
		dst **time.Time
	}{{started, &j.StartedAt}, {finished, &j.FinishedAt}} {
		if !p.src.Valid {
			continue
		}
		t, perr := time.Parse(time.RFC3339Nano, p.src.String)
		if perr != nil {
			return domain.Job{}, fmt.Errorf("задача обновления 1С: время: %w", perr)
		}
		*p.dst = &t
	}
	if exit.Valid {
		v := int(exit.Int64)
		j.ExitCode = &v
	}
	if verified.Valid {
		v := verified.Int64 == 1
		j.Verified = &v
	}
	return j, nil
}
