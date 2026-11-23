package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Обслуживание роутеров (шаг 10.22): бинарные бэкапы, тяжёлые операции, разрешённые версии, результаты проверки обновлений.

// Ошибки обслуживания.
var (
	// ErrBackupNotFound — бэкапа с таким номером у роутера нет.
	ErrBackupNotFound = errors.New("бэкап не найден")
	// ErrMaintRunning — у роутера уже есть незавершённая операция обслуживания.
	ErrMaintRunning = errors.New("у роутера уже есть незавершённая операция")
)

func parseTime(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v.String)
	if err != nil {
		return nil, fmt.Errorf("время: %w", err)
	}
	return &t, nil
}

// ---- Права обслуживания ----

// SetMaintenanceAccess записывает, включены ли права обслуживания у pcadmin на роутере, и аудит в одной транзакции.
func (s *Store) SetMaintenanceAccess(ctx context.Context, id string, enabled bool, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getRouter(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO router_maint_access (router_id, enabled, changed_at) VALUES (?, ?, ?)
			ON CONFLICT(router_id) DO UPDATE SET enabled = excluded.enabled, changed_at = excluded.changed_at`,
			id, b2i(enabled), formatTime(now)); err != nil {
			return fmt.Errorf("права обслуживания роутера: %w", err)
		}
		if a.Action != "" {
			if err := appendAudit(ctx, tx, a, id, now); err != nil {
				return err
			}
		}
		var err error
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// ---- Бэкапы ----

// SaveBackup сохраняет бинарный бэкап (шифрованным) и убирает лишние: обычных (manual, scheduled) — не больше Keep, а
// pre-update — не больше MaxPreUpdateBackups; одни другими не вытесняются.
func (s *Store) SaveBackup(ctx context.Context, id string, b domain.BackupSave, now time.Time, a domain.AuditRecord) (domain.RouterBackup, error) {
	if s.box == nil {
		return domain.RouterBackup{}, ErrSecretsDisabled
	}
	enc, err := s.box.Seal(base64.StdEncoding.EncodeToString(b.Content))
	if err != nil {
		return domain.RouterBackup{}, err
	}
	keep := b.Keep
	if keep < 1 {
		keep = domain.DefaultBackupKeep
	}
	out := domain.RouterBackup{RouterID: id, TakenAt: now, Reason: b.Reason, Size: int64(len(b.Content)), SHA256: b.SHA256}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getRouter(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO router_backups (router_id, taken_at, reason, size, sha256, content_enc)
			VALUES (?, ?, ?, ?, ?, ?)`, id, formatTime(now), b.Reason, out.Size, b.SHA256, enc)
		if err != nil {
			return fmt.Errorf("бэкап роутера: %w", err)
		}
		if out.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("бэкап роутера: %w", err)
		}
		if err := pruneBackups(ctx, tx, id, keep); err != nil {
			return err
		}
		if a.Action != "" {
			return appendAudit(ctx, tx, a, id, now)
		}
		return nil
	})
	return out, err
}

