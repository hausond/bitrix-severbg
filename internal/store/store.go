// Package store — состояние обработки заявок в SQLite (modernc.org/sqlite, без cgo).
//
// В базе только служебные данные: ID сделки, статус, вердикт, коды причин,
// id дома из справочника, счётчики и время. Никаких ФИО, адресов, паспортных
// данных, логинов и паролей.
package store

import (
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

// Status — состояние заявки в конечном автомате.
type Status string

const (
	StatusNew          Status = "new"          // найдена, ещё не проверялась
	StatusChecking     Status = "checking"     // скачивание и проверка документов
	StatusPass         Status = "pass"         // проверка пройдена, дом найден
	StatusReview       Status = "review"       // нужна проверка сотрудником
	StatusProvisioning Status = "provisioning" // поиск псевдопользователя IPEYE и сверка прав
	// StatusRequestingUser — запрос на создание псевдопользователя (дело сотруднику).
	StatusRequestingUser Status = "requesting_user"
	// StatusRequestingRights — пользователь есть, права не совпадают: дело «добавить права».
	StatusRequestingRights Status = "requesting_rights"
	// StatusWaitingUser — ждём, пока псевдопользователь появится или его права
	// исправят; проверка — раз в ipeye.user_check_interval (NextAttemptAt).
	StatusWaitingUser     Status = "waiting_ipeye_user"
	StatusSettingPassword Status = "setting_password" // смена пароля через API IPEYE
	StatusEmailing        Status = "emailing"         // письмо жильцу
	StatusClosingRequest  Status = "closing_request"  // закрыть дело сотруднику
	StatusCommenting      Status = "commenting"       // комментарий сотруднику в таймлайн
	// StatusRequestingReview — дело сотруднику: проверить заявку (внутренние причины).
	StatusRequestingReview Status = "requesting_review"
	// StatusEmailingResident — письмо жильцу: что не так с документами и что прислать.
	StatusEmailingResident Status = "emailing_resident"
	StatusMovingStage      Status = "moving_stage" // перевод сделки на целевую стадию
	// StatusWaitingDocuments — жильцу ушло письмо о документах, сделка на стадии
	// «Ожидает недостающие документы». Вернут на исходную стадию — новая попытка.
	StatusWaitingDocuments Status = "waiting_documents"
	StatusDone             Status = "done"   // обработка завершена
	StatusFailed           Status = "failed" // ошибка; повтор в NextAttemptAt или вручную
)

// Statuses — все статусы в порядке автомата (для отчётов).
var Statuses = []Status{StatusNew, StatusChecking, StatusPass, StatusReview, StatusProvisioning,
	StatusRequestingUser, StatusRequestingRights, StatusWaitingUser, StatusSettingPassword, StatusEmailing, StatusClosingRequest,
	StatusCommenting, StatusRequestingReview, StatusEmailingResident, StatusMovingStage, StatusWaitingDocuments, StatusDone, StatusFailed}

// ActionSteps — шаги-действия (журнал actions) для отчётов и метрик.
var ActionSteps = []Status{StatusRequestingUser, StatusRequestingRights, StatusSettingPassword, StatusEmailing, StatusClosingRequest,
	StatusCommenting, StatusRequestingReview, StatusEmailingResident, StatusMovingStage}

// StepReopened — запись журнала о новой попытке (сделку вернули на исходную стадию).
const StepReopened Status = "reopened"

// Кто разбирает заявку REVIEW (Request.Route).
const (
	RouteResident = "resident" // жилец: письмо о документах
	RouteStaff    = "staff"    // сотрудник: комментарий и дело
)

// Пути выдачи доступа (Request.UserResult).
const (
	UserExisting  = "existing"   // псевдопользователь уже был (повторная заявка) — всё автоматически
	UserRequested = "requested"  // псевдопользователя не было — дело «создать пользователя»
	UserFixRights = "fix_rights" // пользователь был, права не совпадали — дело «добавить права»
)

// Request — запись о заявке.
type Request struct {
	DealID int64
	Mode   string // shadow | live — в каком режиме обрабатывалась
	Status Status
	// ResumeStatus — для failed: с какого шага продолжить при повторе.
	ResumeStatus Status
	Verdict      string   // PASS | REVIEW | ""
	Reasons      []string // коды причин
	HouseID      string   // id дома из houses.yaml
	UserResult   string   // existing | requested (раньше: created | password_reset | shadow)
	// Form — id формы заявки (service.forms); "" — до шага 7.5 (только IPEYE).
	Form string
	// Route — кто разбирает REVIEW: resident | staff ("" — не REVIEW или ещё не решено).
	Route string
	// Attempt — номер попытки: после письма жильцу сделку вернули — попытка +1.
	Attempt int
	// ResidentSig, ResidentEmailedAt — набор причин последнего письма жильцу и когда
	// оно ушло: то же письмо — не чаще service.resident_email_interval.
	ResidentSig       string
	ResidentEmailedAt time.Time
	Attempts          int // неудачных попыток текущего шага
	// NextAttemptAt — когда повторить; нулевое у failed — повтор только вручную.
	NextAttemptAt time.Time
	LastError     string // текст ошибки (без ПДн: ошибки клиентов уже очищены)
	CheckMS       int64  // длительность проверки документов
	// RequestRef — запрос на создание псевдопользователя (например «todo:123»).
	RequestRef string
	// WaitingSince — с какого момента ждём псевдопользователя (или исправления прав).
	WaitingSince time.Time
	// RemindedAt, Reminders — последнее напоминание ответственному и их число.
	RemindedAt time.Time
	Reminders  int
	// AccessNote — последнее расхождение прав (только количества камер), о
	// котором уже написан комментарий: по нему не пишем одно и то же повторно.
	AccessNote string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	CheckedAt  time.Time
	DoneAt     time.Time
}

// ActionState — состояние действия в журнале.
type ActionState string

const (
	ActionStarted ActionState = "started" // вызов начат, результат неизвестен
	ActionDone    ActionState = "done"    // вызов завершился успешно
)

// Action — запись журнала действий: фиксируется до вызова (started) и после (done).
type Action struct {
	DealID     int64
	Step       Status
	State      ActionState
	Result     string
	Mode       string
	StartedAt  time.Time
	FinishedAt time.Time
}

// Store — хранилище. Безопасно для использования из нескольких горутин.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS requests (
	deal_id         INTEGER PRIMARY KEY,
	mode            TEXT    NOT NULL,
	status          TEXT    NOT NULL,
	resume_status   TEXT    NOT NULL DEFAULT '',
	verdict         TEXT    NOT NULL DEFAULT '',
	reasons         TEXT    NOT NULL DEFAULT '',
	house_id        TEXT    NOT NULL DEFAULT '',
	user_result     TEXT    NOT NULL DEFAULT '',
	attempts        INTEGER NOT NULL DEFAULT 0,
	next_attempt_at INTEGER NOT NULL DEFAULT 0,
	last_error      TEXT    NOT NULL DEFAULT '',
	check_ms        INTEGER NOT NULL DEFAULT 0,
	created_at      INTEGER NOT NULL,
	updated_at      INTEGER NOT NULL,
	checked_at      INTEGER NOT NULL DEFAULT 0,
	done_at         INTEGER NOT NULL DEFAULT 0,
	request_ref     TEXT    NOT NULL DEFAULT '',
	waiting_since   INTEGER NOT NULL DEFAULT 0,
	reminded_at     INTEGER NOT NULL DEFAULT 0,
	reminders       INTEGER NOT NULL DEFAULT 0,
	access_note     TEXT    NOT NULL DEFAULT '',
	form            TEXT    NOT NULL DEFAULT '',
	route           TEXT    NOT NULL DEFAULT '',
	attempt         INTEGER NOT NULL DEFAULT 1,
	resident_sig    TEXT    NOT NULL DEFAULT '',
	resident_emailed_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS requests_status ON requests(status);
CREATE TABLE IF NOT EXISTS actions (
	deal_id     INTEGER NOT NULL,
	step        TEXT    NOT NULL,
	state       TEXT    NOT NULL,
	result      TEXT    NOT NULL DEFAULT '',
	mode        TEXT    NOT NULL,
	started_at  INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (deal_id, step)
);
CREATE TABLE IF NOT EXISTS test_objects (
	kind       TEXT    NOT NULL,
	id         INTEGER NOT NULL,
	label      TEXT    NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, id)
);
`

// Open открывает (и при необходимости создаёт) базу.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// busy_timeout — на случай, если report читает базу работающего сервиса.
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite — один писатель; так проще и без SQLITE_BUSY
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	return &Store{db: db, now: time.Now}, nil
}

// addedColumns — колонки, добавленные после первой версии схемы (шаг 6):
// в старой базе их добавляет migrate.
var addedColumns = []struct{ name, def string }{
	{"request_ref", "TEXT NOT NULL DEFAULT ''"},
	{"waiting_since", "INTEGER NOT NULL DEFAULT 0"},
	{"reminded_at", "INTEGER NOT NULL DEFAULT 0"},
	{"reminders", "INTEGER NOT NULL DEFAULT 0"},
	{"access_note", "TEXT NOT NULL DEFAULT ''"},
	// шаг 7.5
	{"form", "TEXT NOT NULL DEFAULT ''"},
	{"route", "TEXT NOT NULL DEFAULT ''"},
	{"attempt", "INTEGER NOT NULL DEFAULT 1"},
	{"resident_sig", "TEXT NOT NULL DEFAULT ''"},
	{"resident_emailed_at", "INTEGER NOT NULL DEFAULT 0"},
}

func migrate(db *sql.DB) error {
	rows, err := db.Query("SELECT name FROM pragma_table_info('requests')")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		have[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range addedColumns {
		if !have[c.name] {
			if _, err := db.Exec("ALTER TABLE requests ADD COLUMN " + c.name + " " + c.def); err != nil {
				return err
			}
		}
	}
	return nil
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

func scanRequest(row scanner) (Request, error) {
	var r Request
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
func (s *Store) Get(ctx context.Context, dealID int64) (Request, bool, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, "SELECT "+requestCols+" FROM requests WHERE deal_id = ?", dealID))
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	return r, err == nil, err
}

// Create добавляет заявку формы form в статусе new. Если запись уже есть — возвращает её.
func (s *Store) Create(ctx context.Context, dealID int64, mode, form string) (Request, error) {
	now := ms(s.now())
	_, err := s.db.ExecContext(ctx, `INSERT INTO requests (deal_id, mode, status, form, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(deal_id) DO NOTHING`, dealID, mode, StatusNew, form, now, now)
	if err != nil {
		return Request{}, err
	}
	r, _, err := s.Get(ctx, dealID)
	return r, err
}

// Reset начинает обработку заново в другом режиме: журнал действий
// удаляется, заявка возвращается в new.
func (s *Store) Reset(ctx context.Context, dealID int64, mode, form string) (Request, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM actions WHERE deal_id = ?", dealID); err != nil {
		return Request{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE deal_id = ?", dealID); err != nil {
		return Request{}, err
	}
	if err := tx.Commit(); err != nil {
		return Request{}, err
	}
	return s.Create(ctx, dealID, mode, form)
}

// NewAttempt начинает новую попытку обработки (сделку вернули на исходную стадию
// после письма жильцу): записи журнала прошлой попытки переименовываются в
// «<шаг>@<номер попытки>» (история остаётся), заявка возвращается в new с
// attempt+1, в журнал пишется reopened. Форма, режим и данные последнего письма
// жильцу (для ограничения частоты) сохраняются.
func (s *Store) NewAttempt(ctx context.Context, dealID int64) (Request, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, err
	}
	defer tx.Rollback()
	var attempt int
	var mode string
	if err := tx.QueryRowContext(ctx, "SELECT attempt, mode FROM requests WHERE deal_id = ?", dealID).Scan(&attempt, &mode); err != nil {
		return Request{}, fmt.Errorf("заявка %d: %w", dealID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE actions SET step = step || ? WHERE deal_id = ? AND instr(step, '@') = 0`,
		fmt.Sprintf("@%d", attempt), dealID); err != nil {
		return Request{}, err
	}
	now := ms(s.now())
	if _, err := tx.ExecContext(ctx, `UPDATE requests SET status = ?, resume_status = '', verdict = '', reasons = '',
		house_id = '', user_result = '', attempts = 0, next_attempt_at = 0, last_error = '', check_ms = 0, checked_at = 0,
		done_at = 0, request_ref = '', waiting_since = 0, reminded_at = 0, reminders = 0, access_note = '', route = '',
		attempt = attempt + 1, updated_at = ? WHERE deal_id = ?`, StatusNew, now, dealID); err != nil {
		return Request{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO actions (deal_id, step, state, result, mode, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, dealID, StepReopened, ActionDone, fmt.Sprintf("attempt:%d", attempt+1), mode, now, now); err != nil {
		return Request{}, err
	}
	if err := tx.Commit(); err != nil {
		return Request{}, err
	}
	r, _, err := s.Get(ctx, dealID)
	return r, err
}

// Save сохраняет заявку целиком (UpdatedAt — текущее время).
func (s *Store) Save(ctx context.Context, r *Request) error {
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
func (s *Store) Unfinished(ctx context.Context, mode string) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+requestCols+` FROM requests
		WHERE mode = ? AND status NOT IN (?, ?) AND NOT (status = ? AND next_attempt_at = 0) ORDER BY deal_id`,
		mode, StatusDone, StatusWaitingDocuments, StatusFailed)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// All — все заявки (для отчётов; ПДн в базе нет).
func (s *Store) All(ctx context.Context) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+requestCols+" FROM requests ORDER BY deal_id")
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func collect(rows *sql.Rows) ([]Request, error) {
	defer rows.Close()
	var out []Request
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
func (s *Store) GetAction(ctx context.Context, dealID int64, step Status) (Action, bool, error) {
	a := Action{DealID: dealID, Step: step}
	var started, finished int64
	err := s.db.QueryRowContext(ctx, `SELECT state, result, mode, started_at, finished_at FROM actions
		WHERE deal_id = ? AND step = ?`, dealID, step).Scan(&a.State, &a.Result, &a.Mode, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return Action{}, false, nil
	}
	if err != nil {
		return Action{}, false, err
	}
	a.StartedAt, a.FinishedAt = fromMS(started), fromMS(finished)
	return a, true, nil
}

// Actions — журнал действий заявки в порядке начала.
func (s *Store) Actions(ctx context.Context, dealID int64) ([]Action, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT step, state, result, mode, started_at, finished_at FROM actions
		WHERE deal_id = ? ORDER BY started_at, rowid`, dealID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		a := Action{DealID: dealID}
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
func (s *Store) StartAction(ctx context.Context, dealID int64, step Status, mode string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO actions (deal_id, step, state, mode, started_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(deal_id, step) DO UPDATE SET state = excluded.state, result = '', mode = excluded.mode,
		started_at = excluded.started_at, finished_at = 0`, dealID, step, ActionStarted, mode, ms(s.now()))
	return err
}

