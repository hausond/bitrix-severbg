-- 0003. Обратная сверка камер с заявками (reconcile): прогоны и найденные расхождения.
-- Прогон (reconcile_run) — сводка одного запуска; строки (reconcile_report) — расхождения.
-- Панель показывает последний прогон; история прогонов растёт, старые можно чистить.

CREATE TABLE IF NOT EXISTS reconcile_run (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,          -- когда выполнен (unix, с)
    days        INTEGER NOT NULL,          -- окно сверки (дней)
    cameras_ok  INTEGER DEFAULT 0,         -- сколько камер удалось прочитать
    cameras_err INTEGER DEFAULT 0,         -- сколько камер не ответили
    missing     INTEGER DEFAULT 0,         -- найдено «потерянных» номеров
    extra       INTEGER DEFAULT 0,         -- найдено «лишних» номеров
    stale_owner INTEGER DEFAULT 0,         -- несовпадений ФИО/телефона
    color       INTEGER DEFAULT 0,         -- неверных цветов
    total       INTEGER DEFAULT 0,         -- всего расхождений
    error       TEXT                       -- ошибка прогона целиком (пусто — успех)
);
CREATE INDEX IF NOT EXISTS reconcile_run_ts ON reconcile_run(ts DESC);

CREATE TABLE IF NOT EXISTS reconcile_report (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id    INTEGER NOT NULL,
    camera_id TEXT,
    kind      TEXT NOT NULL,               -- missing | extra | stale_owner | color
    plate     TEXT,
    deal_id   INTEGER,
    place     TEXT,
    detail    TEXT
);
CREATE INDEX IF NOT EXISTS reconcile_report_run ON reconcile_report(run_id);
