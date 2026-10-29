-- Ключи идемпотентности изменений IPEYE (стандарт §6.5): хранятся не меньше 24 ч.
-- Тело запроса не хранится (логин и пароль жильца) — только HMAC-отпечаток с секретом
-- из fingerprint_secrets; ответ содержит только id псевдопользователя и коды.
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

-- Секрет HMAC-отпечатков запросов: создаётся при первом запуске, одна строка.
-- Без него по отпечатку тела нельзя подобрать пароль жильца.
CREATE TABLE fingerprint_secrets (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    secret     BLOB    NOT NULL,
    created_at TEXT    NOT NULL
);
