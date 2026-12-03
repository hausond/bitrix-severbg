package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
)

// Statuses возвращает состояние всех известных устройств.
func (s *Store) Statuses(ctx context.Context) (map[string]domain.Status, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, label, devcode, site, entrance, host, state,
		fail_count, ok_count, last_error, changed_at, last_ok_at, notified_at, down_since FROM device_state`)
	if err != nil {
		return nil, fmt.Errorf("состояния устройств: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.Status{}
	for rows.Next() {
		var (
			st                                  domain.Status
			kind                                string
			state                               string
			changedAt, lastOK, notifiedAt, down string
		)
		if err := rows.Scan(&st.Device.ID, &kind, &st.Device.Label, &st.Device.Devcode,
			&st.Device.Site, &st.Device.Entrance, &st.Device.Host,
			&state, &st.Fail, &st.OK, &st.LastErr, &changedAt, &lastOK, &notifiedAt, &down); err != nil {
			return nil, fmt.Errorf("состояния устройств: %w", err)
		}
		st.Device.Kind = domain.Kind(kind)
		st.State = domain.State(state)
		st.Changed = parseTime(changedAt)
		st.LastOK = parseTime(lastOK)
		st.Notified = parseTime(notifiedAt)
		st.DownSince = parseTime(down)
		out[st.Device.ID] = st
	}
	return out, rows.Err()
}

// SaveStatus сохраняет состояние устройства (upsert по id).
func (s *Store) SaveStatus(ctx context.Context, st domain.Status, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_state
		(id, kind, label, devcode, site, entrance, host, state, fail_count, ok_count, last_error,
		 changed_at, last_ok_at, notified_at, down_since, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			kind=excluded.kind, label=excluded.label, devcode=excluded.devcode,
			site=excluded.site, entrance=excluded.entrance, host=excluded.host, state=excluded.state,
			fail_count=excluded.fail_count, ok_count=excluded.ok_count, last_error=excluded.last_error,
			changed_at=excluded.changed_at, last_ok_at=excluded.last_ok_at, notified_at=excluded.notified_at,
			down_since=excluded.down_since, updated_at=excluded.updated_at`,
		st.Device.ID, string(st.Device.Kind), st.Device.Label, st.Device.Devcode,
		st.Device.Site, st.Device.Entrance, st.Device.Host, string(st.State), st.Fail, st.OK,
		st.LastErr, formatTime(st.Changed), formatTime(st.LastOK), formatTime(st.Notified),
		formatTime(st.DownSince), formatTime(now))
	if err != nil {
		return fmt.Errorf("сохранение состояния %s: %w", st.Device.ID, err)
	}
	return nil
}

// MarkNotified отмечает время последнего оповещения по устройству.
func (s *Store) MarkNotified(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE device_state SET notified_at = ? WHERE id = ?", formatTime(at), id)
	if err != nil {
		return fmt.Errorf("отметка оповещения %s: %w", id, err)
	}
	return nil
}

// DropMissing удаляет из состояния устройства, которых больше нет в источнике.
func (s *Store) DropMissing(ctx context.Context, keep []string) error {
	if len(keep) == 0 {
		_, err := s.db.ExecContext(ctx, "DELETE FROM device_state")
		if err != nil {
			return fmt.Errorf("очистка состояний: %w", err)
		}
		return nil
	}
	placeholders := ""
	args := make([]any, 0, len(keep))
	for i, id := range keep {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM device_state WHERE id NOT IN ("+placeholders+")", args...)
	if err != nil {
		return fmt.Errorf("очистка состояний: %w", err)
	}
	return nil
}

// AddAlert записывает оповещение в журнал.
func (s *Store) AddAlert(ctx context.Context, a AlertRecord) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO alert_log
		(ts, device_id, device_kind, label, site, entrance, host, kind, sent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(a.TS), a.DeviceID, string(a.DeviceKind), a.Label, a.Site, a.Entrance, a.Host,
		string(a.Kind), boolInt(a.Sent))
	if err != nil {
		return fmt.Errorf("запись оповещения: %w", err)
	}
	return nil
}

