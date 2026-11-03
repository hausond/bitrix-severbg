-- База панели (10.7b): вход, аудит, журнал действий операторов, домофония. Таблицы и столбцы — те же,
-- что у панельной части прежней общей базы (dashboard.db), чтобы перенос шёл без преобразований
-- (tools/import_dashboard_db.py). Время — unix-время в секундах (INTEGER), как раньше.

-- сессии пользователей панели
CREATE TABLE IF NOT EXISTS sessions (
    session_id  TEXT PRIMARY KEY,
    user_login  TEXT NOT NULL,
    role        TEXT NOT NULL,      -- admin | operator
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    ip_address  TEXT
);
CREATE INDEX IF NOT EXISTS sessions_exp ON sessions(expires_at);

-- журнал действий операторов и безопасности
CREATE TABLE IF NOT EXISTS audit_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    user_login  TEXT NOT NULL,
    role        TEXT NOT NULL,      -- admin | operator | service
    ip_address  TEXT NOT NULL,
    action      TEXT NOT NULL,      -- login_success | logout | manual_open | plate_add | ...
    resource_id TEXT,
    details     TEXT,
    request_id  TEXT
);
CREATE INDEX IF NOT EXISTS audit_log_ts ON audit_log(ts DESC);

-- журнал панели (действия в интерфейсе, вход, домофония) — показывается вместе с журналом парковок
CREATE TABLE IF NOT EXISTS app_log (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    ts      INTEGER NOT NULL,
    level   TEXT NOT NULL,   -- info | warn | error
    source  TEXT,            -- ui | auth | api | app | intercom
    message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS app_log_ts ON app_log(ts DESC);

-- настройки панели и домофонии (ic_*, intercom_*, причина остановки автодобавления лиц)
CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- кэш контактов Битрикс24 для домофонии (ФИО и телефон)
CREATE TABLE IF NOT EXISTS contact_cache (
    contact_id INTEGER PRIMARY KEY,
    ts         INTEGER NOT NULL,
    fio        TEXT,
    phone      TEXT
);

-- заявки домофонии (воронки 3 и 7): автодобавление лиц
CREATE TABLE IF NOT EXISTS ic_deals (
    deal_id     INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,
    stage_id    TEXT,
    category_id INTEGER,
    fio         TEXT,
    phone       TEXT,
    city        TEXT,
    street      TEXT,
    house       TEXT,
    entrance    TEXT,
    flat        TEXT,
    address     TEXT,
    panel_id    TEXT,
    panel_name  TEXT,
    has_photo   INTEGER DEFAULT 0,
    status      TEXT,
    queued      INTEGER DEFAULT 0,
    moved_won   INTEGER DEFAULT 0,
    face_added  INTEGER DEFAULT 0,
    kgt_code    TEXT,
    title       TEXT,
    note        TEXT
);
CREATE INDEX IF NOT EXISTS ic_deals_ts ON ic_deals(ts DESC);
