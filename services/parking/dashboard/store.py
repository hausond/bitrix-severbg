#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
store.py — хранилище панели мониторинга и синхронизации (SQLite, только stdlib).

Таблицы:
  camera_check      — история проверок камер (пинг + HTTP API);
  plate_snapshot    — последний снимок списка номеров камеры;
  plate_details_cache — детали номеров (Id, Owner, Phone, цвет);
  request_log       — журнал выполненных операций (по заявкам и ручных);
  deals             — прочитанные заявки Битрикса (история, для отображения);
  settings          — настройки (в т.ч. флаг «автодобавление включено»).
"""

from __future__ import annotations

import json
import os
import sqlite3
import sys
import time
from typing import Any

from structured_logger import get_current_request_id, log_event, mask_text

# Стадия «заявка в очереди на обработку» (совпадает с sync.NEW_STAGE).
# Задаём локально, чтобы не тянуть импорт sync → цикл.
QUEUED_STAGE = "C1:NEW"

SCHEMA = """
CREATE TABLE IF NOT EXISTS camera_check (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    camera_id   TEXT    NOT NULL,
    host        TEXT    NOT NULL,
    ts          INTEGER NOT NULL,
    ping_ok     INTEGER NOT NULL,
    ping_ms     REAL,
    http_ok     INTEGER NOT NULL,
    site_version TEXT,
    plates_count INTEGER,
    error       TEXT
);
CREATE INDEX IF NOT EXISTS camera_check_ci_ts ON camera_check(camera_id, ts);

CREATE TABLE IF NOT EXISTS plate_snapshot (
    camera_id   TEXT NOT NULL,
    ts          INTEGER NOT NULL,
    plates_json TEXT NOT NULL,
    PRIMARY KEY (camera_id)
);

CREATE TABLE IF NOT EXISTS plate_details_cache (
    camera_id   TEXT NOT NULL,
    ts          INTEGER NOT NULL,
    details_json TEXT NOT NULL,
    PRIMARY KEY (camera_id)
);

CREATE TABLE IF NOT EXISTS request_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    deal_id     INTEGER,
    camera_id   TEXT,
    park        TEXT,
    op          TEXT,               -- add | remove | change
    plate       TEXT,
    new_plate   TEXT,
    place       TEXT,
    result      TEXT,               -- ok | error | review | skip
    message     TEXT,
    mode        TEXT,               -- shadow | live | manual
    source      TEXT                -- auto | manual
);
CREATE INDEX IF NOT EXISTS request_log_ts ON request_log(ts DESC);

CREATE TABLE IF NOT EXISTS deals (
    deal_id     INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,   -- когда прочитана
    stage_id    TEXT,
    category_id INTEGER,
    op          TEXT,               -- add | remove | change | unknown
    plate       TEXT,               -- номер (нормализованный), для списка
    new_plate   TEXT,               -- новый номер (change)
    place       TEXT,               -- машино-место
    park        TEXT,               -- адрес паркинга (значение списка)
    camera_id   TEXT,
    plates_n    INTEGER DEFAULT 0,  -- сколько номеров в поле «добавить»
    removed_n   INTEGER DEFAULT 0,  -- сколько номеров в поле «удалить»
    title       TEXT,               -- название (без ПДн)
    status      TEXT,               -- new | processing | done | error | review
    queued      INTEGER DEFAULT 0,  -- 1 = стоит в очереди C1:NEW (будет прогнана)
    moved_won   INTEGER DEFAULT 0,  -- 1 = мы уже перевели в C1:WON (защита от повторного письма)
    won_attempt INTEGER DEFAULT 1,  -- попытка перевода в C1:WON для ключа идемпотентности шлюза
    fio         TEXT,               -- ФИО контакта (из Битрикса)
    phone       TEXT                -- телефон контакта (из Битрикса)
);

CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- кэш контактов Битрикса (ФИО/телефон) — чтобы не дёргать API на каждый прогон
CREATE TABLE IF NOT EXISTS contact_cache (
    contact_id INTEGER PRIMARY KEY,
    ts         INTEGER NOT NULL,
    fio        TEXT,
    phone      TEXT
);