func pruneBackups(ctx context.Context, tx *sql.Tx, id string, keep int) error {
	for _, g := range []struct {
		reasons string
		keep    int
	}{{"'manual', 'scheduled'", keep}, {"'pre-update'", domain.MaxPreUpdateBackups}} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM router_backups WHERE router_id = ? AND reason IN (`+g.reasons+`) AND id NOT IN
			(SELECT id FROM router_backups WHERE router_id = ? AND reason IN (`+g.reasons+`) ORDER BY taken_at DESC, id DESC LIMIT ?)`,
			id, id, g.keep); err != nil {
			return fmt.Errorf("бэкапы роутера: очистка: %w", err)
		}
	}
	return nil
}

// ListBackups — бэкапы роутера от новых к старым, без содержимого.
func (s *Store) ListBackups(ctx context.Context, id string) ([]domain.RouterBackup, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, taken_at, reason, size, sha256 FROM router_backups WHERE router_id = ?
		ORDER BY taken_at DESC, id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("бэкапы роутера: %w", err)
	}
	defer rows.Close()
	var out []domain.RouterBackup
	for rows.Next() {
		b := domain.RouterBackup{RouterID: id}
		var at string
		if err := rows.Scan(&b.ID, &at, &b.Reason, &b.Size, &b.SHA256); err != nil {
			return nil, fmt.Errorf("бэкапы роутера: %w", err)
		}
		if b.TakenAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("бэкапы роутера: время: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// GetBackup возвращает бэкап вместе с расшифрованным содержимым (скачивание). Другого роутера — ErrBackupNotFound.
func (s *Store) GetBackup(ctx context.Context, routerID string, backupID int64) (domain.RouterBackup, error) {
	if s.box == nil {
		return domain.RouterBackup{}, ErrSecretsDisabled
	}
	b := domain.RouterBackup{RouterID: routerID, ID: backupID}
	var at, enc string
	err := s.db.QueryRowContext(ctx, `SELECT taken_at, reason, size, sha256, content_enc FROM router_backups WHERE router_id = ? AND id = ?`,
		routerID, backupID).Scan(&at, &b.Reason, &b.Size, &b.SHA256, &enc)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.RouterBackup{}, ErrBackupNotFound
	case err != nil:
		return domain.RouterBackup{}, fmt.Errorf("бэкап роутера: %w", err)
	}
	if b.TakenAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return domain.RouterBackup{}, fmt.Errorf("бэкап роутера: время: %w", err)
	}
	plain, err := s.box.Open(enc)
	if err != nil {
		return domain.RouterBackup{}, fmt.Errorf("бэкап роутера: расшифровка: %w", err)
	}
	if b.Content, err = base64.StdEncoding.DecodeString(plain); err != nil {
		return domain.RouterBackup{}, fmt.Errorf("бэкап роутера: содержимое: %w", err)
	}
	return b, nil
}

// DeleteBackup удаляет бэкап из истории сервиса и пишет аудит.
func (s *Store) DeleteBackup(ctx context.Context, routerID string, backupID int64, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM router_backups WHERE router_id = ? AND id = ?", routerID, backupID)
		if err != nil {
			return fmt.Errorf("бэкап роутера: удаление: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrBackupNotFound
		}
		return appendAudit(ctx, tx, a, routerID, now)
	})
}

// LastBackupTimes — время последнего бэкапа по каждому роутеру.
func (s *Store) LastBackupTimes(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT router_id, MAX(taken_at) FROM router_backups GROUP BY router_id")
	if err != nil {
		return nil, fmt.Errorf("бэкапы роутеров: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("бэкапы роутеров: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, fmt.Errorf("бэкапы роутеров: время: %w", err)
		}
		out[id] = t
	}
	return out, rows.Err()
}

// MarkBackupAttempt запоминает попытку планового бэкапа (до подключения) и её итог кодом (пусто — удача).
func (s *Store) MarkBackupAttempt(ctx context.Context, id string, now time.Time, errCode string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO router_backup_state (router_id, last_attempt_at, last_error_code) VALUES (?, ?, ?)
		ON CONFLICT(router_id) DO UPDATE SET last_attempt_at = excluded.last_attempt_at, last_error_code = excluded.last_error_code`,
		id, formatTime(now), nullString(errCode)); err != nil {
		return fmt.Errorf("попытка бэкапа роутера: %w", err)
	}
	return nil
}

