-- Шаг 10.17b: назначение баз каталога машинам и состояние прописывания общего списка на ПК.
-- machine_onec_base_assignments — желаемое состояние: какие базы каталога назначены машине (сами значения баз
-- берутся из каталога при применении). Удаляется вместе с машиной; удалять запись каталога, пока она назначена,
-- сервис не даёт (ON DELETE RESTRICT как вторая защита).
CREATE TABLE machine_onec_base_assignments (
    machine_id  TEXT NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    base_id     TEXT NOT NULL REFERENCES onec_base_catalog (id) ON DELETE RESTRICT,
    assigned_at TEXT NOT NULL,
    assigned_by TEXT NOT NULL,
    PRIMARY KEY (machine_id, base_id)
);

CREATE INDEX machine_onec_base_assignments_by_base ON machine_onec_base_assignments (base_id);

-- Состояние прописывания на машине. applied_set_hash — хэш набора, записанного на ПК последним удачным применением
-- (желаемый хэш считается налету; расхождение — «ожидает применения»). Значений баз и путей в таблице нет.
CREATE TABLE machine_onec_bases_deploy (
    machine_id       TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    state            TEXT    NOT NULL CHECK (state IN ('never', 'applied', 'failed', 'blocked', 'drift')),
    applied_at       TEXT,
    applied_set_hash TEXT    NOT NULL DEFAULT '',
    last_attempt_at  TEXT,
    error_code       TEXT,
    verified         INTEGER NOT NULL DEFAULT 0 CHECK (verified IN (0, 1))
);
