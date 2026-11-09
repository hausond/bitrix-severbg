-- Обновление платформы 1С на машинах (шаг 10.16b).
--
-- onec_manifest_state — одна запись на версию: состояние манифеста целостности (pending — считается, ready — готов,
-- failed — не удалось, причина в error_code). onec_manifest — файлы дистрибутива с обменки: путь от каталога версии,
-- размер и sha256. Манифест считается один раз на версию (и заново, если каталог на обменке изменился). Путей на
-- обменке и учётных данных в таблицах нет.
CREATE TABLE onec_manifest_state (
    version      TEXT PRIMARY KEY,
    state        TEXT NOT NULL CHECK (state IN ('pending', 'ready', 'failed')),
    error_code   TEXT,
    files        INTEGER NOT NULL DEFAULT 0 CHECK (files >= 0),
    bytes        INTEGER NOT NULL DEFAULT 0 CHECK (bytes >= 0),
    built_at     TEXT,
    source_mtime TEXT
);

CREATE TABLE onec_manifest (
    version  TEXT    NOT NULL REFERENCES onec_manifest_state (version) ON DELETE CASCADE,
    rel_path TEXT    NOT NULL,
    size     INTEGER NOT NULL CHECK (size >= 0),
    sha256   TEXT    NOT NULL,
    PRIMARY KEY (version, rel_path)
);

-- Задачи обновления. remote_job_id — идентификатор задачи на машине (пусто, пока установка не запускалась); он же
-- имя каталога задачи на машине. Логов установщика и вывода скриптов в таблице нет: только код возврата, фаза,
-- код причины. Задачи удаляются вместе с машиной.
CREATE TABLE onec_update_jobs (
    id              TEXT    PRIMARY KEY,
    machine_id      TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    version         TEXT    NOT NULL,
    mode            TEXT    NOT NULL CHECK (mode IN ('stage_only', 'install')),
    state           TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'unknown')),
    phase           TEXT    NOT NULL CHECK (phase IN ('queued', 'preflight', 'stage', 'install', 'verify', 'cleanup', 'done')),
    created_at      TEXT    NOT NULL,
    started_at      TEXT,
    finished_at     TEXT,
    exit_code       INTEGER,
    error_code      TEXT,
    warning         TEXT,
    reboot_required INTEGER NOT NULL DEFAULT 0 CHECK (reboot_required IN (0, 1)),
    verified        INTEGER CHECK (verified IN (0, 1)),
    actor           TEXT    NOT NULL,
    remote_job_id   TEXT
);

CREATE INDEX onec_update_jobs_by_machine ON onec_update_jobs (machine_id, created_at);
CREATE INDEX onec_update_jobs_by_state ON onec_update_jobs (state, created_at);

-- Одна активная задача на машину: гарантия на уровне базы (проверка в сервисе — для понятного ответа).
CREATE UNIQUE INDEX onec_update_jobs_one_active ON onec_update_jobs (machine_id) WHERE state IN ('queued', 'running');
