-- Шаг 10.15: автоопрос машин по расписанию.
--
-- poll_state — итог последней попытки опроса по виду (status, ports, software, firewall): когда (удачной или нет),
-- сколько попыток подряд не достучались (ssh_unreachable, command_timeout; от этого растёт пауза), код причины.
-- Попытка записывается и для ручных опросов: автоопрос не лезет на машину, которую только что опрашивали.
-- Отдельная таблица, а не столбцы meta-таблиц: у состояния машины meta-таблицы нет, а у снимков meta появляется
-- только после первого опроса и хранит collected_at удачного снимка (время попытки — другое понятие).
CREATE TABLE poll_state (
    machine_id   TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    kind         TEXT    NOT NULL CHECK (kind IN ('status', 'ports', 'software', 'firewall')),
    attempted_at TEXT    NOT NULL,
    failures     INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    error_code   TEXT,
    PRIMARY KEY (machine_id, kind)
);

-- Пауза автоопроса машины: после отказа во входе (неверный пароль, чужой ключ хоста) автоопрос машину больше не
-- опрашивает — повторные неверные пароли могут заблокировать учётную запись на самой машине. Строка одна на машину.
-- Снимают паузу: ручной опрос, смена пароля машины, сброс отпечатка хоста, установка ключа.
CREATE TABLE poll_pause (
    machine_id TEXT PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    reason     TEXT NOT NULL CHECK (reason IN ('ssh_auth_failed', 'host_key_mismatch')),
    since      TEXT NOT NULL
);

-- Настройки сервиса, которые меняют во время работы (сейчас — рабочий выключатель автоопроса poll_enabled).
CREATE TABLE service_settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
