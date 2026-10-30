// Package store — состояние обработки заявок в SQLite (modernc.org/sqlite, без cgo).
//
// В базе только служебные данные: ID сделки, статус, вердикт, коды причин,
// id дома из справочника, счётчики и время. Никаких ФИО, адресов, паспортных
// данных, логинов и паролей.
package store

import (
	"bitrix-auto/services/video-access/internal/domain/requests"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // драйвер "sqlite"
)

// Store — хранилище. Безопасно для использования из нескольких горутин.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open открывает (и при необходимости создаёт) базу.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// busy_timeout — на случай, если report читает базу работающего сервиса.
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite — один писатель; так проще и без SQLITE_BUSY
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	return &Store{db: db, now: time.Now}, nil
}

// OpenExisting открывает только существующую базу (для отчётов).
func OpenExisting(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return Open(path)
}

// Close закрывает базу.
func (s *Store) Close() error { return s.db.Close() }

// Ping проверяет доступность базы.
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT count(*) FROM requests").Scan(&n)
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

const requestCols = `deal_id, mode, status, resume_status, verdict, reasons, house_id, user_result,
	attempts, next_attempt_at, last_error, check_ms, created_at, updated_at, checked_at, done_at,
	request_ref, waiting_since, reminded_at, reminders, access_note, form, route, attempt, resident_sig, resident_emailed_at`

type scanner interface{ Scan(dest ...any) error }

func scanRequest(row scanner) (requests.State, error) {
	var r requests.State
	var reasons string
	var next, created, updated, checked, done, waiting, reminded, emailed int64
	err := row.Scan(&r.DealID, &r.Mode, &r.Status, &r.ResumeStatus, &r.Verdict, &reasons, &r.HouseID, &r.UserResult,
		&r.Attempts, &next, &r.LastError, &r.CheckMS, &created, &updated, &checked, &done,
		&r.RequestRef, &waiting, &reminded, &r.Reminders, &r.AccessNote, &r.Form, &r.Route, &r.Attempt, &r.ResidentSig, &emailed)
	if err != nil {
		return r, err
	}
	if reasons != "" {
		r.Reasons = strings.Split(reasons, ",")
	}
	r.NextAttemptAt, r.CreatedAt, r.UpdatedAt, r.CheckedAt, r.DoneAt = fromMS(next), fromMS(created), fromMS(updated), fromMS(checked), fromMS(done)
	r.WaitingSince, r.RemindedAt, r.ResidentEmailedAt = fromMS(waiting), fromMS(reminded), fromMS(emailed)
	return r, nil
}

// Get возвращает заявку; ok=false — записи нет.
func (s *Store) Get(ctx context.Context, dealID int64) (requests.State, bool, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, "SELECT "+requestCols+" FROM requests WHERE deal_id = ?", dealID))
	if errors.Is(err, sql.ErrNoRows) {
		return requests.State{}, false, nil
	}
	return r, err == nil, err
}

// Create добавляет заявку формы form в статусе new. Если запись уже есть — возвращает её.
func (s *Store) Create(ctx context.Context, dealID int64, mode, form string) (requests.State, error) {
	now := ms(s.now())
	_, err := s.db.ExecContext(ctx, `INSERT INTO requests (deal_id, mode, status, form, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(deal_id) DO NOTHING`, dealID, mode, requests.StatusNew, form, now, now)
	if err != nil {
		return requests.State{}, err
	}
	r, _, err := s.Get(ctx, dealID)
	return r, err
}

