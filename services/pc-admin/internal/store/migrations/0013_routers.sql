-- Шаг 10.18a: реестр роутеров MikroTik. Отдельная сущность — с таблицей машин (machines) не связана и её не меняет.
--
-- password_enc — шифрованный пароль роутера, тем же механизмом, что пароль машины (шаг 10.12a, AES-256-GCM,
-- ключ PC_ADMIN_SECRET_KEY): значение «v1:» + base64(nonce || шифртекст). Версия формата — префикс «v1:», nonce
-- лежит внутри значения (отдельных столбцов для них нет). NULL — пароль не задан (состояние no_password). Пароль не
-- возвращается API, не попадает в логи, аудит, метрики и ответы об ошибках.
--
-- state: unchecked | ok | unreachable | paused | no_password.
-- paused_reason (только при state = paused): auth_failed — первая же ошибка входа ставит роутер на паузу без
-- повторов (типовая настройка MikroTik блокирует адрес-источник после нескольких неверных входов SSH);
-- host_key_mismatch — отпечаток ключа хоста не совпал с запомненным. Паузу снимают смена учётных данных
-- (auth_failed) и принятие нового отпечатка / смена адреса (host_key_mismatch).
-- host_key_fingerprint — запомненный отпечаток (TOFU, первый удачный вход); host_key_pending — предъявленный при
-- несовпадении, ждёт принятия администратором.
-- last_error_detail — безопасное объяснение ошибки рукопожатия (перечень алгоритмов, без адресов); только для handshake.
-- legacy_ssh — разрешены устаревшие алгоритмы SSH (старые версии RouterOS).
CREATE TABLE routers (
    id                     TEXT    PRIMARY KEY,
    name                   TEXT    NOT NULL,
    host                   TEXT    NOT NULL,
    port                   INTEGER NOT NULL DEFAULT 22 CHECK (port BETWEEN 1 AND 65535),
    username               TEXT    NOT NULL,
    password_enc           TEXT,
    credentials_updated_at TEXT,
    host_key_fingerprint   TEXT,
    host_key_pending       TEXT,
    legacy_ssh             INTEGER NOT NULL DEFAULT 0 CHECK (legacy_ssh IN (0, 1)),
    state                  TEXT    NOT NULL DEFAULT 'unchecked'
        CHECK (state IN ('unchecked', 'ok', 'unreachable', 'paused', 'no_password')),
    paused_reason          TEXT
        CHECK (paused_reason IS NULL OR paused_reason IN ('auth_failed', 'host_key_mismatch')),
    last_attempt_at        TEXT,
    last_ok_at             TEXT,
    last_error_code        TEXT
        CHECK (last_error_code IS NULL OR last_error_code IN
            ('timeout', 'refused', 'handshake', 'auth_failed', 'host_key_mismatch', 'command_failed', 'output_too_large', 'secrets_unavailable')),
    last_error_detail      TEXT,
    identity               TEXT,
    board_name             TEXT,
    model                  TEXT,
    ros_version            TEXT,
    uptime_seconds         INTEGER CHECK (uptime_seconds IS NULL OR uptime_seconds >= 0),
    created_at             TEXT    NOT NULL,
    updated_at             TEXT    NOT NULL,
    UNIQUE (host, port),
    CHECK ((state = 'paused') = (paused_reason IS NOT NULL))
);

CREATE INDEX routers_state ON routers (state, id);
