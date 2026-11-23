-- Шаг 10.21: расписание опроса роутеров, журнал событий и модель «пропавших» устройств. Только чтение роутеров.
--
-- routers.poll_enabled: опрос по расписанию включён у роутера. По умолчанию 1 — опрос шага 10.18c опрашивал все роутеры,
-- которые можно опрашивать (не на паузе, с учётными данными), и у существующих и новых роутеров это не меняется;
-- человек может выключить опрос у конкретного роутера.
ALTER TABLE routers ADD COLUMN poll_enabled INTEGER NOT NULL DEFAULT 1 CHECK (poll_enabled IN (0, 1));

-- router_poll_state: расписание и состояние опроса одного роутера (строка появляется с первым опросом). next_due_at
-- хранится в базе: после перезапуска просроченные роутеры раздвигаются джиттером, а не опрашиваются разом. armed —
-- исходное состояние (версия, аптайм, конфигурация) запомнено первым удачным сеансом; devices_armed — исходные устройства
-- запомнены сеансом, заменившим снимок. Пока флаг не взведён, соответствующие события об изменениях не создаются: иначе
-- первый опрос роутера со старым ручным снимком дал бы лавину. Исключение — состояния (включённая служба,
-- недоступность, пауза). unreachable_since — когда роутер перестал отвечать (нужен для порога router_unreachable).
CREATE TABLE router_poll_state (
    router_id            TEXT    PRIMARY KEY REFERENCES routers (id) ON DELETE CASCADE,
    next_due_at          TEXT,
    consecutive_failures INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    last_profile         TEXT,
    last_polled_at       TEXT,
    last_ok_at           TEXT,
    last_sections_at     TEXT,
    last_config_at       TEXT,
    last_error_code      TEXT,
    unreachable_since    TEXT,
    armed                INTEGER NOT NULL DEFAULT 0 CHECK (armed IN (0, 1)),
    devices_armed        INTEGER NOT NULL DEFAULT 0 CHECK (devices_armed IN (0, 1))
) WITHOUT ROWID;

CREATE INDEX router_poll_state_due ON router_poll_state (next_due_at);

-- router_poller_state: общее состояние планировщика (одна строка). halted переживает перезапуск: остановку
-- предохранителем снимает только человек. Рантайм-переключатель enable/disable здесь не хранится — он не переживает перезапуск.
CREATE TABLE router_poller_state (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    halted        INTEGER NOT NULL DEFAULT 0 CHECK (halted IN (0, 1)),
    halted_reason TEXT,
    halted_at     TEXT,
    last_cycle_at TEXT,
    network_issue INTEGER NOT NULL DEFAULT 0 CHECK (network_issue IN (0, 1))
);

INSERT INTO router_poller_state (id) VALUES (1);

-- router_events: журнал событий. Сведения о сети заказчика (MAC, IP, интерфейс), возможные персональные данные —
-- поэтому комментария и имени хоста здесь нет вообще. subject — то, чем различаются события одного вида на одном
-- роутере (MAC устройства, имя сервиса, иначе пусто): одно ОТКРЫТОЕ событие на (роутер, вид, subject).
-- open: у событий-состояний (недоступен, пауза, пропало устройство, сервис включён) — пока условие действует; у разовых — пока
-- не подтверждены. router_id NULL — системное событие (планировщик, сеть). Строки роутера удаляются каскадом вместе с ним.
CREATE TABLE router_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    at           TEXT    NOT NULL,
    router_id    TEXT    REFERENCES routers (id) ON DELETE CASCADE,
    kind         TEXT    NOT NULL,
    severity     TEXT    NOT NULL CHECK (severity IN ('info', 'warn', 'critical')),
    subject      TEXT    NOT NULL DEFAULT '',
    mac          TEXT,
    ip           TEXT,
    interface    TEXT,
    details_json TEXT    NOT NULL DEFAULT '{}',
    open         INTEGER NOT NULL DEFAULT 1 CHECK (open IN (0, 1)),
    ack_at       TEXT,
    ack_by       TEXT,
    closed_at    TEXT
);

CREATE UNIQUE INDEX router_events_open_dedup ON router_events (COALESCE(router_id, ''), kind, subject) WHERE open = 1;
CREATE INDEX router_events_router ON router_events (router_id, id);
CREATE INDEX router_events_open ON router_events (open, severity);
CREATE INDEX router_events_unacked ON router_events (ack_at, severity);
CREATE INDEX router_events_at ON router_events (at);

-- router_clients: модель «пропавших». Устройство, которого нет в последнем снимке, не удаляется: present = 0, gone_at —
-- когда его впервые не нашлось (last_collected_at остаётся временем последнего присутствия). Хранится
-- PC_ADMIN_ROUTER_CLIENT_KEEP после последнего присутствия. first_seen_at сохраняется. Существующие строки — present = 1.
-- dhcp_hostname и lease_comment — отдельно имя хоста и комментарий аренды (только для необязательных колонок выгрузки;
-- hostname по-прежнему «название устройства»: комментарий, иначе имя хоста). У строк, собранных до миграции, они пусты до следующего сбора.
ALTER TABLE router_clients ADD COLUMN present INTEGER NOT NULL DEFAULT 1 CHECK (present IN (0, 1));
ALTER TABLE router_clients ADD COLUMN gone_at TEXT;
ALTER TABLE router_clients ADD COLUMN dhcp_hostname TEXT;
ALTER TABLE router_clients ADD COLUMN lease_comment TEXT;
CREATE INDEX router_clients_present ON router_clients (router_id, present);

-- router_config_snapshots: причина post-change (снимок сразу после записи на роутер из панели). SQLite не умеет менять
-- CHECK — таблица пересоздаётся с копированием строк.
CREATE TABLE router_config_snapshots_new (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    router_id         TEXT    NOT NULL REFERENCES routers (id) ON DELETE CASCADE,
    taken_at          TEXT    NOT NULL,
    last_checked_at   TEXT    NOT NULL,
    reason            TEXT    NOT NULL CHECK (reason IN ('manual', 'scheduled', 'pre-change', 'post-change')),
    sha256_normalized TEXT    NOT NULL,
    size              INTEGER NOT NULL CHECK (size >= 0),
    ros_version       TEXT,
    content_enc       TEXT    NOT NULL
);

INSERT INTO router_config_snapshots_new (id, router_id, taken_at, last_checked_at, reason, sha256_normalized, size, ros_version, content_enc)
    SELECT id, router_id, taken_at, last_checked_at, reason, sha256_normalized, size, ros_version, content_enc FROM router_config_snapshots;
DROP TABLE router_config_snapshots;
ALTER TABLE router_config_snapshots_new RENAME TO router_config_snapshots;
CREATE INDEX router_config_snapshots_router ON router_config_snapshots (router_id, id);