// Alerts возвращает последние оповещения (свежие сверху).
func (s *Store) Alerts(ctx context.Context, limit int) ([]AlertRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ts, device_id, device_kind, label, site, entrance, host, kind, sent
		FROM alert_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("журнал оповещений: %w", err)
	}
	defer rows.Close()
	var out []AlertRecord
	for rows.Next() {
		var (
			a         AlertRecord
			ts, dkind string
			kind      string
			sent      int
		)
		if err := rows.Scan(&ts, &a.DeviceID, &dkind, &a.Label, &a.Site, &a.Entrance, &a.Host, &kind, &sent); err != nil {
			return nil, fmt.Errorf("журнал оповещений: %w", err)
		}
		a.TS = parseTime(ts)
		a.DeviceKind = domain.Kind(dkind)
		a.Kind = domain.EventKind(kind)
		a.Sent = sent != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertStats — сводка журнала оповещений за окно наблюдения.
type AlertStats struct {
	Total       int       // все записи окна
	Down        int       // оповещения о падении (kind=down)
	Up          int       // оповещения о возврате (kind=up)
	Sent        int       // отправленные в MAX (sent=1)
	Failed      int       // неотправленные (sent=0)
	LastAlertAt time.Time // последнее оповещение окна
	LastSentAt  time.Time // последнее отправленное оповещение окна
	WindowDays  int       // размер окна в сутках
}

// AlertStats считает сводку оповещений за последние days суток (days<=0 — 30).
// Пустая база (или пустое окно) даёт нули и нулевые времена.
func (s *Store) AlertStats(ctx context.Context, days int) (AlertStats, error) {
	if days <= 0 {
		days = 30
	}
	cutoff := formatTime(s.now().UTC().Add(-time.Duration(days) * 24 * time.Hour))
	var (
		out                 AlertStats
		lastAlert, lastSent string
	)
	err := s.db.QueryRowContext(ctx, `SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN kind = 'down' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN kind = 'up' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN sent = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN sent = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(MAX(ts), ''),
			COALESCE(MAX(CASE WHEN sent = 1 THEN ts END), '')
		FROM alert_log WHERE ts >= ?`, cutoff).
		Scan(&out.Total, &out.Down, &out.Up, &out.Sent, &out.Failed, &lastAlert, &lastSent)
	if err != nil {
		return AlertStats{}, fmt.Errorf("сводка оповещений: %w", err)
	}
	out.LastAlertAt = parseTime(lastAlert)
	out.LastSentAt = parseTime(lastSent)
	out.WindowDays = days
	return out, nil
}

// AddRun сохраняет итог цикла проверки.
func (s *Store) AddRun(ctx context.Context, r RunRecord) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO check_runs
		(started_at, finished_at, total, up, down, events, sent, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(r.StartedAt), formatTime(r.FinishedAt), r.Total, r.Up, r.Down, r.Events, r.Sent, r.Error)
	if err != nil {
		return fmt.Errorf("запись цикла: %w", err)
	}
	return nil
}

// LastRun возвращает итог последнего цикла; ok=false — циклов ещё не было.
func (s *Store) LastRun(ctx context.Context) (RunRecord, bool, error) {
	var (
		r                     RunRecord
		startedAt, finishedAt string
	)
	err := s.db.QueryRowContext(ctx, `SELECT started_at, finished_at, total, up, down, events, sent, error
		FROM check_runs ORDER BY id DESC LIMIT 1`).Scan(&startedAt, &finishedAt, &r.Total, &r.Up, &r.Down,
		&r.Events, &r.Sent, &r.Error)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RunRecord{}, false, nil
		}
		return RunRecord{}, false, fmt.Errorf("последний цикл: %w", err)
	}
	r.StartedAt = parseTime(startedAt)
	r.FinishedAt = parseTime(finishedAt)
	return r, true, nil
}

// AlertRecord — запись журнала оповещений.
type AlertRecord struct {
	TS         time.Time
	DeviceID   string
	DeviceKind domain.Kind
	Label      string
	Site       string
	Entrance   string
	Host       string
	Kind       domain.EventKind
	Sent       bool
}

// RunRecord — итог цикла проверки.
type RunRecord struct {
	StartedAt  time.Time
	FinishedAt time.Time
	Total      int
	Up         int
	Down       int
	Events     int
	Sent       int
	Error      string
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