// Reset начинает обработку заново в другом режиме: журнал действий
// удаляется, заявка возвращается в new.
func (s *Store) Reset(ctx context.Context, dealID int64, mode, form string) (requests.State, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return requests.State{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM actions WHERE deal_id = ?", dealID); err != nil {
		return requests.State{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE deal_id = ?", dealID); err != nil {
		return requests.State{}, err
	}
	if err := tx.Commit(); err != nil {
		return requests.State{}, err
	}
	return s.Create(ctx, dealID, mode, form)
}

// NewAttempt начинает новую попытку обработки (сделку вернули на исходную стадию
// после письма жильцу): записи журнала прошлой попытки переименовываются в
// «<шаг>@<номер попытки>» (история остаётся), заявка возвращается в new с
// attempt+1, в журнал пишется reopened. Форма, режим и данные последнего письма
// жильцу (для ограничения частоты) сохраняются.
func (s *Store) NewAttempt(ctx context.Context, dealID int64) (requests.State, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return requests.State{}, err
	}
	defer tx.Rollback()
	var attempt int
	var mode string
	if err := tx.QueryRowContext(ctx, "SELECT attempt, mode FROM requests WHERE deal_id = ?", dealID).Scan(&attempt, &mode); err != nil {
		return requests.State{}, fmt.Errorf("заявка %d: %w", dealID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET step = step || ? WHERE deal_id = ? AND instr(step, '@') = 0`,
		fmt.Sprintf("@%d", attempt), dealID); err != nil {
		return requests.State{}, err
	}
	now := ms(s.now())
	if _, err := tx.ExecContext(ctx, `UPDATE requests SET status = ?, resume_status = '', verdict = '', reasons = '',
		house_id = '', user_result = '', attempts = 0, next_attempt_at = 0, last_error = '', check_ms = 0, checked_at = 0,
		done_at = 0, request_ref = '', waiting_since = 0, reminded_at = 0, reminders = 0, access_note = '', route = '',
		attempt = attempt + 1, updated_at = ? WHERE deal_id = ?`, requests.StatusNew, now, dealID); err != nil {
		return requests.State{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO actions (deal_id, step, state, result, mode, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, dealID, requests.StepReopened, requests.ActionDone, fmt.Sprintf("attempt:%d", attempt+1), mode, now, now); err != nil {
		return requests.State{}, err
	}
	if err := tx.Commit(); err != nil {
		return requests.State{}, err
	}
	r, _, err := s.Get(ctx, dealID)
	return r, err
}

// Save сохраняет заявку целиком (UpdatedAt — текущее время).
func (s *Store) Save(ctx context.Context, r *requests.State) error {
	r.UpdatedAt = s.now()
	res, err := s.db.ExecContext(ctx, `UPDATE requests SET mode = ?, status = ?, resume_status = ?, verdict = ?,
		reasons = ?, house_id = ?, user_result = ?, attempts = ?, next_attempt_at = ?, last_error = ?, check_ms = ?,
		updated_at = ?, checked_at = ?, done_at = ?, request_ref = ?, waiting_since = ?, reminded_at = ?, reminders = ?,
		access_note = ?, form = ?, route = ?, attempt = ?, resident_sig = ?, resident_emailed_at = ? WHERE deal_id = ?`,
		r.Mode, r.Status, r.ResumeStatus, r.Verdict, strings.Join(r.Reasons, ","), r.HouseID, r.UserResult,
		r.Attempts, ms(r.NextAttemptAt), r.LastError, r.CheckMS, ms(r.UpdatedAt), ms(r.CheckedAt), ms(r.DoneAt),
		r.RequestRef, ms(r.WaitingSince), ms(r.RemindedAt), r.Reminders, r.AccessNote,
		r.Form, r.Route, r.Attempt, r.ResidentSig, ms(r.ResidentEmailedAt), r.DealID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("заявка %d: записи нет в базе", r.DealID)
	}
	return nil
}

// Unfinished — заявки режима mode, обработка которых начата и не закончена
// (кроме окончательно упавших и ждущих документов от жильца).
func (s *Store) Unfinished(ctx context.Context, mode string) ([]requests.State, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+requestCols+` FROM requests
		WHERE mode = ? AND status NOT IN (?, ?) AND NOT (status = ? AND next_attempt_at = 0) ORDER BY deal_id`,
		mode, requests.StatusDone, requests.StatusWaitingDocuments, requests.StatusFailed)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// All — все заявки (для отчётов; ПДн в базе нет).
func (s *Store) All(ctx context.Context) ([]requests.State, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+requestCols+" FROM requests ORDER BY deal_id")
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func collect(rows *sql.Rows) ([]requests.State, error) {
	defer rows.Close()
	var out []requests.State
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetAction возвращает запись журнала; ok=false — действие не начиналось.
func (s *Store) GetAction(ctx context.Context, dealID int64, step requests.Status) (requests.Action, bool, error) {
	a := requests.Action{DealID: dealID, Step: step}
	var started, finished int64
	err := s.db.QueryRowContext(ctx, `SELECT state, result, mode, started_at, finished_at FROM actions
		WHERE deal_id = ? AND step = ?`, dealID, step).Scan(&a.State, &a.Result, &a.Mode, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return requests.Action{}, false, nil
	}
	if err != nil {
		return requests.Action{}, false, err
	}
	a.StartedAt, a.FinishedAt = fromMS(started), fromMS(finished)
	return a, true, nil
}

// Actions — журнал действий заявки в порядке начала.
func (s *Store) Actions(ctx context.Context, dealID int64) ([]requests.Action, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT step, state, result, mode, started_at, finished_at FROM actions
		WHERE deal_id = ? ORDER BY started_at, rowid`, dealID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []requests.Action
	for rows.Next() {
		a := requests.Action{DealID: dealID}
		var started, finished int64
		if err := rows.Scan(&a.Step, &a.State, &a.Result, &a.Mode, &started, &finished); err != nil {
			return nil, err
		}
		a.StartedAt, a.FinishedAt = fromMS(started), fromMS(finished)
		out = append(out, a)
	}
	return out, rows.Err()
}

// StartAction фиксирует начало действия — до вызова внешней системы.
func (s *Store) StartAction(ctx context.Context, dealID int64, step requests.Status, mode string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO actions (deal_id, step, state, mode, started_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(deal_id, step) DO UPDATE SET state = excluded.state, result = '', mode = excluded.mode,
		started_at = excluded.started_at, finished_at = 0`, dealID, step, requests.ActionStarted, mode, ms(s.now()))
	return err
}

// FinishAction фиксирует успешное завершение действия.
func (s *Store) FinishAction(ctx context.Context, dealID int64, step requests.Status, result string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE actions SET state = ?, result = ?, finished_at = ? WHERE deal_id = ? AND step = ?`,
		requests.ActionDone, result, ms(s.now()), dealID, step)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("заявка %d: действие %s не было начато", dealID, step)
	}
	return nil
}

// DeleteAction убирает запись журнала: действие точно не выполнено
// (или должно быть выполнено заново).
func (s *Store) DeleteAction(ctx context.Context, dealID int64, step requests.Status) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM actions WHERE deal_id = ? AND step = ?", dealID, step)
	return err
}

