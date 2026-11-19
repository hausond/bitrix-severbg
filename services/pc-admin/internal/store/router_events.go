package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// ErrEventNotFound — события с таким номером нет.
var ErrEventNotFound = errors.New("событие не найдено")

// MonitorConfig — пороги мониторинга роутеров, которые нужны хранилищу при записи итогов сбора (шаг 10.18c).
// Нулевое значение заменяется значением по умолчанию.
type MonitorConfig struct {
	// GoneAfter — через сколько отсутствия создаётся событие device_gone.
	GoneAfter time.Duration
	// ClientKeep — сколько хранится пропавшее устройство после последнего присутствия.
	ClientKeep time.Duration
	// UnreachableAfter — через сколько недоступности создаётся событие router_unreachable.
	UnreachableAfter time.Duration
}

func (m MonitorConfig) withDefaults() MonitorConfig {
	if m.GoneAfter <= 0 {
		m.GoneAfter = domain.DefaultGoneAfter
	}
	if m.ClientKeep <= 0 {
		m.ClientKeep = domain.DefaultClientKeep
	}
	if m.UnreachableAfter <= 0 {
		m.UnreachableAfter = domain.DefaultUnreachableAfter
	}
	return m
}

// SetMonitorConfig задаёт пороги мониторинга. Вызывается один раз при запуске, до начала работы.
func (s *Store) SetMonitorConfig(c MonitorConfig) { s.mon = c.withDefaults() }

func (s *Store) monitor() MonitorConfig { return s.mon.withDefaults() }

// raiseEvent записывает событие в транзакции вызывающего. Одно ОТКРЫТОЕ событие на (роутер, вид, subject): событие-
// состояние при повторе не меняется; разовое — обновляется (время, адрес, интерфейс, детали), а не множится. routerID
// пуст — системное событие. Возвращает true, если создана новая запись.
func raiseEvent(ctx context.Context, tx *sql.Tx, routerID string, d domain.EventDraft, now time.Time) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM router_events
		WHERE COALESCE(router_id, '') = ? AND kind = ? AND subject = ? AND open = 1`, routerID, d.Kind, d.Subject).Scan(&id)
	switch {
	case err == nil:
		if domain.IsStateEvent(d.Kind) {
			return false, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE router_events SET at = ?, mac = ?, ip = ?, interface = ?, details_json = ?,
			ack_at = NULL, ack_by = NULL WHERE id = ?`, formatTime(now), nullString(d.MAC), nullString(d.IP),
			nullString(d.Interface), domain.DetailsJSON(d.Details), id); err != nil {
			return false, fmt.Errorf("событие роутера: %w", err)
		}
		return false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("событие роутера: %w", err)
	}
	var rid any
	if routerID != "" {
		rid = routerID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO router_events
		(at, router_id, kind, severity, subject, mac, ip, interface, details_json, open) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
		formatTime(now), rid, d.Kind, eventSeverity(d), d.Subject, nullString(d.MAC), nullString(d.IP),
		nullString(d.Interface), domain.DetailsJSON(d.Details)); err != nil {
		return false, fmt.Errorf("событие роутера: %w", err)
	}
	return true, nil
}

// eventSeverity — важность события: заданная в черновике или принятая для вида.
func eventSeverity(d domain.EventDraft) string {
	if d.Severity != "" && domain.ValidEventSeverity(d.Severity) {
		return d.Severity
	}
	return domain.EventSeverityOf(d.Kind)
}

