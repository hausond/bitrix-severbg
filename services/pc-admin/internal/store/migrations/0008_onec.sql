-- Контроль версий платформы 1С (шаг 10.16a): эталон с SMB-обменки. Только чтение обменки.
-- onec_reference — одна текущая запись (id = 1). Пока ни одна проверка не удалась, version пуст (NULL), а
-- error_code говорит, почему. Прежний эталон при ошибке остаётся, stale = 1.
CREATE TABLE onec_reference (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    version          TEXT,
    source_rel_path  TEXT,
    source_kind      TEXT CHECK (source_kind IN ('dir', 'file')),
    size             INTEGER,
    mtime            TEXT,
    detected_at      TEXT,
    previous_version TEXT,
    checked_at       TEXT NOT NULL,
    error_code       TEXT,
    stale            INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0, 1)),
    -- Усечённая подпись настроек учётной записи на момент отказа входа (smb_auth_failed); без неё нельзя понять,
    -- что после перезапуска настройки сменились и автопроверки можно возобновить.
    auth_fingerprint TEXT
);

-- История версий: когда каждая впервые замечена на обменке.
CREATE TABLE onec_reference_history (
    version       TEXT PRIMARY KEY,
    first_seen_at TEXT NOT NULL
);

-- Соль подписи настроек учётной записи (создаётся один раз, лежит рядом с подписью).
CREATE TABLE onec_secret_salt (
    id   INTEGER PRIMARY KEY CHECK (id = 1),
    salt BLOB NOT NULL
);