// requests.Stats считает агрегаты по всей базе.
func (s *Store) Stats(ctx context.Context) (requests.Stats, error) {
	st := requests.Stats{ByMode: map[string]int{}, ByStatus: map[requests.Status]int{}, ByVerdict: map[string]int{},
		ByReason: map[string]int{}, ByUserResult: map[string]int{}, ActionsDone: map[requests.Status]int{}}
	rows, err := s.db.QueryContext(ctx, `SELECT mode, status, verdict, reasons, user_result, next_attempt_at,
		check_ms, checked_at, created_at, done_at FROM requests`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	var checkSum, totalSum int64
	for rows.Next() {
		var mode, verdict, reasons, userResult string
		var status requests.Status
		var next, checkMS, checked, created, done int64
		if err := rows.Scan(&mode, &status, &verdict, &reasons, &userResult, &next, &checkMS, &checked, &created, &done); err != nil {
			return st, err
		}
		st.Total++
		st.ByMode[mode]++
		st.ByStatus[status]++
		if verdict != "" {
			st.ByVerdict[verdict]++
		}
		if reasons != "" {
			for _, c := range strings.Split(reasons, ",") {
				st.ByReason[c]++
			}
		}
		if userResult != "" {
			st.ByUserResult[userResult]++
		}
		if status == requests.StatusFailed && next == 0 {
			st.GaveUp++
		}
		if checked != 0 {
			st.Checked++
			checkSum += checkMS
		}
		if status == requests.StatusDone && done != 0 {
			st.Done++
			totalSum += done - created
		}
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	if st.Checked > 0 {
		st.AvgCheck = time.Duration(checkSum/int64(st.Checked)) * time.Millisecond
	}
	if st.Done > 0 {
		st.AvgTotal = time.Duration(totalSum/int64(st.Done)) * time.Millisecond
	}
	arows, err := s.db.QueryContext(ctx, "SELECT step, count(*) FROM actions WHERE state = ? GROUP BY step", requests.ActionDone)
	if err != nil {
		return st, err
	}
	defer arows.Close()
	for arows.Next() {
		var step requests.Status
		var n int
		if err := arows.Scan(&step, &n); err != nil {
			return st, err
		}
		st.ActionsDone[step] = n
	}
	return st, arows.Err()
}
