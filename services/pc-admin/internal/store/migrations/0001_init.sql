-- Реестр машин. IP уникален. Состояние (is_online, last_seen_at) заполнит этап а;
-- пока оно NULL — «не опрашивалась».
CREATE TABLE machines (
    id           TEXT    PRIMARY KEY,
    name         TEXT    NOT NULL,
    ip           TEXT    NOT NULL UNIQUE,
    group_name   TEXT,
    assignee     TEXT,
    is_read_only INTEGER NOT NULL DEFAULT 0 CHECK (is_read_only IN (0, 1)),
    is_online    INTEGER CHECK (is_online IN (0, 1)),
    last_seen_at TEXT,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
);

CREATE INDEX machines_group_name ON machines (group_name);

-- Журнал аудита: кто, на какой машине, какое действие и с каким результатом.
-- Связи с machines нет намеренно: записи переживают удаление машины.
-- Секретов, содержимого файлов и значений полей (ФИО) в журнале нет.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    at         TEXT    NOT NULL,
    actor      TEXT    NOT NULL,
    caller     TEXT    NOT NULL,
    action     TEXT    NOT NULL,
    machine_id TEXT,
    result     TEXT    NOT NULL CHECK (result IN ('ok', 'denied', 'error')),
    detail     TEXT,
    request_id TEXT    NOT NULL
);

CREATE INDEX audit_log_machine_id ON audit_log (machine_id, id);
CREATE INDEX audit_log_actor ON audit_log (actor, id);

-- Ключи идемпотентности изменений (стандарт §6.5): хранятся не меньше 24 ч.
-- Тело запроса не хранится — только отпечаток.
CREATE TABLE idempotency_keys (
    caller          TEXT    NOT NULL,
    idem_key        TEXT    NOT NULL,
    request_hash    TEXT    NOT NULL,
    status          TEXT    NOT NULL CHECK (status IN ('in_progress', 'done')),
    response_status INTEGER NOT NULL DEFAULT 0,
    response_body   BLOB,
    created_at      TEXT    NOT NULL,
    updated_at      TEXT    NOT NULL,
    expires_at      TEXT    NOT NULL,
    PRIMARY KEY (caller, idem_key)
);

CREATE INDEX idempotency_keys_expires_at ON idempotency_keys (expires_at);