// FinishAction фиксирует успешное завершение действия.
func (s *Store) FinishAction(ctx context.Context, dealID int64, step Status, result string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE actions SET state = ?, result = ?, finished_at = ? WHERE deal_id = ? AND step = ?`,
		ActionDone, result, ms(s.now()), dealID, step)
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
func (s *Store) DeleteAction(ctx context.Context, dealID int64, step Status) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM actions WHERE deal_id = ? AND step = ?", dealID, step)
	return err
}

// Stats — агрегаты для /metrics и report. Без ПДн.
type Stats struct {
	Total        int
	ByMode       map[string]int
	ByStatus     map[Status]int
	ByVerdict    map[string]int
	ByReason     map[string]int
	ByUserResult map[string]int
	GaveUp       int // failed без следующей попытки
	Checked      int
	AvgCheck     time.Duration // среднее время проверки документов
	Done         int
	AvgTotal     time.Duration // среднее время от обнаружения до done
	ActionsDone  map[Status]int
}

// Stats считает агрегаты по всей базе.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{ByMode: map[string]int{}, ByStatus: map[Status]int{}, ByVerdict: map[string]int{},
		ByReason: map[string]int{}, ByUserResult: map[string]int{}, ActionsDone: map[Status]int{}}
	rows, err := s.db.QueryContext(ctx, `SELECT mode, status, verdict, reasons, user_result, next_attempt_at,
		check_ms, checked_at, created_at, done_at FROM requests`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	var checkSum, totalSum int64
	for rows.Next() {
		var mode, verdict, reasons, userResult string
		var status Status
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
		if status == StatusFailed && next == 0 {
			st.GaveUp++
		}
		if checked != 0 {
			st.Checked++
			checkSum += checkMS
		}
		if status == StatusDone && done != 0 {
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
	arows, err := s.db.QueryContext(ctx, "SELECT step, count(*) FROM actions WHERE state = ? GROUP BY step", ActionDone)
	if err != nil {
		return st, err
	}
	defer arows.Close()
	for arows.Next() {
		var step Status
		var n int
		if err := arows.Scan(&step, &n); err != nil {
			return st, err
		}
		st.ActionsDone[step] = n
	}
	return st, arows.Err()
}