// closeEvents закрывает открытые события вида kind роутера (все subject, если subject == nil). Возвращает число закрытых.
func closeEvents(ctx context.Context, tx *sql.Tx, routerID, kind string, subject *string, now time.Time) (int64, error) {
	q := `UPDATE router_events SET open = 0, closed_at = ? WHERE COALESCE(router_id, '') = ? AND kind = ? AND open = 1`
	args := []any{formatTime(now), routerID, kind}
	if subject != nil {
		q, args = q+" AND subject = ?", append(args, *subject)
	}
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("событие роутера: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// EventFilter — условия списка событий. BeforeID — курсор (события со старшим номером не берутся).
type EventFilter struct {
	RouterID string
	Kind     string
	Severity string
	Open     *bool
	Acked    *bool
	From     *time.Time
	To       *time.Time
	BeforeID int64
	Limit    int
}

func (f EventFilter) where() (string, []any) {
	where, args := []string{"1 = 1"}, []any(nil)
	if f.BeforeID > 0 {
		where, args = append(where, "e.id < ?"), append(args, f.BeforeID)
	}
	if f.RouterID != "" {
		where, args = append(where, "e.router_id = ?"), append(args, f.RouterID)
	}
	if f.Kind != "" {
		where, args = append(where, "e.kind = ?"), append(args, f.Kind)
	}
	if f.Severity != "" {
		where, args = append(where, "e.severity = ?"), append(args, f.Severity)
	}
	if f.Open != nil {
		where, args = append(where, "e.open = ?"), append(args, b2i(*f.Open))
	}
	if f.Acked != nil {
		if *f.Acked {
			where = append(where, "e.ack_at IS NOT NULL")
		} else {
			where = append(where, "e.ack_at IS NULL")
		}
	}
	if f.From != nil {
		where, args = append(where, "e.at >= ?"), append(args, formatTime(*f.From))
	}
	if f.To != nil {
		where, args = append(where, "e.at <= ?"), append(args, formatTime(*f.To))
	}
	return strings.Join(where, " AND "), args
}

const eventSelect = `SELECT e.id, e.at, e.router_id, r.name, e.kind, e.severity, e.mac, e.ip, e.interface, e.details_json, e.open,
	e.ack_at, e.ack_by FROM router_events e LEFT JOIN routers r ON r.id = e.router_id`

func scanEvent(row rowScanner) (domain.RouterEvent, error) {
	var (
		e                                    domain.RouterEvent
		at, details                          string
		rid, rname, mac, ip, iface, ack, who sql.NullString
		open                                 int
	)
	if err := row.Scan(&e.ID, &at, &rid, &rname, &e.Kind, &e.Severity, &mac, &ip, &iface, &details, &open, &ack, &who); err != nil {
		return domain.RouterEvent{}, err
	}
	var err error
	if e.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return domain.RouterEvent{}, fmt.Errorf("событие роутера: время: %w", err)
	}
	e.RouterID, e.RouterName, e.MAC, e.IP, e.Interface = rid.String, rname.String, mac.String, ip.String, iface.String
	e.Open, e.AckBy = open == 1, who.String
	if ack.Valid {
		t, err := time.Parse(time.RFC3339Nano, ack.String)
		if err != nil {
			return domain.RouterEvent{}, fmt.Errorf("событие роутера: время: %w", err)
		}
		e.AckAt = &t
	}
	e.Details = map[string]string{}
	if err := json.Unmarshal([]byte(details), &e.Details); err != nil {
		return domain.RouterEvent{}, fmt.Errorf("событие роутера: детали: %w", err)
	}
	return e, nil
}

// ListEvents возвращает события от новых к старым, не больше Limit (0 — 50).
func (s *Store) ListEvents(ctx context.Context, f EventFilter) ([]domain.RouterEvent, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	w, args := f.where()
	rows, err := s.db.QueryContext(ctx, eventSelect+" WHERE "+w+" ORDER BY e.id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("список событий: %w", err)
	}
	defer rows.Close()
	var out []domain.RouterEvent
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("список событий: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("список событий: %w", err)
	}
	return out, nil
}

// CountEvents — сколько событий подходит под условия (курсор и Limit не учитываются).
func (s *Store) CountEvents(ctx context.Context, f EventFilter) (int, error) {
	f.BeforeID = 0
	w, args := f.where()
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM router_events e WHERE "+w, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("число событий: %w", err)
	}
	return n, nil
}

