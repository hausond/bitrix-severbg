package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Опрос роутеров по расписанию (шаг 10.18c): расписание, события по итогам сеанса, общее состояние планировщика.

// pollStateSelect — столбцы расписания из router_poll_state (таблица под псевдонимом alias; poll_enabled в неё не входит:
// он лежит в routers). Для роутера без строки расписания (опрос ещё не шёл) COALESCE даёт нулевые значения.
func pollStateSelect(alias string) string {
	return strings.NewReplacer("@", alias+".").Replace(`@next_due_at, COALESCE(@consecutive_failures, 0), @last_profile,
	@last_polled_at, @last_ok_at, @last_sections_at, @last_config_at, @last_error_code, @unreachable_since,
	COALESCE(@armed, 0), COALESCE(@devices_armed, 0)`)
}

func scanPollState(row rowScanner, id string, extra ...any) (domain.PollState, error) {
	var (
		st                                                 = domain.PollState{RouterID: id}
		on, armed, devArmed                                int
		next, profile, polled, ok, sec, cfg, code, unreach sql.NullString
	)
	dest := append(append([]any{}, extra...), &on, &next, &st.ConsecutiveFailures, &profile, &polled, &ok, &sec, &cfg, &code, &unreach, &armed, &devArmed)
	if err := row.Scan(dest...); err != nil {
		return domain.PollState{}, err
	}
	st.Enabled, st.Armed, st.DevicesArmed = on == 1, armed == 1, devArmed == 1
	st.LastProfile, st.LastErrorCode = profile.String, code.String
	for _, f := range []struct {
		src sql.NullString
		dst **time.Time
	}{{next, &st.NextDueAt}, {polled, &st.LastPolledAt}, {ok, &st.LastOKAt}, {sec, &st.LastSectionsAt},
		{cfg, &st.LastConfigAt}, {unreach, &st.UnreachableSince}} {
		if !f.src.Valid {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, f.src.String)
		if err != nil {
			return domain.PollState{}, fmt.Errorf("состояние опроса: время: %w", err)
		}
		*f.dst = &t
	}
	return st, nil
}

// loadPollState читает состояние опроса роутера (poll_enabled — из routers, расписание — из router_poll_state, которой
// у роутера может не быть). Роутера нет — ErrRouterNotFound.
func loadPollState(ctx context.Context, q queryRower, id string) (domain.PollState, error) {
	st, err := scanPollState(q.QueryRowContext(ctx, "SELECT r.poll_enabled, "+pollStateSelect("p")+
		" FROM routers r LEFT JOIN router_poll_state p ON p.router_id = r.id WHERE r.id = ?", id), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.PollState{}, ErrRouterNotFound
	case err != nil:
		return domain.PollState{}, fmt.Errorf("состояние опроса: %w", err)
	}
	return st, nil
}

// PollTarget — роутер с включённым опросом и его расписание.
type PollTarget struct {
	domain.PollState
	// State и PausedReason — состояние роутера в реестре (опрашиваются только не приостановленные и с паролем).
	State        string
	PausedReason string
	// Access — вход по ключу установлен.
	HasPassword bool
}

// ListPollTargets возвращает роутеры с включённым опросом (по возрастанию id).
func (s *Store) ListPollTargets(ctx context.Context) ([]PollTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.state, r.paused_reason, r.password_enc IS NOT NULL OR EXISTS
		(SELECT 1 FROM router_access a WHERE a.router_id = r.id), r.poll_enabled, `+pollStateSelect("p")+`
		FROM routers r LEFT JOIN router_poll_state p ON p.router_id = r.id WHERE r.poll_enabled = 1 ORDER BY r.id`)
	if err != nil {
		return nil, fmt.Errorf("роутеры в опросе: %w", err)
	}
	defer rows.Close()
	var out []PollTarget
	for rows.Next() {
		var (
			id, state string
			paused    sql.NullString
			pw        int
		)
		st, err := scanPollStateWith(rows, &id, &state, &paused, &pw)
		if err != nil {
			return nil, fmt.Errorf("роутеры в опросе: %w", err)
		}
		st.RouterID = id
		out = append(out, PollTarget{PollState: st, State: state, PausedReason: paused.String, HasPassword: pw == 1})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("роутеры в опросе: %w", err)
	}
	return out, nil
}

func scanPollStateWith(row rowScanner, extra ...any) (domain.PollState, error) {
	return scanPollState(row, "", extra...)
}

// ScheduleRouterPoll задаёт время следующего опроса (первое назначение с джиттером или перенос).
func (s *Store) ScheduleRouterPoll(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO router_poll_state (router_id, next_due_at) VALUES (?, ?)
		ON CONFLICT (router_id) DO UPDATE SET next_due_at = excluded.next_due_at`, id, formatTime(at))
	if err != nil {
		return fmt.Errorf("расписание опроса: %w", err)
	}
	return nil
}

