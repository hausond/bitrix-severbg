-- 0005_intercom_devices.sql — панели домофонов, добавленные через панель управления.
-- Базовый список читается из INTERCOM_DEVICES (окружение); эта таблица — добавленные/изменённые
-- через UI записи (объект, подъезд, IP/хост, логин, пароль). Пароль — секрет: не логируется.
CREATE TABLE IF NOT EXISTS intercom_devices (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    site           TEXT NOT NULL,
    entrance       TEXT NOT NULL DEFAULT '',
    host           TEXT NOT NULL UNIQUE,
    user           TEXT NOT NULL DEFAULT 'admin',
    password       TEXT NOT NULL DEFAULT '',
    ktotam_idi     TEXT NOT NULL DEFAULT '',   -- внутренний id КТО-ТАМ (attr.idi), если известен
    kind           TEXT NOT NULL DEFAULT 'beward',  -- beward | basip
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_intercom_devices_site ON intercom_devices(site);
