-- Ключи идемпотентности записей (стандарт §6.5): хранятся не меньше 24 ч.
-- Тело запроса не хранится (ПДн, пароль жильца) — только его хеш; ответ записей
-- содержит только идентификаторы и коды.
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

-- Реестр тестовых объектов: созданы через /v1/test/*; только их можно менять и
-- удалять через /v1/test/* и только в них разрешена запись в режиме test_objects.
CREATE TABLE test_objects (
    kind       TEXT    NOT NULL CHECK (kind IN ('contact', 'deal')),
    id         INTEGER NOT NULL,
    caller     TEXT    NOT NULL,
    created_at TEXT    NOT NULL,
    deleted_at TEXT,
    PRIMARY KEY (kind, id)
);
