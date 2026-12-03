-- 0004_device_kind.sql — обобщение состояния панели домофона до устройства.
-- Шлюз теперь наблюдает не только панели Beward, но и локальные (Redline,
-- сетевые за роутерами) и облачные (IPEYE) камеры. Таблица переименовывается в
-- device_state и получает вид устройства и его метку.
ALTER TABLE domophone_state RENAME TO device_state;
ALTER TABLE device_state ADD COLUMN kind    TEXT NOT NULL DEFAULT 'domophone'; -- domophone | camera | cloud_camera
ALTER TABLE device_state ADD COLUMN label   TEXT NOT NULL DEFAULT '';          -- человекочитаемое имя (камера/площадка)
ALTER TABLE device_state ADD COLUMN devcode TEXT NOT NULL DEFAULT '';          -- devcode облачной камеры IPEYE

-- Журнал оповещений: вид устройства (kind = down|up остаётся видом перехода).
ALTER TABLE alert_log ADD COLUMN device_kind TEXT NOT NULL DEFAULT 'domophone';
ALTER TABLE alert_log ADD COLUMN label       TEXT NOT NULL DEFAULT '';