// MarkPollDeferred записывает, что опрос не состоялся до подключения (отказ защиты: пауза, интервал, нет пароля,
// нет ключа шифрования): время следующей попытки и код причины, без подключения и без роста числа неудач.
func (s *Store) MarkPollDeferred(ctx context.Context, id string, next time.Time, code string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO router_poll_state (router_id, next_due_at, last_error_code, last_polled_at)
		VALUES (?, ?, ?, ?) ON CONFLICT (router_id) DO UPDATE SET next_due_at = excluded.next_due_at,
		last_error_code = excluded.last_error_code, last_polled_at = excluded.last_polled_at`,
		id, formatTime(next), nullString(code), formatTime(now))
	if err != nil {
		return fmt.Errorf("расписание опроса: %w", err)
	}
	return nil
}

// PollToggleResult — итог включения или выключения опроса пачкой.
type PollToggleResult struct {
	Changed           int
	Unchanged         int
	SkippedNoPassword int
}

// setPollEnabled включает или выключает опрос роутера (routers.poll_enabled) в транзакции вызывающего. Включение
// сбрасывает расписание (первый опрос получит смещение у планировщика), счётчик неудач и «взведённость»: первый опрос
// после включения снова запоминает исходное состояние и событий об изменениях не создаёт. Выключение закрывает события
// недоступности. Возвращает true, если состояние изменилось; роутера нет — ErrRouterNotFound.
func setPollEnabled(ctx context.Context, tx *sql.Tx, id string, enabled bool, now time.Time) (bool, error) {
	st, err := loadPollState(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if st.Enabled == enabled {
		return false, nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE routers SET poll_enabled = ? WHERE id = ?", b2i(enabled), id); err != nil {
		return false, fmt.Errorf("включение опроса: %w", err)
	}
	if enabled {
		_, err = tx.ExecContext(ctx, `UPDATE router_poll_state SET next_due_at = NULL, consecutive_failures = 0,
			unreachable_since = NULL, last_error_code = NULL, armed = 0, devices_armed = 0 WHERE router_id = ?`, id)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE router_poll_state SET next_due_at = NULL WHERE router_id = ?", id)
		if err == nil {
			_, err = closeEvents(ctx, tx, id, domain.EventRouterUnreachable, nil, now)
		}
	}
	if err != nil {
		return false, fmt.Errorf("включение опроса: %w", err)
	}
	return true, nil
}

// SetRoutersPoll включает или выключает опрос у нескольких роутеров одной транзакцией и пишет одну запись аудита.
// Неизвестный id — ErrRouterNotFound (ничего не изменено). При включении роутеры без пароля и без доступа по ключу
// пропускаются.
func (s *Store) SetRoutersPoll(ctx context.Context, ids []string, enabled bool, now time.Time, a domain.AuditRecord) (PollToggleResult, error) {
	var out PollToggleResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		out = PollToggleResult{}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			var hasPass int
			err := tx.QueryRowContext(ctx, `SELECT password_enc IS NOT NULL OR EXISTS
				(SELECT 1 FROM router_access a WHERE a.router_id = routers.id) FROM routers WHERE id = ?`, id).Scan(&hasPass)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return ErrRouterNotFound
			case err != nil:
				return fmt.Errorf("включение опроса: %w", err)
			}
			if enabled && hasPass == 0 {
				out.SkippedNoPassword++
				continue
			}
			changed, err := setPollEnabled(ctx, tx, id, enabled, now)
			if err != nil {
				return err
			}
			if changed {
				out.Changed++
			} else {
				out.Unchanged++
			}
		}
		a.Detail = "changed=" + strconv.Itoa(out.Changed) + "; unchanged=" + strconv.Itoa(out.Unchanged) +
			"; skipped_no_password=" + strconv.Itoa(out.SkippedNoPassword)
		return appendAudit(ctx, tx, a, "", now)
	})
	return out, err
}

// SaveRouterPollCheck записывает итог опроса «только проверка связи» одной транзакцией: состояние роутера (как при
// проверке связи), расписание и события роутера (недоступность, пауза, возвращение, перезагрузка, версия).
func (s *Store) SaveRouterPollCheck(ctx context.Context, id string, o domain.RouterCheckOutcome, poll domain.PollSave, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		pc, err := s.newPollCtx(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if err := saveRouterOutcome(ctx, tx, id, o, now, a); err != nil {
			return err
		}
		if err := outcomeEvents(ctx, tx, pc, o); err != nil {
			return err
		}
		if err := savePoll(ctx, tx, pc, poll, o, false, false, false); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// ---- События по итогам сеанса ----

// pollCtx — состояние роутера до сеанса и условия записи событий.
type pollCtx struct {
	id  string
	cur domain.Router
	ps  domain.PollState
	// watching — опрос роутера включён (routers.poll_enabled): события создаются только для наблюдаемых роутеров.
	watching bool
	mon      MonitorConfig
	now      time.Time
}

func (s *Store) newPollCtx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (*pollCtx, error) {
	cur, err := getRouter(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	ps, err := loadPollState(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return &pollCtx{id: id, cur: cur, ps: ps, watching: ps.Enabled, mon: s.monitor(), now: now}, nil
}

// outcomeEvents создаёт события по итогу подключения: пауза (отказ входа, чужой ключ), возвращение, перезагрузка и
// смена версии. Перезагрузка и смена версии — только когда исходное состояние уже запомнено (armed).
func outcomeEvents(ctx context.Context, tx *sql.Tx, pc *pollCtx, o domain.RouterCheckOutcome) error {
	if !pc.watching {
		return nil
	}
	switch {
	case o.OK:
		if _, err := closeEvents(ctx, tx, pc.id, domain.EventRouterPaused, nil, pc.now); err != nil {
			return err
		}
		n, err := closeEvents(ctx, tx, pc.id, domain.EventRouterUnreachable, nil, pc.now)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := raiseEvent(ctx, tx, pc.id, domain.EventDraft{Kind: domain.EventRouterRecovered}, pc.now); err != nil {
				return err
			}
		}
		if !pc.ps.Armed {
			return nil
		}
		if domain.Rebooted(pc.cur.UptimeSeconds, o.UptimeSeconds) {
			d := domain.EventDraft{Kind: domain.EventRouterRebooted, Details: domain.Details("uptime_seconds", strconv.FormatInt(*o.UptimeSeconds, 10))}
			if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
				return err
			}
		}
		if pc.cur.ROSVersion != "" && o.ROSVersion != "" && pc.cur.ROSVersion != o.ROSVersion {
			d := domain.EventDraft{Kind: domain.EventRouterVersion, Details: domain.Details("old", pc.cur.ROSVersion, "new", o.ROSVersion)}
			if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
				return err
			}
		}
	case domain.IsPausingFailure(o.ErrorCode):
		d := domain.EventDraft{Kind: domain.EventRouterPaused, Details: domain.Details("reason", o.ErrorCode)}
		if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
			return err
		}
	}
	return nil
}

// servicesEvents сверяет включённые небезопасные службы с разделом «services» (если сеанс его получил): включённая
// служба — открытое событие router_service_exposed (subject — имя службы); выключенная — событие закрывается. Событие
// создаётся и при первом опросе: это состояние роутера, а не изменение.
func servicesEvents(ctx context.Context, tx *sql.Tx, pc *pollCtx, secs []domain.RouterSectionSave) error {
	if !pc.watching {
		return nil
	}
	for _, sec := range secs {
		if sec.Section != domain.SectionServices || !sec.OK {
			continue
		}
		set, ok := domain.ExposedServices(sec.Data)
		if !ok {
			return nil
		}
		for _, name := range domain.UnsafeServices {
			if set[name] {
				d := domain.EventDraft{Kind: domain.EventRouterServiceOpen, Subject: name, Details: domain.Details("service", name)}
				if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
					return err
				}
				continue
			}
			subj := name
			if _, err := closeEvents(ctx, tx, pc.id, domain.EventRouterServiceOpen, &subj, pc.now); err != nil {
				return err
			}
		}
	}
	return nil
}

// deviceEvents записывает события сравнения снимков устройств.
func deviceEvents(ctx context.Context, tx *sql.Tx, pc *pollCtx, d domain.DeviceDiff) error {
	for _, e := range d.Events {
		if _, err := raiseEvent(ctx, tx, pc.id, e, pc.now); err != nil {
			return err
		}
	}
	return nil
}

// configEvent создаёт router_config_changed, когда сняли новую версию (по ручному и плановому снимкам), у роутера уже
// была версия и опрос включён и «взведён». Снимки «до» и «после» записи из панели изменением не считаются.
func configEvent(ctx context.Context, tx *sql.Tx, pc *pollCtx, reason string, created, hadPrev bool) error {
	if !pc.watching || !pc.ps.Armed || !created || !hadPrev {
		return nil
	}
	if reason != domain.ConfigReasonManual && reason != domain.ConfigReasonScheduled {
		return nil
	}
	_, err := raiseEvent(ctx, tx, pc.id, domain.EventDraft{Kind: domain.EventRouterConfig}, pc.now)
	return err
}

// savePoll обновляет расписание после сеанса, записанного планировщиком, и создаёт событие недоступности по порогу.
func savePoll(ctx context.Context, tx *sql.Tx, pc *pollCtx, c domain.PollSave, o domain.RouterCheckOutcome, replaced, sectionsRan, configSaved bool) error {
	now := formatTime(pc.now)
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO router_poll_state (router_id) VALUES (?)", pc.id); err != nil {
		return fmt.Errorf("состояние опроса: %w", err)
	}
	sets, args := []string{"next_due_at = ?", "last_polled_at = ?", "last_profile = ?"},
		[]any{formatTime(c.NextDue), now, c.Profiles.Name()}
	add := func(expr string, v ...any) { sets, args = append(sets, expr), append(args, v...) }
	switch {
	case o.OK:
		add("consecutive_failures = 0")
		add("unreachable_since = NULL")
		add("last_ok_at = ?", now)
		add("last_error_code = NULL")
		// Исходное состояние роутера (версия, аптайм, конфигурация) запоминает первый удачный сеанс; исходные устройства —
		// первый удачный сеанс, заменивший снимок.
		add("armed = 1")
		if replaced {
			add("devices_armed = 1")
		}
		if sectionsRan {
			add("last_sections_at = ?", now)
		}
		if configSaved {
			add("last_config_at = ?", now)
		}
	case domain.IsPausingFailure(o.ErrorCode):
		add("consecutive_failures = ?", c.Failures)
		add("last_error_code = ?", o.ErrorCode)
		add("unreachable_since = NULL")
	default:
		add("consecutive_failures = ?", c.Failures)
		add("last_error_code = ?", nullString(o.ErrorCode))
		since := pc.now
		if pc.ps.UnreachableSince != nil {
			since = *pc.ps.UnreachableSince
		} else {
			add("unreachable_since = ?", now)
		}
		if pc.watching && !c.SuppressUnreachable && pc.now.Sub(since) >= pc.mon.UnreachableAfter {
			d := domain.EventDraft{Kind: domain.EventRouterUnreachable, Details: domain.Details("code", o.ErrorCode)}
			if _, err := raiseEvent(ctx, tx, pc.id, d, pc.now); err != nil {
				return err
			}
		}
	}
	args = append(args, pc.id)
	if _, err := tx.ExecContext(ctx, "UPDATE router_poll_state SET "+strings.Join(sets, ", ")+" WHERE router_id = ?", args...); err != nil {
		return fmt.Errorf("состояние опроса: %w", err)
	}
	return nil
}

// ---- Общее состояние планировщика ----

// PollerState возвращает общее состояние планировщика из базы (остановка предохранителем переживает перезапуск).
func (s *Store) PollerState(ctx context.Context) (domain.PollerState, error) {
	var (
		st                   domain.PollerState
		halted, net          int
		reason, hAt, lastCyc sql.NullString
	)
	err := s.db.QueryRowContext(ctx, "SELECT halted, halted_reason, halted_at, last_cycle_at, network_issue FROM router_poller_state WHERE id = 1").
		Scan(&halted, &reason, &hAt, &lastCyc, &net)
	if err != nil {
		return domain.PollerState{}, fmt.Errorf("состояние планировщика: %w", err)
	}
	st.Halted, st.HaltedReason, st.NetworkIssue = halted == 1, reason.String, net == 1
	for _, f := range []struct {
		src sql.NullString
		dst **time.Time
	}{{hAt, &st.HaltedAt}, {lastCyc, &st.LastCycleAt}} {
		if !f.src.Valid {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, f.src.String)
		if err != nil {
			return domain.PollerState{}, fmt.Errorf("состояние планировщика: время: %w", err)
		}
		*f.dst = &t
	}
	return st, nil
}

// HaltPoller останавливает автоматические подключения (предохранитель) и создаёт событие scheduler_halted. Уже
// остановлен — ничего не меняет и возвращает false.
func (s *Store) HaltPoller(ctx context.Context, reason string, now time.Time, details map[string]string) (bool, error) {
	var changed bool
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE router_poller_state SET halted = 1, halted_reason = ?, halted_at = ?
			WHERE id = 1 AND halted = 0`, reason, formatTime(now))
		if err != nil {
			return fmt.Errorf("остановка планировщика: %w", err)
		}
		n, _ := res.RowsAffected()
		if changed = n == 1; !changed {
			return nil
		}
		_, err = raiseEvent(ctx, tx, "", domain.EventDraft{Kind: domain.EventSchedulerHalted, Details: details}, now)
		return err
	})
	return changed, err
}

