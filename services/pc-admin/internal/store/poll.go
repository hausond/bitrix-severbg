package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
)

// Автоопрос машин (шаг 10.15): итоги попыток опроса, пауза после отказа во входе, рабочий выключатель.

// settingPollEnabled — ключ рабочего выключателя автоопроса в service_settings.
const settingPollEnabled = "poll_enabled"

// RecordPoll записывает итог попытки опроса машины по виду kind (вручную или автоопросом): время, число попыток
// подряд без соединения и код причины (пусто — удалось). Отказ во входе (domain.IsPauseCode) ставит паузу
// автоопроса, любой другой итог её снимает — так ручной опрос возобновляет автоопрос, а повторный отказ ставит
// паузу снова. Результат сообщает, вошла ли машина в паузу и вышла ли из неё. Машины нет — ErrNotFound.
func (s *Store) RecordPoll(ctx context.Context, machineID string, kind domain.PollKind, at time.Time, code string) (domain.PollChange, error) {
	var change domain.PollChange
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		change = domain.PollChange{}
		var prevReason sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT reason FROM poll_pause WHERE machine_id = ?", machineID).Scan(&prevReason); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("запись итога опроса: %w", err)
		}
		failures := 0
		if domain.IsUnreachableCode(code) {
			var prev int
			err := tx.QueryRowContext(ctx, "SELECT failures FROM poll_state WHERE machine_id = ? AND kind = ?", machineID, string(kind)).Scan(&prev)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("запись итога опроса: %w", err)
			}
			failures = prev + 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO poll_state (machine_id, kind, attempted_at, failures, error_code)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (machine_id, kind) DO UPDATE SET attempted_at = excluded.attempted_at, failures = excluded.failures,
				error_code = excluded.error_code`,
			machineID, string(kind), formatTime(at), failures, nullString(code)); err != nil {
			return mapSnapshotError(err, "итог опроса")
		}
		switch {
		case domain.IsPauseCode(code):
			if _, err := tx.ExecContext(ctx, `INSERT INTO poll_pause (machine_id, reason, since) VALUES (?, ?, ?)
				ON CONFLICT (machine_id) DO UPDATE SET reason = excluded.reason`, machineID, code, formatTime(at)); err != nil {
				return mapSnapshotError(err, "пауза автоопроса")
			}
			change.Paused = !prevReason.Valid
		case prevReason.Valid:
			if _, err := tx.ExecContext(ctx, "DELETE FROM poll_pause WHERE machine_id = ?", machineID); err != nil {
				return fmt.Errorf("снятие паузы автоопроса: %w", err)
			}
			change.Resumed = prevReason.String
		}
		return nil
	})
	return change, err
}

// resumePoll снимает паузу автоопроса машины (смена пароля, сброс отпечатка хоста, установка ключа) и, если пауза
// была, пишет в ту же транзакцию запись аудита «пауза снята» от имени сервиса: код прежней причины и что её сняло.
func resumePoll(ctx context.Context, tx *sql.Tx, machineID string, now time.Time, requestID, why string) error {
	var reason string
	err := tx.QueryRowContext(ctx, "SELECT reason FROM poll_pause WHERE machine_id = ?", machineID).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("снятие паузы автоопроса: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM poll_pause WHERE machine_id = ?", machineID); err != nil {
		return fmt.Errorf("снятие паузы автоопроса: %w", err)
	}
	if requestID == "" {
		requestID = reqid.New()
	}
	return appendAudit(ctx, tx, domain.AuditRecord{Actor: domain.ActorSystem, Caller: domain.CallerSystem, Action: domain.ActionPollResume,
		Result: domain.ResultOK, Detail: "пауза автоопроса снята (" + reason + "): " + why, RequestID: requestID}, machineID, now)
}

// ListPollSchedule возвращает по каждой машине то, что нужно планировщику: состояние, паузу и последние попытки по
// видам. Время последней попытки — позднее из записанного итога попытки и времени сохранённого снимка: так машины,
// опрошенные до появления автоопроса (ручным опросом), не опрашиваются повторно в момент первого запуска.
func (s *Store) ListPollSchedule(ctx context.Context) ([]domain.PollSchedule, error) {
	byID := map[string]*domain.PollSchedule{}
	var order []string

	rows, err := s.db.QueryContext(ctx, `SELECT m.id, ms.online, ms.collected_at, pp.reason
		FROM machines m LEFT JOIN machine_status ms ON ms.machine_id = m.id
		LEFT JOIN poll_pause pp ON pp.machine_id = m.id ORDER BY m.id`)
	if err != nil {
		return nil, fmt.Errorf("расписание опроса: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id                string
			online            sql.NullInt64
			collected, paused sql.NullString
		)
		if err := rows.Scan(&id, &online, &collected, &paused); err != nil {
			return nil, fmt.Errorf("расписание опроса: %w", err)
		}
		sc := &domain.PollSchedule{MachineID: id, PausedReason: paused.String, Kinds: map[domain.PollKind]domain.PollKindState{}}
		if online.Valid {
			v := online.Int64 == 1
			sc.Online = &v
		}
		if collected.Valid {
			t, err := time.Parse(time.RFC3339Nano, collected.String)
			if err != nil {
				return nil, fmt.Errorf("расписание опроса: collected_at: %w", err)
			}
			sc.StatusCollectedAt = t
			sc.Kinds[domain.PollStatus] = domain.PollKindState{LastAttempt: t}
		}
		byID[id] = sc
		order = append(order, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("расписание опроса: %w", err)
	}
	// Одно соединение с базой: следующий запрос — после закрытия предыдущего.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("расписание опроса: %w", err)
	}

	// Время удачных снимков тяжёлых видов (опрошенных до автоопроса).
	for kind, table := range map[domain.PollKind]string{domain.PollPorts: metaPorts, domain.PollSoftware: "machine_software_meta",
		domain.PollFirewall: metaFirewall} {
		if err := s.mergeSnapshotTimes(ctx, byID, kind, table); err != nil {
			return nil, err
		}
	}
	if err := s.mergePollState(ctx, byID); err != nil {
		return nil, err
	}
	out := make([]domain.PollSchedule, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

// mergeSnapshotTimes вливает в расписание время сохранённого снимка вида kind из его meta-таблицы.
func (s *Store) mergeSnapshotTimes(ctx context.Context, byID map[string]*domain.PollSchedule, kind domain.PollKind, table string) error {
	rows, err := s.db.QueryContext(ctx, "SELECT machine_id, collected_at FROM "+table+" WHERE collected_at IS NOT NULL")
	if err != nil {
		return fmt.Errorf("расписание опроса: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			return fmt.Errorf("расписание опроса: %w", err)
		}
		if err := mergeAttempt(byID, id, kind, at, nil); err != nil {
			return err
		}
	}
	return rows.Err()
}

// mergePollState вливает в расписание записанные итоги попыток и число неудач подряд.
func (s *Store) mergePollState(ctx context.Context, byID map[string]*domain.PollSchedule) error {
	rows, err := s.db.QueryContext(ctx, "SELECT machine_id, kind, attempted_at, failures FROM poll_state")
	if err != nil {
		return fmt.Errorf("расписание опроса: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, kind, at string
			failures     int
		)
		if err := rows.Scan(&id, &kind, &at, &failures); err != nil {
			return fmt.Errorf("расписание опроса: %w", err)
		}
		if err := mergeAttempt(byID, id, domain.PollKind(kind), at, &failures); err != nil {
			return err
		}
	}
	return rows.Err()
}

// mergeAttempt оставляет у вида более позднее время попытки; failures (если задан) — число неудач подряд.
func mergeAttempt(byID map[string]*domain.PollSchedule, id string, kind domain.PollKind, at string, failures *int) error {
	sc, ok := byID[id]
	if !ok {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return fmt.Errorf("расписание опроса: время попытки: %w", err)
	}
	cur := sc.Kinds[kind]
	if t.After(cur.LastAttempt) {
		cur.LastAttempt = t
	}
	if failures != nil {
		cur.Failures = *failures
	}
	sc.Kinds[kind] = cur
	return nil
}

// CountPausedMachines — сколько машин автоопрос не опрашивает из-за отказа во входе.
func (s *Store) CountPausedMachines(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM poll_pause").Scan(&n); err != nil {
		return 0, fmt.Errorf("число машин в паузе: %w", err)
	}
	return n, nil
}

// attemptedAt возвращает время последней попытки опроса вида kind: позднее из записанного итога и времени сохранённого
// снимка collected. nil — опросов не было.
func (s *Store) attemptedAt(ctx context.Context, machineID string, kind domain.PollKind, collected *time.Time) (*time.Time, error) {
	var at sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT attempted_at FROM poll_state WHERE machine_id = ? AND kind = ?", machineID, string(kind)).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("время попытки опроса: %w", err)
	}
	out := collected
	if at.Valid {
		t, err := time.Parse(time.RFC3339Nano, at.String)
		if err != nil {
			return nil, fmt.Errorf("время попытки опроса: %w", err)
		}
		if out == nil || t.After(*out) {
			out = &t
		}
	}
	return out, nil
}

// PollRuntimeEnabled — рабочий выключатель автоопроса; по умолчанию (записи нет) включён.
func (s *Store) PollRuntimeEnabled(ctx context.Context) (bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM service_settings WHERE key = ?", settingPollEnabled).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("выключатель автоопроса: %w", err)
	}
	return v != "false", nil
}

// SetPollRuntime меняет рабочий выключатель автоопроса и пишет аудит в одной транзакции. Значение не изменилось —
// запись в аудит не делается (changed == false).
func (s *Store) SetPollRuntime(ctx context.Context, enabled bool, now time.Time, a domain.AuditRecord) (changed bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		changed = false
		cur := true
		var v string
		switch err := tx.QueryRowContext(ctx, "SELECT value FROM service_settings WHERE key = ?", settingPollEnabled).Scan(&v); {
		case err == nil:
			cur = v != "false"
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("выключатель автоопроса: %w", err)
		}
		if cur == enabled {
			return nil
		}
		val := "true"
		if !enabled {
			val = "false"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			settingPollEnabled, val, formatTime(now)); err != nil {
			return fmt.Errorf("выключатель автоопроса: %w", err)
		}
		changed = true
		return appendAudit(ctx, tx, a, "", now)
	})
	return changed, err
}
