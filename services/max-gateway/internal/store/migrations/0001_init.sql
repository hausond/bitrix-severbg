-- 0001_init.sql — состояние панелей домофонов и журнал оповещений.
-- Персональных данных нет: только адреса и подъезды панелей.
CREATE TABLE IF NOT EXISTS domophone_state (
    id             TEXT PRIMARY KEY,          -- стабильный идентификатор панели (host без точек)
    site           TEXT NOT NULL DEFAULT '',  -- объект (дом)
    entrance       TEXT NOT NULL DEFAULT '',  -- подъезд
    host           TEXT NOT NULL,             -- IP/хост панели
    state          TEXT NOT NULL DEFAULT 'unknown', -- unknown | up | down
    fail_count     INTEGER NOT NULL DEFAULT 0,
    ok_count       INTEGER NOT NULL DEFAULT 0,
    last_error     TEXT NOT NULL DEFAULT '',
    changed_at     TEXT NOT NULL DEFAULT '',  -- когда состояние установлено в последний раз
    last_ok_at     TEXT NOT NULL DEFAULT '',  -- последняя удачная проверка
    notified_at    TEXT NOT NULL DEFAULT '',  -- последнее оповещение о переходе
    updated_at     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS alert_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ts         TEXT NOT NULL,
    device_id  TEXT NOT NULL,
    site       TEXT NOT NULL DEFAULT '',
    entrance   TEXT NOT NULL DEFAULT '',
    host       TEXT NOT NULL DEFAULT '',
    kind       TEXT NOT NULL,               -- down | up
    sent       INTEGER NOT NULL DEFAULT 0   -- 1 — сообщение ушло в MAX
);
CREATE INDEX IF NOT EXISTS idx_alert_log_ts ON alert_log(ts DESC);

CREATE TABLE IF NOT EXISTS check_runs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    started_at  TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '',
    total       INTEGER NOT NULL DEFAULT 0,
    up          INTEGER NOT NULL DEFAULT 0,
    down        INTEGER NOT NULL DEFAULT 0,
    events      INTEGER NOT NULL DEFAULT 0,
    sent        INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT ''
);
