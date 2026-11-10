-- Шаг 10.17a: базы 1С, найденные на машинах (только чтение с машин), и каталог баз.
-- machine_onec_bases — последний сохранённый снимок баз машины. Дубли схлопнуты по (base_key, source); profiles —
-- в скольких профилях пользователей запись найдена. Имён профилей Windows, логинов, паролей и путей профилей в
-- таблице нет. Снимок заменяется целиком в одной транзакции только после удачного сбора. Удаляется вместе с машиной.
CREATE TABLE machine_onec_bases (
    machine_id    TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    base_key      TEXT    NOT NULL,
    source        TEXT    NOT NULL CHECK (source IN ('common', 'user')),
    name          TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('server', 'file', 'web', 'other')),
    srvr          TEXT    NOT NULL,
    ref           TEXT    NOT NULL,
    file_path     TEXT    NOT NULL,
    ws_url        TEXT    NOT NULL,
    folder        TEXT    NOT NULL,
    guid          TEXT    NOT NULL,
    order_in_list INTEGER NOT NULL,
    app           TEXT    NOT NULL,
    version_hint  TEXT    NOT NULL,
    profiles      INTEGER NOT NULL CHECK (profiles >= 1),
    PRIMARY KEY (machine_id, base_key, source)
);

CREATE INDEX machine_onec_bases_by_key ON machine_onec_bases (base_key);

-- Состояние снимка машины. collected_at — когда собран сохранённый снимок (NULL — удачных сборов не было);
-- attempted_at — когда сбор запускали в последний раз;
-- error_code — причина неудачи последнего сбора (NULL — удался или сборов не было), при неудаче остальное не меняется.
CREATE TABLE machine_onec_bases_meta (
    machine_id               TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    collected_at             TEXT,
    attempted_at             TEXT    NOT NULL,
    count                    INTEGER NOT NULL DEFAULT 0 CHECK (count >= 0),
    user_profiles_with_list  INTEGER NOT NULL DEFAULT 0 CHECK (user_profiles_with_list >= 0),
    common_lists_found       INTEGER NOT NULL DEFAULT 0 CHECK (common_lists_found >= 0),
    unsupported_common_paths INTEGER NOT NULL DEFAULT 0 CHECK (unsupported_common_paths >= 0),
    dropped_sensitive_keys   INTEGER NOT NULL DEFAULT 0 CHECK (dropped_sensitive_keys >= 0),
    truncated                INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    error_code               TEXT
);

-- Каталог баз (утверждённый список, до 50 записей). Ключи уникальности считает сервис (регистр кириллицы SQLite
-- не сворачивает): base_key — «server|<srvr>|<ref>» в нижнем регистре, name_key — название в нижнем регистре.
CREATE TABLE onec_base_catalog (
    id            TEXT    PRIMARY KEY,
    name          TEXT    NOT NULL,
    name_key      TEXT    NOT NULL UNIQUE,
    kind          TEXT    NOT NULL DEFAULT 'server' CHECK (kind = 'server'),
    srvr          TEXT    NOT NULL,
    ref           TEXT    NOT NULL,
    base_key      TEXT    NOT NULL UNIQUE,
    folder        TEXT    NOT NULL,
    order_in_list INTEGER NOT NULL,
    guid          TEXT    NOT NULL,
    enabled       INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    created_at    TEXT    NOT NULL,
    updated_at    TEXT    NOT NULL,
    created_by    TEXT    NOT NULL
);