-- журнал (текстовый лог), виден в UI
CREATE TABLE IF NOT EXISTS app_log (
    id     INTEGER PRIMARY KEY AUTOINCREMENT,
    ts     INTEGER NOT NULL,
    level  TEXT NOT NULL,     -- info | warn | error
    source TEXT,              -- sync | manual | camera | b24
    message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS app_log_ts ON app_log(ts DESC);

-- журнал действий операторов и безопасности (Audit Trail)
CREATE TABLE IF NOT EXISTS audit_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    user_login  TEXT NOT NULL,
    role        TEXT NOT NULL,      -- admin | operator | service
    ip_address  TEXT NOT NULL,
    action      TEXT NOT NULL,      -- login | logout | manual_open | whitelist_add | whitelist_remove | ...
    resource_id TEXT,
    details     TEXT,
    request_id  TEXT
);
CREATE INDEX IF NOT EXISTS audit_log_ts ON audit_log(ts DESC);

-- сессии пользователей веб-панели
CREATE TABLE IF NOT EXISTS sessions (
    session_id  TEXT PRIMARY KEY,
    user_login  TEXT NOT NULL,
    role        TEXT NOT NULL,      -- admin | operator
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    ip_address  TEXT
);
CREATE INDEX IF NOT EXISTS sessions_exp ON sessions(expires_at);

