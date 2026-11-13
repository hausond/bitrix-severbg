-- Шаг 10.19a: разделы данных роутера MikroTik (то, что показывает Winbox) и история конфигураций. Только чтение.
--
-- router_sections: по строке на раздел роутера. Каждый раздел заменяется независимо от остальных: упавший раздел
-- получает state='failed' и код ошибки, а прежние данные (data_json, data_at) остаются — в ответах это «stale».
-- data_json — разобранный вывод команд чтения (белый список колонок), без comment у аренд, ARP, Wi-Fi и пользователей.
-- Значения — сведения о сети заказчика: в журналы, метрики и аудит не попадают; наружу — только ролям admin и pc_admin.
CREATE TABLE router_sections (
    router_id    TEXT NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    section      TEXT NOT NULL,
    collected_at TEXT NOT NULL,
    state        TEXT NOT NULL CHECK (state IN ('ok', 'failed')),
    error_code   TEXT,
    data_at      TEXT,
    data_json    TEXT,
    PRIMARY KEY (router_id, section)
) WITHOUT ROWID;

-- router_config_snapshots: история `/export` роутера. content_enc — шифрованное значение «v1:…» (тот же ключ, что у
-- паролей; конфигурация содержит адреса, правила и комментарии). sha256_normalized — хеш текста после нормализации
-- (без строк-комментариев с датой и версией в начале): тот же хеш — не новая версия, а только отметка last_checked_at.
-- Хранятся последние PC_ADMIN_ROUTER_CONFIG_KEEP версий на роутер.
CREATE TABLE router_config_snapshots (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    router_id         TEXT    NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    taken_at          TEXT    NOT NULL,
    last_checked_at   TEXT    NOT NULL,
    reason            TEXT    NOT NULL CHECK (reason IN ('manual', 'scheduled', 'pre-change')),
    sha256_normalized TEXT    NOT NULL,
    size              INTEGER NOT NULL CHECK (size >= 0),
    ros_version       TEXT,
    content_enc       TEXT    NOT NULL
);

CREATE INDEX router_config_snapshots_router ON router_config_snapshots (router_id, id);
