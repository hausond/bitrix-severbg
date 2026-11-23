-- Шаг 10.22: обслуживание роутеров MikroTik — бинарные бэкапы, перезагрузка, обновление RouterOS и прошивки.

-- Права обслуживания у пользователя pcadmin на роутере включены (группа получила reboot, test, ftp сверх ssh,read,write).
-- Отдельная таблица, а не столбец router_access: строка есть только у роутеров, где действие «включить обслуживание» выполнено.
CREATE TABLE router_maint_access (
    router_id  TEXT PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    enabled    INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    changed_at TEXT NOT NULL
) WITHOUT ROWID;

-- Бинарные бэкапы. content_enc — base64 содержимого, зашифрованный secretbox («v1:…», как конфигурации): бэкап содержит
-- пароли, ключи и PSK роутера, открытого текста в базе нет. reason: manual | scheduled | pre-update.
CREATE TABLE router_backups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    router_id   TEXT    NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    taken_at    TEXT    NOT NULL,
    reason      TEXT    NOT NULL CHECK (reason IN ('manual', 'scheduled', 'pre-update')),
    size        INTEGER NOT NULL,
    sha256      TEXT    NOT NULL,
    content_enc TEXT    NOT NULL
);
CREATE INDEX router_backups_router ON router_backups (router_id, taken_at DESC);

-- Попытки планового бэкапа: следующая попытка не раньше интервала (или часа после неудачи).
CREATE TABLE router_backup_state (
    router_id       TEXT PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    last_attempt_at TEXT NOT NULL,
    last_error_code TEXT
) WITHOUT ROWID;

-- Тяжёлые операции (перезагрузка, обновление RouterOS, прошивка). Живёт в базе, чтобы после перезапуска сервиса
-- незавершённая операция была видна и помечена interrupted. Адресов, названий и значений команд здесь нет.
CREATE TABLE router_maintenance (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    router_id        TEXT    NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    kind             TEXT    NOT NULL CHECK (kind IN ('reboot', 'update', 'firmware')),
    state            TEXT    NOT NULL CHECK (state IN ('running', 'returned', 'updated', 'not_returned',
                                                       'version_mismatch', 'failed', 'interrupted')),
    started_at       TEXT    NOT NULL,
    finished_at      TEXT,
    version_before   TEXT,
    version_after    TEXT,
    target_version   TEXT,
    uptime_before    INTEGER,
    downtime_seconds INTEGER,
    code             TEXT,
    actor            TEXT
);
CREATE INDEX router_maintenance_router ON router_maintenance (router_id, id DESC);
CREATE INDEX router_maintenance_running ON router_maintenance (state) WHERE state = 'running';

-- «Разрешённая версия» RouterOS по линейкам: обновить роутер можно только до неё.
CREATE TABLE router_approved_versions (
    major       INTEGER PRIMARY KEY CHECK (major IN (6, 7)),
    version     TEXT NOT NULL,
    approved_at TEXT NOT NULL,
    approved_by TEXT NOT NULL
) WITHOUT ROWID;

-- Результат последней проверки обновлений роутера и связанные сведения (прошивка, архитектура, свободное место).
CREATE TABLE router_updates (
    router_id         TEXT PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    checked_at        TEXT NOT NULL,
    channel           TEXT,
    installed_version TEXT,
    latest_version    TEXT,
    status_text       TEXT,
    error_code        TEXT,
    firmware_current  TEXT,
    firmware_upgrade  TEXT,
    architecture      TEXT,
    free_space        INTEGER
) WITHOUT ROWID;