-- заявки ДОМОФОНИИ (воронки id=7 и id=3): автодобавление лиц
CREATE TABLE IF NOT EXISTS ic_deals (
    deal_id     INTEGER PRIMARY KEY,
    ts          INTEGER NOT NULL,
    stage_id    TEXT,
    category_id INTEGER,
    fio         TEXT,
    phone       TEXT,
    city        TEXT,
    street      TEXT,
    house       TEXT,
    entrance    TEXT,
    flat        TEXT,
    address     TEXT,
    panel_id    TEXT,
    panel_name  TEXT,
    has_photo   INTEGER DEFAULT 0,
    status      TEXT,
    queued      INTEGER DEFAULT 0,
    moved_won   INTEGER DEFAULT 0,
    face_added  INTEGER DEFAULT 0,
    kgt_code    TEXT,
    title       TEXT,
    note        TEXT
);
CREATE INDEX IF NOT EXISTS ic_deals_ts ON ic_deals(ts DESC);
"""


class Store:
    def __init__(self, path: str) -> None:
        if dirname := os.path.dirname(path):
            os.makedirs(dirname, exist_ok=True)
        self.db_path = path
        if path.startswith(("\\\\", "//")):
            sys.stderr.write(
                f"[CRITICAL WARNING] SQLite DB '{path}' is located on a network SMB share!\n"
                "WAL mode over network SMB is not supported and will cause database corruption.\n"
                "Move the database to a local drive (or Docker volume).\n"
            )
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.db.row_factory = sqlite3.Row
        # Режим WAL и таймауты согласно docs/engineering-standards.md для надёжности и устранения блокировок
        self.db.execute("PRAGMA journal_mode=WAL;")
        self.db.execute("PRAGMA busy_timeout=5000;")
        self.db.execute("PRAGMA foreign_keys=ON;")
        self.db.executescript(SCHEMA)
        self._migrate()
        self.db.commit()

    def _migrate(self) -> None:
        """Добавляет недостающие колонки в существующие таблицы (без потери данных)."""
        def cols(table: str) -> set[str]:
            rows = self.db.execute(f"PRAGMA table_info({table})").fetchall()
            return {r["name"] for r in rows}

        needed = {
            "request_log": {"source": "TEXT"},
            "deals": {"note": "TEXT", "queued": "INTEGER DEFAULT 0",
                      "moved_won": "INTEGER DEFAULT 0",
                      "won_attempt": "INTEGER DEFAULT 1",
                      "fio": "TEXT", "phone": "TEXT"},
        }
        for table, add in needed.items():
            have = cols(table)
            for col, typ in add.items():
                if col not in have:
                    self.db.execute(f"ALTER TABLE {table} ADD COLUMN {col} {typ}")

    # ---------- проверки камер ----------
    def add_check(self, camera_id: str, host: str, ping_ok: bool, ping_ms: float | None,
                  http_ok: bool, site_version: str = "", plates_count: int | None = None,
                  error: str = "") -> None:
        self.db.execute(
            "INSERT INTO camera_check(camera_id,host,ts,ping_ok,ping_ms,http_ok,"
            "site_version,plates_count,error) VALUES(?,?,?,?,?,?,?,?,?)",
            (camera_id, host, int(time.time()), int(ping_ok), ping_ms,
             int(http_ok), site_version, plates_count, error),
        )
        self.db.commit()

    def last_check(self, camera_id: str) -> dict[str, Any] | None:
        row = self.db.execute(
            "SELECT * FROM camera_check WHERE camera_id=? ORDER BY ts DESC LIMIT 1",
            (camera_id,),
        ).fetchone()
        return dict(row) if row else None

    def uptime_pct(self, camera_id: str, hours: int = 24) -> float:
        since = int(time.time()) - hours * 3600
        row = self.db.execute(
            "SELECT COUNT(*) n, SUM(ping_ok) ok FROM camera_check "
            "WHERE camera_id=? AND ts>=?", (camera_id, since),
        ).fetchone()
        if not row or not row["n"]:
            return 0.0
        return round(100.0 * (row["ok"] or 0) / row["n"], 1)

    # ---------- снимок номеров ----------
    def save_plates(self, camera_id: str, plates: list[str]) -> None:
        self.db.execute(
            "INSERT INTO plate_snapshot(camera_id,ts,plates_json) VALUES(?,?,?) "
            "ON CONFLICT(camera_id) DO UPDATE SET ts=excluded.ts, plates_json=excluded.plates_json",
            (camera_id, int(time.time()), json.dumps(plates, ensure_ascii=False)),
        )
        self.db.commit()

    def get_plates(self, camera_id: str) -> dict[str, Any] | None:
        row = self.db.execute(
            "SELECT ts, plates_json FROM plate_snapshot WHERE camera_id=?", (camera_id,),
        ).fetchone()
        if not row:
            return None
        return {"ts": row["ts"], "plates": json.loads(row["plates_json"])}

    def save_details(self, camera_id: str, details: list[dict]) -> None:
        self.db.execute(
            "INSERT INTO plate_details_cache(camera_id,ts,details_json) VALUES(?,?,?) "
            "ON CONFLICT(camera_id) DO UPDATE SET ts=excluded.ts, details_json=excluded.details_json",
            (camera_id, int(time.time()), json.dumps(details, ensure_ascii=False)),
        )
        self.db.commit()

    def get_details(self, camera_id: str) -> dict[str, Any] | None:
        row = self.db.execute(
            "SELECT ts, details_json FROM plate_details_cache WHERE camera_id=?", (camera_id,),
        ).fetchone()
        if not row:
            return None
        return {"ts": row["ts"], "details": json.loads(row["details_json"])}

    # ---------- журнал операций ----------
    def add_request(self, deal_id: int | None, camera_id: str, park: str, op: str,
                    plate: str, new_plate: str, place: str, result: str,
                    message: str, mode: str, source: str = "auto") -> None:
        self.db.execute(
            "INSERT INTO request_log(ts,deal_id,camera_id,park,op,plate,new_plate,"
            "place,result,message,mode,source) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
            (int(time.time()), deal_id, camera_id, park, op, plate, new_plate,
             place, result, message, mode, source),
        )
        self.db.commit()

    def list_requests(self, limit: int = 300) -> list[dict[str, Any]]:
        rows = self.db.execute(
            "SELECT * FROM request_log ORDER BY ts DESC LIMIT ?", (limit,),
        ).fetchall()
        return [dict(r) for r in rows]

    def stats(self) -> dict[str, int]:
        row = self.db.execute(
            "SELECT COUNT(*) total, "
            "SUM(CASE WHEN result='ok' THEN 1 ELSE 0 END) ok, "
            "SUM(CASE WHEN result='error' THEN 1 ELSE 0 END) err, "
            "SUM(CASE WHEN result='review' THEN 1 ELSE 0 END) review "
            "FROM request_log",
        ).fetchone()
        return {"total": row["total"] or 0, "ok": row["ok"] or 0,
                "error": row["err"] or 0, "review": row["review"] or 0}

    # ---------- заявки (история) ----------
    def upsert_deal(self, d: dict) -> None:
        """Сохраняет/обновляет заявку.

        Важно: `status` — РЕЗУЛЬТАТ обработки панелью (её не затирает повторное
        чтение, пока стадия не менялась). `queued` — признак, что заявка СЕЙЧАС
        стоит в очереди C1:NEW (её прогонит автозакрытие). Это разные вещи.
        """
        existing = self.db.execute(
            "SELECT stage_id, status, moved_won, fio, phone FROM deals WHERE deal_id=?",
            (d["deal_id"],)
        ).fetchone()

        stage = d.get("stage_id", "")
        status = d.get("status", "")
        # moved_won = 1 означает, что МЫ уже переводили заявку в C1:WON.
        # Если сделка снова в C1:NEW — значит сотрудник вернул её вручную;
        # письмо жильцу повторно НЕ отправляем (защита от дублей писем).
        moved_won = int(existing["moved_won"] or 0) if existing else 0
        if existing:
            old_stage, old_status = existing["stage_id"], existing["status"]
            same_stage = (old_stage == stage)
            processed = old_status in ("done", "error", "review", "processing")
            if same_stage and processed:
                status = old_status  # не сбрасываем обработанный статус
        # Если заявка в очереди — статус честно «new», независимо от прошлых прогонов.
        if stage == QUEUED_STAGE:
            status = "new"
        queued = 1 if stage == QUEUED_STAGE else 0

        # ФИО/телефон: не затираем ранее сохранённые пустым значением
        fio = d.get("fio") or (existing["fio"] if existing else "") or ""
        phone = d.get("phone") or (existing["phone"] if existing else "") or ""

        self.db.execute(
            "INSERT INTO deals(deal_id,ts,stage_id,category_id,op,plate,"
            "new_plate,place,park,camera_id,plates_n,removed_n,title,status,note,"
            "queued,moved_won,fio,phone) "
            "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) "
            "ON CONFLICT(deal_id) DO UPDATE SET ts=excluded.ts, stage_id=excluded.stage_id, "
            "category_id=excluded.category_id, op=excluded.op, plate=excluded.plate, "
            "new_plate=excluded.new_plate, place=excluded.place, park=excluded.park, "
            "camera_id=excluded.camera_id, plates_n=excluded.plates_n, "
            "removed_n=excluded.removed_n, title=excluded.title, status=excluded.status, "
            "note=excluded.note, queued=excluded.queued, moved_won=excluded.moved_won, "
            "fio=excluded.fio, phone=excluded.phone",
            (d["deal_id"], int(time.time()), stage, d.get("category_id", 0),
             d.get("op", ""), d.get("plate", ""), d.get("new_plate", ""), d.get("place", ""),
             d.get("park", ""), d.get("camera_id", ""), d.get("plates_n", 0),
             d.get("removed_n", 0), d.get("title", ""), status, d.get("note", ""),
             queued, moved_won, fio, phone),
        )
        self.db.commit()

    def deal_flags(self, deal_id: int) -> dict:
        """Служебные флаги заявки: moved_won (уже переводили в WON?) и won_attempt
        (номер попытки перевода для ключа идемпотентности шлюза)."""
        row = self.db.execute(
            "SELECT moved_won, won_attempt FROM deals WHERE deal_id=?", (deal_id,)).fetchone()
        return {"moved_won": int(row["moved_won"] or 0) if row else 0,
                "won_attempt": int(row["won_attempt"] or 1) if row else 1}

    def bump_won_attempt(self, deal_id: int) -> int:
        """Следующая попытка перевода в WON — после неизвестного исхода прежней:
        шлюз хранит ответ 504 под старым ключом, повтор с ним снова вернул бы 504."""
        cur = self.db.execute(
            "UPDATE deals SET won_attempt=COALESCE(won_attempt,1)+1 WHERE deal_id=?", (deal_id,))
        if cur.rowcount == 0:
            self.db.execute(
                "INSERT INTO deals(deal_id,ts,category_id,won_attempt) VALUES(?,?,?,2)",
                (deal_id, int(time.time()), 0))
        self.db.commit()
        return self.deal_flags(deal_id)["won_attempt"]

    def set_deal_status(self, deal_id: int, status: str) -> None:
        cur = self.db.execute("UPDATE deals SET status=? WHERE deal_id=?",
                              (status, deal_id))
        if cur.rowcount == 0:
            # строки ещё нет — создаём минимальную (чтобы статус не потерялся)
            self.db.execute(
                "INSERT INTO deals(deal_id,ts,category_id,status) VALUES(?,?,?,?)",
                (deal_id, int(time.time()), 0, status))
        self.db.commit()

    def set_deal_processed(self, deal_id: int, status: str,
                           moved_won: bool | None = None) -> None:
        """Итог обработки панелью: статус + снятие признака очереди.

        `moved_won=True` фиксирует, что мы перевели заявку в C1:WON (письмо жильцу
        отправлено автоматизацией Битрикса) — чтобы не отправить его повторно.
        """
        if moved_won is None:
            cur = self.db.execute(
                "UPDATE deals SET status=?, queued=0 WHERE deal_id=?", (status, deal_id))
        else:
            cur = self.db.execute(
                "UPDATE deals SET status=?, queued=0, moved_won=? WHERE deal_id=?",
                (status, 1 if moved_won else 0, deal_id))
        if cur.rowcount == 0:
            # строки ещё нет — создаём (важно для флага moved_won: защита от писем)
            self.db.execute(
                "INSERT INTO deals(deal_id,ts,category_id,status,queued,moved_won) "
                "VALUES(?,?,?,?,0,?)",
                (deal_id, int(time.time()), 0, status, 1 if moved_won else 0))
        self.db.commit()

    def list_deals(self, limit: int = 300, status: str | None = None) -> list[dict[str, Any]]:
        if status:
            rows = self.db.execute(
                "SELECT * FROM deals WHERE status=? ORDER BY ts DESC LIMIT ?",
                (status, limit)).fetchall()
        else:
            rows = self.db.execute(
                "SELECT * FROM deals ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    def count_deals(self) -> dict[str, int]:
        rows = self.db.execute(
            "SELECT status, COUNT(*) n FROM deals GROUP BY status").fetchall()
        return {r["status"]: r["n"] for r in rows}

    # ---------- настройки ----------
    def set_setting(self, key: str, value: str) -> None:
        self.db.execute(
            "INSERT INTO settings(key,value) VALUES(?,?) "
            "ON CONFLICT(key) DO UPDATE SET value=excluded.value", (key, value))
        self.db.commit()

    def get_setting(self, key: str, default: str = "") -> str:
        row = self.db.execute("SELECT value FROM settings WHERE key=?", (key,)).fetchone()
        return row["value"] if row else default

    # ---------- причина аварийной остановки ----------
    def set_halt(self, reason: str) -> None:
        """Фиксирует причину автоматической остановки автодобавления."""
        import datetime as _dt
        self.set_setting("autosync_halt_reason", reason[:500])
        self.set_setting("autosync_halt_time", _dt.datetime.now().isoformat(timespec="seconds"))
        self.log("error", "sync", f"АВАРИЙНАЯ ОСТАНОВКА: {reason}")

    def clear_halt(self) -> None:
        self.set_setting("autosync_halt_reason", "")
        self.set_setting("autosync_halt_time", "")

    def halt_info(self) -> dict:
        return {"reason": self.get_setting("autosync_halt_reason", ""),
                "time": self.get_setting("autosync_halt_time", "")}

    # ---------- кэш контактов ----------
    def get_contact_cache(self, contact_id: int, ttl_hours: int = 24) -> dict | None:
        row = self.db.execute(
            "SELECT ts, fio, phone FROM contact_cache WHERE contact_id=?",
            (contact_id,)).fetchone()
        if not row:
            return None
        if ttl_hours and (time.time() - (row["ts"] or 0)) > ttl_hours * 3600:
            return None
        return {"fio": row["fio"] or "", "phone": row["phone"] or ""}

    def set_contact_cache(self, contact_id: int, fio: str, phone: str) -> None:
        self.db.execute(
            "INSERT INTO contact_cache(contact_id,ts,fio,phone) VALUES(?,?,?,?) "
            "ON CONFLICT(contact_id) DO UPDATE SET ts=excluded.ts, fio=excluded.fio, "
            "phone=excluded.phone", (contact_id, int(time.time()), fio, phone))
        self.db.commit()

    # ---------- лог приложения ----------
    def log(self, level: str, source: str, message: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        """Логирует событие с обязательным маскированием ПДн:
        сохраняет в SQLite и выводит структурированный JSON в stdout (docs/engineering-standards.md §10.1).
        """
        clean_msg = mask_text(message)
        req_id = request_id or get_current_request_id() or None
        self.db.execute(
            "INSERT INTO app_log(ts,level,source,message) VALUES(?,?,?,?)",
            (int(time.time()), level.lower(), source, clean_msg[:1000]))
        self.db.commit()
        return log_event(
            level=level.upper(),
            msg=clean_msg,
            service="parking",
            subsystem=source,
            request_id=req_id,
            **kwargs,
        )

    def list_log(self, limit: int = 200) -> list[dict[str, Any]]:
        rows = self.db.execute(
            "SELECT * FROM app_log ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    # ---------- журнал аудита (Audit Trail) ----------
    def add_audit(self, user_login: str, role: str, ip_address: str, action: str,
                  resource_id: str = "", details: str = "", request_id: str = "") -> None:
        """Фиксирует действие оператора/администратора в журнале аудита."""
        clean_details = mask_text(details)
        req_id = request_id or get_current_request_id() or ""
        self.db.execute(
            "INSERT INTO audit_log(ts, user_login, role, ip_address, action, resource_id, details, request_id) "
            "VALUES(?,?,?,?,?,?,?,?)",
            (int(time.time()), user_login, role, ip_address, action,
             resource_id[:200], clean_details[:1000], req_id[:100])
        )
        self.db.commit()
        log_event(
            level="INFO",
            msg=f"Аудит: {action}",
            service="parking",
            subsystem="audit",
            request_id=req_id,
            user_login=user_login,
            role=role,
            client_ip=ip_address,
            action=action,
            resource_id=resource_id,
        )

    def list_audit(self, limit: int = 100, action: str = "") -> list[dict[str, Any]]:
        """Возвращает последние записи журнала аудита."""
        if action:
            rows = self.db.execute(
                "SELECT * FROM audit_log WHERE action=? ORDER BY ts DESC LIMIT ?",
                (action, limit)
            ).fetchall()
        else:
            rows = self.db.execute(
                "SELECT * FROM audit_log ORDER BY ts DESC LIMIT ?",
                (limit,)
            ).fetchall()
        return [dict(r) for r in rows]

    # ---------- управление сессиями ----------
    def save_session(self, session_id: str, user_login: str, role: str, expires_at: int,
                     ip_address: str = "") -> None:
        """Сохраняет активную пользовательскую сессию в базе."""
        self.db.execute(
            "INSERT INTO sessions(session_id, user_login, role, created_at, expires_at, ip_address) "
            "VALUES(?,?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET "
            "user_login=excluded.user_login, role=excluded.role, "
            "expires_at=excluded.expires_at, ip_address=excluded.ip_address",
            (session_id, user_login, role, int(time.time()), expires_at, ip_address)
        )
        self.db.commit()

    def get_session(self, session_id: str) -> dict[str, Any] | None:
        """Возвращает сессию, если она существует и не истекла."""
        now = int(time.time())
        row = self.db.execute(
            "SELECT session_id, user_login, role, created_at, expires_at, ip_address "
            "FROM sessions WHERE session_id=? AND expires_at > ?",
            (session_id, now)
        ).fetchone()
        return dict(row) if row else None

    def delete_session(self, session_id: str) -> None:
        """Удаляет сессию при логауте."""
        self.db.execute("DELETE FROM sessions WHERE session_id=?", (session_id,))
        self.db.commit()

    def cleanup_expired_sessions(self) -> int:
        """Удаляет просроченные сессии."""
        cur = self.db.execute("DELETE FROM sessions WHERE expires_at <= ?", (int(time.time()),))
        self.db.commit()
        return cur.rowcount

    # ---------- заявки домофонии (автодобавление лиц) ----------
    def upsert_ic_deal(self, d: dict) -> None:
        """Сохраняет/обновляет заявку домофонии (не затирает итоговый статус)."""
        existing = self.db.execute(
            "SELECT stage_id, status, moved_won, face_added, fio, phone, has_photo "
            "FROM ic_deals WHERE deal_id=?", (d["deal_id"],)).fetchone()
        stage = d.get("stage_id", "")
        status = d.get("status", "new")
        moved_won = int(existing["moved_won"] or 0) if existing else 0
        face_added = int(existing["face_added"] or 0) if existing else 0
        if existing and existing["stage_id"] == stage and existing["status"] in (
                "done", "error", "review", "processing", "skip"):
            status = existing["status"]
        fio = d.get("fio") or (existing["fio"] if existing else "") or ""
        phone = d.get("phone") or (existing["phone"] if existing else "") or ""
        has_photo = 1 if d.get("photo") else (existing["has_photo"] if existing else 0)
        queued = 1 if status == "new" else 0
        panel = d.get("panel_id", "")
        pname = d.get("panel_name", "")
        if not pname and panel:
            try:
                from devices import by_id  # noqa: E402
                dev = by_id(panel)
                pname = dev.get("site", "") if dev else ""
            except Exception:  # noqa: BLE001
                pname = ""
        self.db.execute(
            "INSERT INTO ic_deals(deal_id,ts,stage_id,category_id,fio,phone,city,street,"
            "house,entrance,flat,address,panel_id,panel_name,has_photo,status,queued,"
            "moved_won,face_added,title,note) "
            "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) "
            "ON CONFLICT(deal_id) DO UPDATE SET ts=excluded.ts, stage_id=excluded.stage_id,"
            "category_id=excluded.category_id, fio=excluded.fio, phone=excluded.phone,"
            "city=excluded.city, street=excluded.street, house=excluded.house,"
            "entrance=excluded.entrance, flat=excluded.flat, address=excluded.address,"
            "panel_id=excluded.panel_id, panel_name=excluded.panel_name,"
            "has_photo=excluded.has_photo, status=excluded.status, queued=excluded.queued,"
            "moved_won=excluded.moved_won, face_added=excluded.face_added,"
            "title=excluded.title, note=excluded.note",
            (d["deal_id"], int(time.time()), stage, d.get("category_id", 0), fio, phone,
             d.get("city", ""), d.get("street", ""), d.get("house", ""),
             d.get("entrance", ""), d.get("flat", ""), d.get("address", ""),
             panel, pname, has_photo, status, queued, moved_won, face_added,
             d.get("title", ""), d.get("note", "")),
        )
        self.db.commit()

    def ic_deal_flags(self, deal_id: int) -> dict:
        row = self.db.execute(
            "SELECT moved_won, face_added FROM ic_deals WHERE deal_id=?",
            (deal_id,)).fetchone()
        return {"moved_won": int(row["moved_won"] or 0) if row else 0,
                "face_added": int(row["face_added"] or 0) if row else 0}

    def set_ic_deal_status(self, deal_id: int, status: str) -> None:
        cur = self.db.execute("UPDATE ic_deals SET status=? WHERE deal_id=?",
                              (status, deal_id))
        if cur.rowcount == 0:
            self.db.execute(
                "INSERT INTO ic_deals(deal_id,ts,category_id,status) VALUES(?,?,?,?)",
                (deal_id, int(time.time()), 0, status))
        self.db.commit()

    def set_ic_deal_processed(self, deal_id: int, status: str,
                              moved_won: bool | None = None,
                              face_added: bool | None = None) -> None:
        sets = ["status=?", "queued=0"]
        vals: list[Any] = [status]
        if moved_won is not None:
            sets.append("moved_won=?")
            vals.append(1 if moved_won else 0)
        if face_added is not None:
            sets.append("face_added=?")
            vals.append(1 if face_added else 0)
        vals.append(deal_id)
        cur = self.db.execute(f"UPDATE ic_deals SET {', '.join(sets)} WHERE deal_id=?",
                              tuple(vals))
        if cur.rowcount == 0:
            self.db.execute(
                "INSERT INTO ic_deals(deal_id,ts,category_id,status,queued) VALUES(?,?,?,?,0)",
                (deal_id, int(time.time()), 0, status))
        self.db.commit()

    def list_ic_deals(self, limit: int = 300) -> list[dict[str, Any]]:
        rows = self.db.execute(
            "SELECT * FROM ic_deals ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    def count_ic_deals(self) -> dict[str, int]:
        rows = self.db.execute(
            "SELECT status, COUNT(*) n FROM ic_deals GROUP BY status").fetchall()
        return {r["status"]: r["n"] for r in rows}

    def close(self) -> None:
        self.db.close()
