-- Сервисные коды панелей домофонов Beward (Настройки → Домофон → Сервисные коды, 10.12c).
--
-- Назначение: резервное хранение сервисных кодов (код + пароль по 7 служебным
-- операциям) для восстановления панели после сброса/замены («домофон умрёт»).
--
-- Значения (code/password) — СЕКРЕТ: показываются только администратору и
-- не попадают в логи/аудит.
--
-- Хранение — одна строка на панель, коды — JSON-объект по операциям, чтобы не
-- плодить 21 колонку:
--   {"RfidScan":{"active":"open","code":"...","password":"..."}, ...}
CREATE TABLE IF NOT EXISTS service_codes (
    panel_id   TEXT PRIMARY KEY,          -- id панели (iw-<host>-без-точек>)
    site       TEXT,                      -- объект (для отображения)
    entrance   TEXT,                      -- подъезд
    host       TEXT,                      -- IP панели
    codes_json TEXT NOT NULL,             -- JSON: коды по операциям (секрет)
    updated_at INTEGER NOT NULL,          -- unix-время последнего сбора/сохранения
    updated_by TEXT,                      -- логин, кто сохранил (для аудита)
    source     TEXT                       -- panel (прочитано с панели) | manual (правка вручную)
);
CREATE INDEX IF NOT EXISTS service_codes_site ON service_codes(site);
