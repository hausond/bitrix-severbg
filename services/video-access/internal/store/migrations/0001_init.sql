-- Схема базы состояния video-access на шаге 10.5a — та же, что создавал код до миграций
-- (шаги 1–10.4): заявки, журнал действий, реестр тестовых объектов. Уже применённую
-- миграцию не менять — только новая (0002_….sql).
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
