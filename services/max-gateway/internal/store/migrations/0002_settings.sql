-- 0002_settings.sql — настройки шлюза, правимые из панели (key/value).
CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
