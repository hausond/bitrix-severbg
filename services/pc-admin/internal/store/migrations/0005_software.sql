-- Этап г: инвентаризация ПО (только чтение с машин).
-- machine_software — последний сохранённый список программ машины (ветки Uninstall реестра HKLM).
-- Ключ записи — (машина, название, версия, разрядность). Список заменяется целиком в одной
-- транзакции только после удачного опроса; при неудаче прежний остаётся. Путей установки,
-- команд удаления, ключей реестра и пользователей в таблице нет. Удаляется вместе с машиной.
CREATE TABLE machine_software (
    machine_id   TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    version      TEXT    NOT NULL,
    publisher    TEXT    NOT NULL,
    install_date TEXT,
    arch         INTEGER NOT NULL CHECK (arch IN (32, 64)),
    PRIMARY KEY (machine_id, name, version, arch)
);

-- Поиск «на каких машинах стоит программа» идёт по названию и версии.
CREATE INDEX machine_software_by_name ON machine_software (name, version);

-- Состояние списка машины. collected_at — когда собран сохранённый список (NULL — удачных опросов
-- не было); count и truncated описывают его; error_code — причина неудачи последнего опроса
-- (NULL — удался или опросов не было), при неудаче остальные поля не меняются.
CREATE TABLE machine_software_meta (
    machine_id   TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    collected_at TEXT,
    count        INTEGER NOT NULL DEFAULT 0 CHECK (count >= 0),
    truncated    INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    error_code   TEXT
);
