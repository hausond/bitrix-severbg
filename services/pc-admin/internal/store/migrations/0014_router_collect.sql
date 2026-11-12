-- Шаг 10.18b: устройства за роутерами MikroTik (чтение DHCP-аренд, ARP, хостов моста и соседей).
--
-- Снимок роутера заменяется целиком одной транзакцией и только если все источники отработали; при частичном сбое
-- прежний снимок остаётся. Строки снимков удаляются каскадом вместе с роутером. Данные в таблицах — MAC, IP и имена
-- хостов — сведения о сети заказчика и возможные персональные данные: в журналы, аудит и метрики они не попадают,
-- наружу отдаются только ролям admin и pc_admin. Поле comment роутера не запрашивается и не хранится.
--
-- router_clients: устройство, объединённое по MAC (PRIMARY KEY (router_id, mac)). mac — «AA:BB:CC:DD:EE:FF»,
-- mac_key — те же цифры без «:» (поиск по фрагменту). hostname — имя из DHCP, NULL при PC_ADMIN_ROUTER_STORE_HOSTNAMES=false;
-- hostname_lc — его нижний регистр (поиск без учёта регистра: lower() SQLite не знает кириллицы).
-- sources — «dhcp,arp,bridge»; first_seen_at сохраняется между сборами.
CREATE TABLE router_clients (
    router_id           TEXT    NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    mac                 TEXT    NOT NULL,
    mac_key             TEXT    NOT NULL,
    lease_address       TEXT,
    arp_address         TEXT,
    ip_mismatch         INTEGER NOT NULL DEFAULT 0 CHECK (ip_mismatch IN (0, 1)),
    hostname            TEXT,
    hostname_lc         TEXT,
    dhcp_status         TEXT,
    dhcp_dynamic        INTEGER NOT NULL DEFAULT 0 CHECK (dhcp_dynamic IN (0, 1)),
    arp_status          TEXT,
    interface           TEXT,
    vid                 INTEGER CHECK (vid IS NULL OR vid >= 0),
    sources             TEXT    NOT NULL,
    active              INTEGER NOT NULL DEFAULT 0 CHECK (active IN (0, 1)),
    last_seen_router    TEXT,
    is_router_interface INTEGER NOT NULL DEFAULT 0 CHECK (is_router_interface IN (0, 1)),
    first_seen_at       TEXT    NOT NULL,
    last_collected_at   TEXT    NOT NULL,
    PRIMARY KEY (router_id, mac)
) WITHOUT ROWID;

CREATE INDEX router_clients_mac ON router_clients (mac);
CREATE INDEX router_clients_arp ON router_clients (arp_address);
CREATE INDEX router_clients_lease ON router_clients (lease_address);

-- router_neighbors: соседи из /ip neighbor (MAC, адрес, идентификатор и платформа соседа).
CREATE TABLE router_neighbors (
    router_id TEXT NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    mac       TEXT NOT NULL,
    interface TEXT NOT NULL DEFAULT '',
    address   TEXT,
    identity  TEXT,
    platform  TEXT,
    board     TEXT,
    version   TEXT,
    PRIMARY KEY (router_id, mac, interface)
) WITHOUT ROWID;

-- router_collect_runs: последний прогон сбора роутера (одна строка на роутер; на неудачном прогоне размеры снимка
-- и snapshot_at остаются от последнего удачного). result: ok | partial | failed. sources_json — по источникам:
-- source, status, error_code, records, parse_skipped (без данных устройств).
CREATE TABLE router_collect_runs (
    router_id      TEXT    PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    result         TEXT    NOT NULL CHECK (result IN ('ok', 'partial', 'failed')),
    error_code     TEXT,
    started_at     TEXT    NOT NULL,
    finished_at    TEXT    NOT NULL,
    snapshot_at    TEXT,
    sources_json   TEXT    NOT NULL DEFAULT '[]',
    clients        INTEGER NOT NULL DEFAULT 0 CHECK (clients >= 0),
    active_clients INTEGER NOT NULL DEFAULT 0 CHECK (active_clients >= 0),
    neighbors      INTEGER NOT NULL DEFAULT 0 CHECK (neighbors >= 0),
    parse_skipped  INTEGER NOT NULL DEFAULT 0 CHECK (parse_skipped >= 0),
    truncated      INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1))
);
