-- Этап б, часть 1: порты и брандмауэр (чтение с машин; запись — закрытие порта остановкой службы, снимок
-- после неё обновляется тем же путём). Все таблицы — последний сохранённый снимок машины: он заменяется
-- целиком в одной транзакции только после удачного опроса; при неудаче прежний остаётся. Удаляются вместе
-- с машиной. PID, командных строк, путей процессов и программ, пользователей и удалённых подключений в
-- таблицах нет.

-- Слушающие точки: TCP в состоянии Listen и UDP-конечные точки. services — JSON-массив имён служб.
CREATE TABLE machine_ports (
    machine_id TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    proto      TEXT    NOT NULL CHECK (proto IN ('tcp', 'udp')),
    address    TEXT    NOT NULL,
    port       INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    process    TEXT    NOT NULL,
    services   TEXT    NOT NULL DEFAULT '[]',
    PRIMARY KEY (machine_id, proto, address, port)
);

-- Поиск «на каких машинах слушается порт».
CREATE INDEX machine_ports_by_port ON machine_ports (port, proto);

-- Состояние снимка портов: collected_at — когда собран сохранённый снимок (NULL — удачных опросов не было),
-- error_code — причина неудачи последнего опроса (NULL — удался или опросов не было).
CREATE TABLE machine_ports_meta (
    machine_id   TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    collected_at TEXT,
    count        INTEGER NOT NULL DEFAULT 0 CHECK (count >= 0),
    truncated    INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    error_code   TEXT
);

-- Правила брандмауэра. Программа — только имя файла.
CREATE TABLE machine_firewall_rules (
    machine_id   TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    display_name TEXT    NOT NULL,
    direction    TEXT    NOT NULL CHECK (direction IN ('inbound', 'outbound')),
    action       TEXT    NOT NULL CHECK (action IN ('allow', 'block')),
    enabled      INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    profile      TEXT    NOT NULL,
    protocol     TEXT    NOT NULL,
    local_ports  TEXT    NOT NULL,
    remote_ports TEXT    NOT NULL,
    program      TEXT    NOT NULL,
    grp          TEXT    NOT NULL,
    PRIMARY KEY (machine_id, name)
);

-- Профили брандмауэра: включён ли и действия по умолчанию.
CREATE TABLE machine_firewall_profiles (
    machine_id       TEXT    NOT NULL REFERENCES machines (id) ON DELETE CASCADE,
    profile          TEXT    NOT NULL CHECK (profile IN ('domain', 'private', 'public')),
    enabled          INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    default_inbound  TEXT    NOT NULL,
    default_outbound TEXT    NOT NULL,
    PRIMARY KEY (machine_id, profile)
);

CREATE TABLE machine_firewall_meta (
    machine_id   TEXT    PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    collected_at TEXT,
    count        INTEGER NOT NULL DEFAULT 0 CHECK (count >= 0),
    truncated    INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    error_code   TEXT
);