// ListBackupDue — роутеры, которым пора делать плановый бэкап: запись разрешена (read_only=0), права обслуживания
// включены, состояние ok, нет операции обслуживания, последний бэкап и последняя попытка старше interval (после
// неудачной попытки — старше retry). Список по возрастанию id.
func (s *Store) ListBackupDue(ctx context.Context, interval, retry time.Duration, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id FROM routers r
		JOIN router_access a ON a.router_id = r.id
		JOIN router_maint_access ma ON ma.router_id = r.id AND ma.enabled = 1
		LEFT JOIN router_backup_state bs ON bs.router_id = r.id
		WHERE r.read_only = 0 AND r.state = 'ok'
		  AND NOT EXISTS (SELECT 1 FROM router_maintenance m WHERE m.router_id = r.id AND m.state = 'running')
		  AND COALESCE((SELECT MAX(taken_at) FROM router_backups b WHERE b.router_id = r.id), '') <= ?
		  AND (bs.last_attempt_at IS NULL OR bs.last_attempt_at <= CASE WHEN bs.last_error_code IS NULL THEN ? ELSE ? END)
		ORDER BY r.id`, formatTime(now.Add(-interval)), formatTime(now.Add(-interval)), formatTime(now.Add(-retry)))
	if err != nil {
		return nil, fmt.Errorf("роутеры для планового бэкапа: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("роутеры для планового бэкапа: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---- Операции обслуживания ----

const maintColumns = `id, router_id, kind, state, started_at, finished_at, version_before, version_after, target_version,
	uptime_before, downtime_seconds, code, actor`

func scanMaint(row rowScanner) (domain.MaintenanceOp, error) {
	var (
		op                                domain.MaintenanceOp
		started                           string
		finished, vb, va, tv, code, actor sql.NullString
		uptime, downtime                  sql.NullInt64
	)
	if err := row.Scan(&op.ID, &op.RouterID, &op.Kind, &op.State, &started, &finished, &vb, &va, &tv, &uptime, &downtime, &code, &actor); err != nil {
		return domain.MaintenanceOp{}, err
	}
	var err error
	if op.StartedAt, err = time.Parse(time.RFC3339Nano, started); err != nil {
		return domain.MaintenanceOp{}, fmt.Errorf("операция обслуживания: время: %w", err)
	}
	if op.FinishedAt, err = parseTime(finished); err != nil {
		return domain.MaintenanceOp{}, fmt.Errorf("операция обслуживания: %w", err)
	}
	op.VersionBefore, op.VersionAfter, op.TargetVersion, op.Code, op.Actor = vb.String, va.String, tv.String, code.String, actor.String
	if uptime.Valid {
		v := uptime.Int64
		op.UptimeBefore = &v
	}
	if downtime.Valid {
		v := downtime.Int64
		op.DowntimeSeconds = &v
	}
	return op, nil
}

// StartMaintenance записывает начало операции (state=running) и аудит. У роутера уже есть running — ErrMaintRunning.
func (s *Store) StartMaintenance(ctx context.Context, op domain.MaintenanceOp, now time.Time, a domain.AuditRecord) (int64, error) {
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getRouter(ctx, tx, op.RouterID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM router_maintenance WHERE router_id = ? AND state = 'running'", op.RouterID).Scan(&n); err != nil {
			return fmt.Errorf("операция обслуживания: %w", err)
		}
		if n > 0 {
			return ErrMaintRunning
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO router_maintenance (router_id, kind, state, started_at, version_before, target_version,
			uptime_before, actor) VALUES (?, ?, 'running', ?, ?, ?, ?, ?)`, op.RouterID, op.Kind, formatTime(now),
			nullString(op.VersionBefore), nullString(op.TargetVersion), nullInt(op.UptimeBefore), nullString(op.Actor))
		if err != nil {
			return fmt.Errorf("операция обслуживания: %w", err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("операция обслуживания: %w", err)
		}
		if a.Action == "" {
			return nil
		}
		return appendAudit(ctx, tx, a, op.RouterID, now)
	})
	return id, err
}

// MaintFinish — итог операции обслуживания.
type MaintFinish struct {
	State        string
	VersionAfter string
	Downtime     *int64
	Code         string
	Expected     bool
	// Outcome — итог последней проверки связи с роутером после операции; nil — роутер не вернулся, состояние не меняется.
	Outcome *domain.RouterCheckOutcome
}

