-- Этап а: SSH-подключение к машинам.
-- ssh_host_key_sha256 — отпечаток ключа хоста, запомненный при первом подключении (TOFU);
-- NULL — ещё не запомнен. ssh_key_installed — служебный ключ сервиса установлен на
-- машине и проверен входом по ключу.
ALTER TABLE machines ADD COLUMN ssh_host_key_sha256 TEXT;
ALTER TABLE machines ADD COLUMN ssh_key_installed INTEGER NOT NULL DEFAULT 0 CHECK (ssh_key_installed IN (0, 1));

-- Последний снимок состояния машины. online = 1 — подключились и скрипт вернул JSON;
-- 0 — нет (причина в error_code). data — характеристики с последнего удачного опроса
-- (JSON схемы SystemInfo), при неудачном опросе остаются прежними. Снимок удаляется
-- вместе с машиной. Секретов в нём нет.
CREATE TABLE machine_status (
    machine_id   TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    collected_at TEXT    NOT NULL,
    online       INTEGER NOT NULL CHECK (online IN (0, 1)),
    data         TEXT,
    error_code   TEXT
);
