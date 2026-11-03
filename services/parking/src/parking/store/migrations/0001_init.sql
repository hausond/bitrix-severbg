-- База сервиса parking (10.7b). Таблицы и столбцы — те же, что у парковочной части прежней общей базы
-- панели (dashboard.db), чтобы перенос данных шёл без преобразований (tools/import_dashboard_db.py).
-- Время — unix-время в секундах (INTEGER), как раньше.

-- история проверок камер (пинг + HTTP API)
CREATE TABLE IF NOT EXISTS camera_check (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    camera_id    TEXT    NOT NULL,
    host         TEXT    NOT NULL,
    ts           INTEGER NOT NULL,
    ping_ok      INTEGER NOT NULL,
    ping_ms      REAL,
    http_ok      INTEGER NOT NULL,
    site_version TEXT,
    plates_count INTEGER,
    error        TEXT
);
CREATE INDEX IF NOT EXISTS camera_check_ci_ts ON camera_check(camera_id, ts);

-- последний снимок списка номеров камеры
CREATE TABLE IF NOT EXISTS plate_snapshot (
    camera_id   TEXT NOT NULL,
    ts          INTEGER NOT NULL,
    plates_json TEXT NOT NULL,
    PRIMARY KEY (camera_id)
);

-- детали номеров камеры (Id, Owner, Phone, цвет)
CREATE TABLE IF NOT EXISTS plate_details_cache (
    camera_id    TEXT NOT NULL,
    ts           INTEGER NOT NULL,
    details_json TEXT NOT NULL,
    PRIMARY KEY (camera_id)
);

-- журнал операций с номерами (по заявкам и ручных)
CREATE TABLE IF NOT EXISTS request_log (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    ts        INTEGER NOT NULL,
    deal_id   INTEGER,
    camera_id TEXT,
    park      TEXT,
    op        TEXT,               -- add | remove | change
    plate     TEXT,
    new_plate TEXT,
    place     TEXT,
    result    TEXT,               -- ok | error | review | skip
    message   TEXT,
    mode      TEXT,               -- shadow | live | manual
    source    TEXT                -- auto | manual
);
CREATE INDEX IF NOT EXISTS request_log_ts ON request_log(ts DESC);

-- прочитанные заявки воронки 1 (порядок столбцов — как в прежней базе)
CREATE TABLE IF NOT EXISTS deals (
    deal_id     INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,   -- когда прочитана
    stage_id    TEXT,
    category_id INTEGER,
    op          TEXT,               -- add | remove | change | unknown
    plate       TEXT,
    new_plate   TEXT,
    place       TEXT,
    park        TEXT,
    camera_id   TEXT,
    plates_n    INTEGER DEFAULT 0,
    removed_n   INTEGER DEFAULT 0,
    title       TEXT,
    status      TEXT,               -- new | processing | done | error | review
    note        TEXT,
    queued      INTEGER DEFAULT 0,  -- 1 = стоит в очереди C1:NEW
    moved_won   INTEGER DEFAULT 0,  -- 1 = сервис перевёл в C1:WON (защита от повторного письма)
    fio         TEXT,
    phone       TEXT,
    won_attempt INTEGER DEFAULT 1   -- попытка перевода в C1:WON для ключа идемпотентности шлюза
);

-- настройки сервиса (режим и интервал автодобавления, расписание бэкапов, кэш статистики продаж)
CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- кэш контактов Битрикс24 (ФИО и телефон) — чтобы не читать контакт на каждый цикл
CREATE TABLE IF NOT EXISTS contact_cache (
    contact_id INTEGER PRIMARY KEY,
    ts         INTEGER NOT NULL,
    fio        TEXT,
    phone      TEXT
);

-- журнал сервиса для операторов (виден в панели)
CREATE TABLE IF NOT EXISTS app_log (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    ts      INTEGER NOT NULL,
    level   TEXT NOT NULL,   -- info | warn | error
    source  TEXT,            -- sync | b24 | monitor | backup | diag | sales | manual
    message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS app_log_ts ON app_log(ts DESC);

-- ключи идемпотентности изменяющих запросов API (стандарт §6.5): хранятся не меньше 24 ч
CREATE TABLE IF NOT EXISTS idempotency_keys (
    caller       TEXT    NOT NULL,
    key          TEXT    NOT NULL,
    request_hash TEXT    NOT NULL,
    status_code  INTEGER,            -- NULL — запрос ещё выполняется
    response     TEXT,
    created_at   TEXT    NOT NULL,   -- RFC 3339 UTC
    PRIMARY KEY (caller, key)
);
CREATE INDEX IF NOT EXISTS idempotency_keys_created ON idempotency_keys(created_at);