// FinishMaintenance записывает итог операции одной транзакцией: строку операции, состояние роутера (если он ответил),
// ожидаемые события (перезагрузка, смена версии — info), событие «ожидает осмотра» (critical) для исходов, требующих
// осмотра, и аудит.
func (s *Store) FinishMaintenance(ctx context.Context, opID int64, f MaintFinish, now time.Time, a domain.AuditRecord) (domain.MaintenanceOp, error) {
	var out domain.MaintenanceOp
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMaint(tx.QueryRowContext(ctx, "SELECT "+maintColumns+" FROM router_maintenance WHERE id = ?", opID))
		if err != nil {
			return fmt.Errorf("операция обслуживания: %w", err)
		}
		pc, err := s.newPollCtx(ctx, tx, cur.RouterID, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE router_maintenance SET state = ?, finished_at = ?, version_after = ?, downtime_seconds = ?, code = ?
			WHERE id = ?`, f.State, formatTime(now), nullString(f.VersionAfter), nullInt(f.Downtime), nullString(f.Code), opID); err != nil {
			return fmt.Errorf("операция обслуживания: %w", err)
		}
		if f.Outcome != nil {
			if err := saveRouterOutcome(ctx, tx, cur.RouterID, *f.Outcome, now, domain.AuditRecord{}); err != nil {
				return err
			}
			if f.Outcome.OK {
				if err := expectedEvents(ctx, tx, pc, f.Outcome, cur.Kind, f.State); err != nil {
					return err
				}
			}
		}
		if domain.MaintAttentionState(f.State) || (f.State == domain.MaintFailed && cur.Kind != "" && f.Code != "" && attentionCode(f.Code)) {
			d := domain.EventDraft{Kind: domain.EventMaintAttention, Details: domain.Details("op", cur.Kind, "state", f.State, "code", f.Code)}
			if _, err := raiseEvent(ctx, tx, cur.RouterID, d, now); err != nil {
				return err
			}
		}
		if a.Action != "" {
			if err := appendAudit(ctx, tx, a, cur.RouterID, now); err != nil {
				return err
			}
		}
		out, err = scanMaint(tx.QueryRowContext(ctx, "SELECT "+maintColumns+" FROM router_maintenance WHERE id = ?", opID))
		return err
	})
	return out, err
}

// attentionCode — код неудачи, после которой роутер тоже требует осмотра: команда ушла, исход неясен.
func attentionCode(code string) bool {
	switch code {
	case domain.MaintCodeFirmwareNotApplied, domain.MaintCodeFirmwareUnconfirmed, domain.MaintCodeInstallNotStarted,
		domain.MaintCodeDownloadFailed, domain.MaintCodeAuthFailed:
		return true
	}
	return false
}

// expectedEvents — события ожидаемой перезагрузки и смены версии после операции из панели: info, не тревога.
func expectedEvents(ctx context.Context, tx *sql.Tx, pc *pollCtx, o *domain.RouterCheckOutcome, kind, state string) error {
	if !pc.watching {
		return nil
	}
	if _, err := closeEvents(ctx, tx, pc.id, domain.EventRouterPaused, nil, pc.now); err != nil {
		return err
	}
	if _, err := closeEvents(ctx, tx, pc.id, domain.EventRouterUnreachable, nil, pc.now); err != nil {
		return err
	}
	if state == domain.MaintReturned || state == domain.MaintUpdated {
		d := domain.EventDraft{Kind: domain.EventRouterRebooted, Severity: domain.SeverityInfo, Details: domain.Details("expected", "yes", "op", kind)}
		if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
			return err
		}
	}
	if pc.cur.ROSVersion != "" && o.ROSVersion != "" && pc.cur.ROSVersion != o.ROSVersion {
		d := domain.EventDraft{Kind: domain.EventRouterVersion, Details: domain.Details("old", pc.cur.ROSVersion, "new", o.ROSVersion, "expected", "yes")}
		if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
			return err
		}
	}
	return nil
}

// LatestMaintenance — последняя операция обслуживания роутера (nil — не было).
func (s *Store) LatestMaintenance(ctx context.Context, routerID string) (*domain.MaintenanceOp, error) {
	op, err := scanMaint(s.db.QueryRowContext(ctx, "SELECT "+maintColumns+" FROM router_maintenance WHERE router_id = ? ORDER BY id DESC LIMIT 1", routerID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("операция обслуживания: %w", err)
	}
	return &op, nil
}

// LatestMaintenanceAll — последняя операция по каждому роутеру.
func (s *Store) LatestMaintenanceAll(ctx context.Context) (map[string]domain.MaintenanceOp, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+maintColumns+" FROM router_maintenance WHERE id IN (SELECT MAX(id) FROM router_maintenance GROUP BY router_id)")
	if err != nil {
		return nil, fmt.Errorf("операции обслуживания: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.MaintenanceOp{}
	for rows.Next() {
		op, err := scanMaint(rows)
		if err != nil {
			return nil, fmt.Errorf("операции обслуживания: %w", err)
		}
		out[op.RouterID] = op
	}
	return out, rows.Err()
}

// AnyMaintenanceRunning — идёт ли хотя бы одна операция обслуживания.
func (s *Store) AnyMaintenanceRunning(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM router_maintenance WHERE state = 'running'").Scan(&n); err != nil {
		return false, fmt.Errorf("операции обслуживания: %w", err)
	}
	return n > 0, nil
}

// LastMaintenanceEnd — когда закончилась (или началась, если идёт) последняя операция роутера: все они заканчиваются
// перезагрузкой, от этого момента считается кулдаун.
func (s *Store) LastMaintenanceEnd(ctx context.Context, routerID string) (*time.Time, error) {
	op, err := s.LatestMaintenance(ctx, routerID)
	if err != nil || op == nil {
		return nil, err
	}
	if op.FinishedAt != nil {
		return op.FinishedAt, nil
	}
	return &op.StartedAt, nil
}

// HasOpenEvent — у роутера есть открытое событие вида kind.
func (s *Store) HasOpenEvent(ctx context.Context, routerID, kind string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM router_events WHERE router_id = ? AND kind = ? AND open = 1", routerID, kind).Scan(&n); err != nil {
		return false, fmt.Errorf("события роутера: %w", err)
	}
	return n > 0, nil
}

// InterruptRunningMaintenance помечает все незавершённые операции interrupted (сервис перезапустился посреди операции) и
// создаёт событие «ожидает осмотра». Возвращает число помеченных.
func (s *Store) InterruptRunningMaintenance(ctx context.Context, now time.Time) (int, error) {
	n := 0
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT id, router_id, kind FROM router_maintenance WHERE state = 'running'")
		if err != nil {
			return fmt.Errorf("операции обслуживания: %w", err)
		}
		type item struct {
			id     int64
			router string
			kind   string
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.router, &it.kind); err != nil {
				_ = rows.Close()
				return fmt.Errorf("операции обслуживания: %w", err)
			}
			items = append(items, it)
		}
		_ = rows.Close()
		for _, it := range items {
			if _, err := tx.ExecContext(ctx, "UPDATE router_maintenance SET state = 'interrupted', finished_at = ?, code = ? WHERE id = ?",
				formatTime(now), domain.MaintCodeServiceRestarted, it.id); err != nil {
				return fmt.Errorf("операции обслуживания: %w", err)
			}
			d := domain.EventDraft{Kind: domain.EventMaintAttention, Details: domain.Details("op", it.kind, "state", domain.MaintInterrupted, "code", domain.MaintCodeServiceRestarted)}
			if _, err := raiseEvent(ctx, tx, it.router, d, now); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// ---- Разрешённые версии ----

// ListApprovedVersions — разрешённые версии по линейкам.
func (s *Store) ListApprovedVersions(ctx context.Context) ([]domain.ApprovedVersion, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT major, version, approved_at, approved_by FROM router_approved_versions ORDER BY major")
	if err != nil {
		return nil, fmt.Errorf("разрешённые версии: %w", err)
	}
	defer rows.Close()
	var out []domain.ApprovedVersion
	for rows.Next() {
		var v domain.ApprovedVersion
		var at string
		if err := rows.Scan(&v.Major, &v.Version, &at, &v.ApprovedBy); err != nil {
			return nil, fmt.Errorf("разрешённые версии: %w", err)
		}
		if v.ApprovedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("разрешённые версии: время: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SetApprovedVersion утверждает версию линейки (заменяет прежнюю) и пишет аудит.
func (s *Store) SetApprovedVersion(ctx context.Context, major int, version, by string, now time.Time, a domain.AuditRecord) (domain.ApprovedVersion, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO router_approved_versions (major, version, approved_at, approved_by) VALUES (?, ?, ?, ?)
			ON CONFLICT(major) DO UPDATE SET version = excluded.version, approved_at = excluded.approved_at, approved_by = excluded.approved_by`,
			major, version, formatTime(now), by); err != nil {
			return fmt.Errorf("разрешённая версия: %w", err)
		}
		a.Detail = "major=" + strconv.Itoa(major)
		return appendAudit(ctx, tx, a, "", now)
	})
	return domain.ApprovedVersion{Major: major, Version: version, ApprovedAt: now, ApprovedBy: by}, err
}