// stateKindsSQL — список видов событий-состояний для SQL (константы из кода, не ввод пользователя).
func stateKindsSQL() string {
	var q []string
	for _, k := range domain.EventKinds {
		if domain.IsStateEvent(k) {
			q = append(q, "'"+k+"'")
		}
	}
	return strings.Join(q, ", ")
}

// AckEvents подтверждает события. Разовое событие закрывается (open = 0); событие-состояние остаётся открытым, пока
// действует условие, но больше не считается неподтверждённым. Уже подтверждённые и неизвестные номера пропускаются.
// Возвращает числа подтверждённых и пропущенных. Номера повторяются — считаются один раз.
func (s *Store) AckEvents(ctx context.Context, ids []int64, by string, now time.Time) (acked, skipped int, err error) {
	seen := map[int64]bool{}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		acked, skipped = 0, 0
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			res, err := tx.ExecContext(ctx, `UPDATE router_events SET ack_at = ?, ack_by = ?,
				open = CASE WHEN kind IN (`+stateKindsSQL()+`) THEN open ELSE 0 END,
				closed_at = CASE WHEN kind IN (`+stateKindsSQL()+`) THEN closed_at ELSE ? END
				WHERE id = ? AND ack_at IS NULL`, formatTime(now), by, formatTime(now), id)
			if err != nil {
				return fmt.Errorf("подтверждение события: %w", err)
			}
			if n, _ := res.RowsAffected(); n == 1 {
				acked++
			} else {
				skipped++
			}
		}
		return nil
	})
	return acked, skipped, err
}

// AckEvent подтверждает одно событие и возвращает его. Нет такого — ErrEventNotFound; уже подтверждённое возвращается как есть.
func (s *Store) AckEvent(ctx context.Context, id int64, by string, now time.Time) (domain.RouterEvent, error) {
	var out domain.RouterEvent
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM router_events WHERE id = ?", id).Scan(&n); err != nil {
			return fmt.Errorf("подтверждение события: %w", err)
		}
		if n == 0 {
			return ErrEventNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE router_events SET ack_at = ?, ack_by = ?,
			open = CASE WHEN kind IN (`+stateKindsSQL()+`) THEN open ELSE 0 END,
			closed_at = CASE WHEN kind IN (`+stateKindsSQL()+`) THEN closed_at ELSE ? END
			WHERE id = ? AND ack_at IS NULL`, formatTime(now), by, formatTime(now), id); err != nil {
			return fmt.Errorf("подтверждение события: %w", err)
		}
		var err error
		out, err = scanEvent(tx.QueryRowContext(ctx, eventSelect+" WHERE e.id = ?", id))
		return err
	})
	return out, err
}

// SeverityCounts — число событий по важности.
type SeverityCounts struct {
	Info     int
	Warn     int
	Critical int
}

// RoutersSummary — сводка по роутерам и событиям. Состояние планировщика добавляет сервис.
type RoutersSummary struct {
	Total, Unchecked, OK, Unreachable, Paused, NoPassword int
	// NotPolled — роутеры без опроса по расписанию (пересекается с остальными счётчиками).
	NotPolled     int
	PollingRouter int
	OpenEvents    SeverityCounts
	UnackedEvents SeverityCounts
}

// Summary считает роутеры по состояниям и события по важности. Открытые — open = 1; неподтверждённые — без ack_at.
func (s *Store) Summary(ctx context.Context) (RoutersSummary, error) {
	var out RoutersSummary
	rows, err := s.db.QueryContext(ctx, "SELECT state, count(*) FROM routers GROUP BY state")
	if err != nil {
		return RoutersSummary{}, fmt.Errorf("сводка роутеров: %w", err)
	}
	for rows.Next() {
		var (
			st string
			n  int
		)
		if err := rows.Scan(&st, &n); err != nil {
			rows.Close()
			return RoutersSummary{}, fmt.Errorf("сводка роутеров: %w", err)
		}
		out.Total += n
		switch st {
		case domain.RouterUnchecked:
			out.Unchecked = n
		case domain.RouterOK:
			out.OK = n
		case domain.RouterUnreachable:
			out.Unreachable = n
		case domain.RouterPaused:
			out.Paused = n
		case domain.RouterNoPass:
			out.NoPassword = n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RoutersSummary{}, fmt.Errorf("сводка роутеров: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(poll_enabled), 0) FROM routers`).Scan(&out.PollingRouter); err != nil {
		return RoutersSummary{}, fmt.Errorf("сводка роутеров: %w", err)
	}
	out.NotPolled = out.Total - out.PollingRouter
	count := func(where string, dst *SeverityCounts) error {
		rows, err := s.db.QueryContext(ctx, "SELECT severity, count(*) FROM router_events WHERE "+where+" GROUP BY severity")
		if err != nil {
			return fmt.Errorf("сводка событий: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				sev string
				n   int
			)
			if err := rows.Scan(&sev, &n); err != nil {
				return fmt.Errorf("сводка событий: %w", err)
			}
			switch sev {
			case domain.SeverityInfo:
				dst.Info = n
			case domain.SeverityWarn:
				dst.Warn = n
			case domain.SeverityCritical:
				dst.Critical = n
			}
		}
		return rows.Err()
	}
	if err := count("open = 1", &out.OpenEvents); err != nil {
		return RoutersSummary{}, err
	}
	if err := count("ack_at IS NULL", &out.UnackedEvents); err != nil {
		return RoutersSummary{}, err
	}
	return out, nil
}

