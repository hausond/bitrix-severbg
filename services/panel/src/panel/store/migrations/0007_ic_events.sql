-- 0007_ic_events — события домофонии (логи панелей Beward), сведённые со всех панелей.
--
-- Источник: /log0.asp каждой панели (logs.py), разбор по категориям. Служебные
-- CGI-запросы панели скрываются, SIP-строки хранятся в отдельной категории «sip».
-- Уникальность — по (panel_id, ts, text), чтобы повторный автосбор не плодил дубли.
CREATE TABLE IF NOT EXISTS ic_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    panel_id   TEXT NOT NULL,            -- id панели (iw-<host>)
    site       TEXT,                     -- объект
    entrance   TEXT,                     -- подъезд
    host       TEXT,                     -- IP панели
    ts         TEXT NOT NULL,            -- время события из лога (YYYY-MM-DD HH:MM:SS)
    level      TEXT,                     -- INFO/WARN/ERROR из лога
    category   TEXT,                     -- door|call|error|sip|other
    text       TEXT NOT NULL,            -- текст события
    ack        INTEGER DEFAULT 0,        -- подтверждено оператором
    ack_by     TEXT,
    ack_at     TEXT,
    loaded_at  TEXT                      -- когда запись попала в БД
);
CREATE UNIQUE INDEX IF NOT EXISTS ic_events_uniq ON ic_events(panel_id, ts, text);
CREATE INDEX IF NOT EXISTS ic_events_ts ON ic_events(ts DESC);
CREATE INDEX IF NOT EXISTS ic_events_cat ON ic_events(category);