// ---- Проверка обновлений ----

// SaveUpdateInfo сохраняет результат проверки обновлений роутера (заменяет прежний) и пишет аудит.
func (s *Store) SaveUpdateInfo(ctx context.Context, id string, u domain.UpdateInfo, a domain.AuditRecord, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getRouter(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO router_updates (router_id, checked_at, channel, installed_version, latest_version, status_text,
			error_code, firmware_current, firmware_upgrade, architecture, free_space) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(router_id) DO UPDATE SET checked_at = excluded.checked_at, channel = excluded.channel,
			installed_version = excluded.installed_version, latest_version = excluded.latest_version, status_text = excluded.status_text,
			error_code = excluded.error_code, firmware_current = excluded.firmware_current, firmware_upgrade = excluded.firmware_upgrade,
			architecture = excluded.architecture, free_space = excluded.free_space`,
			id, formatTime(u.CheckedAt), nullString(u.Channel), nullString(u.Installed), nullString(u.Latest), nullString(u.StatusText),
			nullString(u.ErrorCode), nullString(u.FirmwareCurrent), nullString(u.FirmwareUpgrade), nullString(u.Architecture), nullInt(u.FreeSpace)); err != nil {
			return fmt.Errorf("обновления роутера: %w", err)
		}
		if a.Action != "" {
			return appendAudit(ctx, tx, a, id, now)
		}
		return nil
	})
}

const updateColumns = `checked_at, channel, installed_version, latest_version, status_text, error_code, firmware_current, firmware_upgrade, architecture, free_space`

func scanUpdate(row rowScanner) (domain.UpdateInfo, error) {
	var (
		u                                      domain.UpdateInfo
		at                                     string
		ch, inst, latest, st, ec, fc, fu, arch sql.NullString
		free                                   sql.NullInt64
	)
	if err := row.Scan(&at, &ch, &inst, &latest, &st, &ec, &fc, &fu, &arch, &free); err != nil {
		return domain.UpdateInfo{}, err
	}
	var err error
	if u.CheckedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return domain.UpdateInfo{}, fmt.Errorf("обновления роутера: время: %w", err)
	}
	u.Channel, u.Installed, u.Latest, u.StatusText, u.ErrorCode = ch.String, inst.String, latest.String, st.String, ec.String
	u.FirmwareCurrent, u.FirmwareUpgrade, u.Architecture = fc.String, fu.String, arch.String
	if free.Valid {
		v := free.Int64
		u.FreeSpace = &v
	}
	return u, nil
}

// GetUpdateInfo возвращает последнюю проверку обновлений роутера (nil — не проверялся).
func (s *Store) GetUpdateInfo(ctx context.Context, id string) (*domain.UpdateInfo, error) {
	u, err := scanUpdate(s.db.QueryRowContext(ctx, "SELECT "+updateColumns+" FROM router_updates WHERE router_id = ?", id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("обновления роутера: %w", err)
	}
	return &u, nil
}

// ListUpdateRows — строки сводки парка: роутеры, их версия, результат проверки обновлений, права обслуживания.
// Статус относительно разрешённой версии, последний бэкап и последнюю операцию добавляет вызывающий.
func (s *Store) ListUpdateRows(ctx context.Context) ([]domain.UpdateRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.name, r.ros_version, COALESCE(ma.enabled, 0),
		u.checked_at, u.channel, u.installed_version, u.latest_version, u.status_text, u.error_code, u.firmware_current,
		u.firmware_upgrade, u.architecture, u.free_space
		FROM routers r LEFT JOIN router_maint_access ma ON ma.router_id = r.id LEFT JOIN router_updates u ON u.router_id = r.id
		ORDER BY r.name COLLATE NOCASE, r.id`)
	if err != nil {
		return nil, fmt.Errorf("сводка обновлений: %w", err)
	}
	defer rows.Close()
	var out []domain.UpdateRow
	for rows.Next() {
		var (
			row                                    domain.UpdateRow
			ver                                    sql.NullString
			maint                                  int
			at                                     sql.NullString
			ch, inst, latest, st, ec, fc, fu, arch sql.NullString
			free                                   sql.NullInt64
		)
		if err := rows.Scan(&row.RouterID, &row.Name, &ver, &maint, &at, &ch, &inst, &latest, &st, &ec, &fc, &fu, &arch, &free); err != nil {
			return nil, fmt.Errorf("сводка обновлений: %w", err)
		}
		row.ROSVersion, row.Maintenance = ver.String, maint == 1
		row.Major = domain.RouterMajor(ver.String)
		if at.Valid {
			u := domain.UpdateInfo{Channel: ch.String, Installed: inst.String, Latest: latest.String, StatusText: st.String, ErrorCode: ec.String,
				FirmwareCurrent: fc.String, FirmwareUpgrade: fu.String, Architecture: arch.String}
			if u.CheckedAt, err = time.Parse(time.RFC3339Nano, at.String); err != nil {
				return nil, fmt.Errorf("сводка обновлений: время: %w", err)
			}
			if free.Valid {
				v := free.Int64
				u.FreeSpace = &v
			}
			row.Update = &u
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