// CleanupRouterData — ночная чистка: события старше срока хранения (закрытые), пропавшие устройства старше ClientKeep,
// события «пропало устройство», у которых строки устройства уже нет, и события паузы у роутеров, которые больше не на
// паузе. Возвращает числа удалённых событий и устройств.
func (s *Store) CleanupRouterData(ctx context.Context, now time.Time, eventsKeep time.Duration) (events, clients int64, err error) {
	mon := s.monitor()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM router_clients WHERE present = 0 AND last_collected_at < ?",
			formatTime(now.Add(-mon.ClientKeep)))
		if err != nil {
			return fmt.Errorf("чистка устройств: %w", err)
		}
		clients, _ = res.RowsAffected()
		if _, err := tx.ExecContext(ctx, `UPDATE router_events SET open = 0, closed_at = ?
			WHERE kind = ? AND open = 1 AND NOT EXISTS
			 (SELECT 1 FROM router_clients c WHERE c.router_id = router_events.router_id AND c.mac = router_events.subject)`,
			formatTime(now), domain.EventDeviceGone); err != nil {
			return fmt.Errorf("чистка событий: %w", err)
		}
		if err := reconcilePaused(ctx, tx, now); err != nil {
			return err
		}
		if eventsKeep > 0 {
			res, err := tx.ExecContext(ctx, "DELETE FROM router_events WHERE open = 0 AND at < ?", formatTime(now.Add(-eventsKeep)))
			if err != nil {
				return fmt.Errorf("чистка событий: %w", err)
			}
			events, _ = res.RowsAffected()
		}
		return nil
	})
	return events, clients, err
}

// ReconcileRouterEvents закрывает события паузы у роутеров, которые больше не на паузе (пароль сменили, отпечаток приняли).
func (s *Store) ReconcileRouterEvents(ctx context.Context, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return reconcilePaused(ctx, tx, now) })
}

func reconcilePaused(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE router_events SET open = 0, closed_at = ? WHERE kind = ? AND open = 1
		AND router_id IN (SELECT id FROM routers WHERE state <> 'paused')`, formatTime(now), domain.EventRouterPaused); err != nil {
		return fmt.Errorf("события паузы: %w", err)
	}
	return nil
}