// ResumePoller снимает остановку. Планировщик не остановлен — false. Закрывает событие scheduler_halted и создаёт
// scheduler_resumed.
func (s *Store) ResumePoller(ctx context.Context, now time.Time, a domain.AuditRecord) (bool, error) {
	var changed bool
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE router_poller_state SET halted = 0, halted_reason = NULL, halted_at = NULL
			WHERE id = 1 AND halted = 1`)
		if err != nil {
			return fmt.Errorf("возобновление планировщика: %w", err)
		}
		n, _ := res.RowsAffected()
		if changed = n == 1; !changed {
			return nil
		}
		if _, err := closeEvents(ctx, tx, "", domain.EventSchedulerHalted, nil, now); err != nil {
			return err
		}
		if _, err := raiseEvent(ctx, tx, "", domain.EventDraft{Kind: domain.EventSchedulerResumed}, now); err != nil {
			return err
		}
		return appendAudit(ctx, tx, a, "", now)
	})
	return changed, err
}

// RecordPollCycle записывает признак сетевой проблемы и, если в этот проход планировщик взял роутеры в опрос
// (dispatched), время цикла; при смене признака создаёт или закрывает событие network_issue (одно на всю проблему,
// а не по событию на роутер).
func (s *Store) RecordPollCycle(ctx context.Context, now time.Time, dispatched, networkIssue bool, details map[string]string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var prev int
		if err := tx.QueryRowContext(ctx, "SELECT network_issue FROM router_poller_state WHERE id = 1").Scan(&prev); err != nil {
			return fmt.Errorf("цикл планировщика: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE router_poller_state SET
			last_cycle_at = CASE WHEN ? = 1 THEN ? ELSE last_cycle_at END, network_issue = ? WHERE id = 1`,
			b2i(dispatched), formatTime(now), b2i(networkIssue)); err != nil {
			return fmt.Errorf("цикл планировщика: %w", err)
		}
		switch {
		case networkIssue && prev == 0:
			_, err := raiseEvent(ctx, tx, "", domain.EventDraft{Kind: domain.EventNetworkIssue, Details: details}, now)
			return err
		case !networkIssue && prev == 1:
			_, err := closeEvents(ctx, tx, "", domain.EventNetworkIssue, nil, now)
			return err
		}
		return nil
	})
}
