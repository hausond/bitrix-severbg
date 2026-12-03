-- 0005_camera_registry.sql — реестр камер (источник истины для мониторинга).
-- Автопоиск (redline-gateway, pc-admin, ipeye-gateway) только предлагает
-- кандидатов; мониторятся записи с enabled = 1. Реестр помнит камеру, даже когда
-- она пропала из сети (тогда автоисточник её уже не отдаёт, а тревогу дать надо).
CREATE TABLE IF NOT EXISTS camera_registry (
    id            TEXT PRIMARY KEY,          -- стабильный id устройства (хоста без точек / devcode)
    kind          TEXT NOT NULL,             -- camera | cloud_camera
    label         TEXT NOT NULL DEFAULT '',  -- человекочитаемое имя
    host          TEXT NOT NULL DEFAULT '',  -- IP локальной камеры (пусто у облачной)
    devcode       TEXT NOT NULL DEFAULT '',  -- devcode облачной камеры (пусто у локальной)
    site          TEXT NOT NULL DEFAULT '',
    entrance      TEXT NOT NULL DEFAULT '',
    source        TEXT NOT NULL DEFAULT 'auto', -- auto | manual
    enabled       INTEGER NOT NULL DEFAULT 0,   -- 1 — мониторится и оповещает
    seen_at       TEXT NOT NULL DEFAULT '',     -- последний раз видна в автоисточнике
    changed_at    TEXT NOT NULL DEFAULT '',     -- когда меняли enabled/метку
    created_at    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_camera_registry_enabled ON camera_registry(enabled);
