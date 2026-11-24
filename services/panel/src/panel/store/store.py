"""
store.py — база панели (SQLite, стандартная библиотека).

Таблицы — store/migrations/*.sql (применяются при открытии, стандарт §11):
  sessions      — сессии пользователей панели;
  users         — учётные записи, зарегистрированные самостоятельно (ФИО — ПДн, логин, хэш пароля, роль);
  audit_log     — журнал действий операторов и безопасности;
  app_log       — журнал панели (действия в интерфейсе, вход, домофония);
  settings      — настройки панели и домофонии;
  contact_cache — кэш контактов Битрикс24 для домофонии;
  ic_deals      — заявки домофонии (автодобавление лиц).

Данные парковок (камеры, заявки воронки 1, журнал операций, бэкапы) — у сервиса parking,
панель берёт их по API (adapters/parking_api.py).

Соединение — своё у каждого потока (HTTP-обработчики, фоновые службы домофонии): SQLite в режиме
WAL это допускает, а методы — те же, что у прежнего общего хранилища.
"""

from __future__ import annotations

import datetime as dt
import sqlite3
import sys
import threading
import time
from importlib import resources
from pathlib import Path
from typing import Any

from panel.jsonlog import get_current_request_id, log_event, mask_text


def _migrations() -> list[tuple[str, str]]:
    """Миграции пакета по порядку имён: [(версия, SQL)]."""
    files = resources.files("panel.store").joinpath("migrations")
    out = [(f.name.split("_", 1)[0], f.read_text(encoding="utf-8")) for f in files.iterdir() if f.name.endswith(".sql")]
    return sorted(out)


def migrate(db: sqlite3.Connection) -> list[str]:
    """Применяет недостающие миграции, каждую — в своей транзакции. Возвращает применённые версии."""
    db.execute("CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)")
    db.commit()
    done = {r[0] for r in db.execute("SELECT version FROM schema_migrations")}
    applied = []
    for version, sql in _migrations():
        if version in done:
            continue
        now = dt.datetime.now(dt.UTC).isoformat(timespec="seconds").replace("+00:00", "Z")
        db.executescript(
            "BEGIN;\n" + sql + "\nINSERT INTO schema_migrations(version, applied_at) "
            f"VALUES('{version}', '{now}');\nCOMMIT;"
        )
        applied.append(version)
    return applied


def connect(path: str | Path) -> sqlite3.Connection:
    """Соединение с прагмами стандарта §11 (WAL, busy_timeout, foreign_keys)."""
    path = str(path)
    if path.startswith(("\\\\", "//")):
        sys.stderr.write(
            f"[CRITICAL WARNING] SQLite DB '{path}' is located on a network SMB share!\n"
            "WAL mode over network SMB is not supported and will cause database corruption.\n"
            "Move the database to a local drive (or Docker volume).\n"
        )
    if path != ":memory:":
        Path(path).parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(path, check_same_thread=False)
    db.row_factory = sqlite3.Row
    db.execute("PRAGMA journal_mode=WAL;")
    db.execute("PRAGMA busy_timeout=5000;")
    db.execute("PRAGMA foreign_keys=ON;")
    return db


class UserExistsError(Exception):
    """Логин или ФИО уже заняты. Значение не хранится (ФИО — ПДн): field — «login» или «full_name»."""

    def __init__(self, field: str) -> None:
        super().__init__(field)
        self.field = field


class Store:
    def __init__(self, path: str | Path) -> None:
        self.db_path = str(path)
        self._local = threading.local()
        migrate(self.db)

    @property
    def db(self) -> sqlite3.Connection:
        conn: sqlite3.Connection | None = getattr(self._local, "conn", None)
        if conn is None:
            conn = connect(self.db_path)
            self._local.conn = conn
        return conn

    # ---------- настройки ----------
    def set_setting(self, key: str, value: str) -> None:
        self.db.execute(
            "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
            (key, value),
        )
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

    def halt_info(self) -> dict[str, str]:
        return {
            "reason": self.get_setting("autosync_halt_reason", ""),
            "time": self.get_setting("autosync_halt_time", ""),
        }

    # ---------- кэш контактов ----------
    def get_contact_cache(self, contact_id: int, ttl_hours: int = 24) -> dict[str, str] | None:
        row = self.db.execute("SELECT ts, fio, phone FROM contact_cache WHERE contact_id=?", (contact_id,)).fetchone()
        if not row:
            return None
        if ttl_hours and (time.time() - (row["ts"] or 0)) > ttl_hours * 3600:
            return None
        return {"fio": row["fio"] or "", "phone": row["phone"] or ""}

    def set_contact_cache(self, contact_id: int, fio: str, phone: str) -> None:
        self.db.execute(
            "INSERT INTO contact_cache(contact_id,ts,fio,phone) VALUES(?,?,?,?) "
            "ON CONFLICT(contact_id) DO UPDATE SET ts=excluded.ts, fio=excluded.fio, "
            "phone=excluded.phone",
            (contact_id, int(time.time()), fio, phone),
        )
        self.db.commit()

    # ---------- лог приложения ----------
    def log(
        self, level: str, source: str, message: str, request_id: str | None = None, **kwargs: Any
    ) -> dict[str, Any]:
        """Логирует событие с обязательным маскированием ПДн:
        сохраняет в SQLite и выводит структурированный JSON в stdout (docs/engineering-standards.md §10.1).
        """
        clean_msg = mask_text(message)
        req_id = request_id or get_current_request_id() or None
        self.db.execute(
            "INSERT INTO app_log(ts,level,source,message) VALUES(?,?,?,?)",
            (int(time.time()), level.lower(), source, clean_msg[:1000]),
        )
        self.db.commit()
        return log_event(
            level=level.upper(),
            msg=clean_msg,
            service="panel",
            subsystem=source,
            request_id=req_id,
            **kwargs,
        )

    def list_log(self, limit: int = 200) -> list[dict[str, Any]]:
        rows = self.db.execute("SELECT * FROM app_log ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    # ---------- панели домофонов (добавленные через UI) ----------
    def list_intercom_devices(self) -> list[dict[str, Any]]:
        rows = self.db.execute("SELECT * FROM intercom_devices ORDER BY site, entrance").fetchall()
        return [dict(r) for r in rows]

    def add_intercom_device(
        self,
        site: str,
        entrance: str,
        host: str,
        user: str = "admin",
        password: str = "",
        ktotam_idi: str = "",
        kind: str = "beward",
    ) -> int:
        """Добавляет/обновляет панель по host. Возвращает id строки."""
        now = int(time.time())
        self.db.execute(
            "INSERT INTO intercom_devices(site,entrance,host,user,password,ktotam_idi,kind,created_at,updated_at) "
            "VALUES(?,?,?,?,?,?,?,?,?) "
            "ON CONFLICT(host) DO UPDATE SET site=excluded.site, entrance=excluded.entrance, "
            "user=excluded.user, password=excluded.password, ktotam_idi=excluded.ktotam_idi, "
            "kind=excluded.kind, updated_at=excluded.updated_at",
            (site, entrance, host, user, password, ktotam_idi, kind, now, now),
        )
        self.db.commit()
        row = self.db.execute("SELECT id FROM intercom_devices WHERE host=?", (host,)).fetchone()
        return int(row["id"]) if row else 0

    def remove_intercom_device(self, host: str) -> bool:
        cur = self.db.execute("DELETE FROM intercom_devices WHERE host=?", (host,))
        self.db.commit()
        return (cur.rowcount or 0) > 0

    # ---------- журнал аудита (Audit Trail) ----------
    def add_audit(
        self,
        user_login: str,
        role: str,
        ip_address: str,
        action: str,
        resource_id: str = "",
        details: str = "",
        request_id: str = "",
    ) -> None:
        """Фиксирует действие оператора/администратора в журнале аудита."""
        clean_details = mask_text(details)
        req_id = request_id or get_current_request_id() or ""
        self.db.execute(
            "INSERT INTO audit_log(ts, user_login, role, ip_address, action, resource_id, details, request_id) "
            "VALUES(?,?,?,?,?,?,?,?)",
            (
                int(time.time()),
                user_login,
                role,
                ip_address,
                action,
                resource_id[:200],
                clean_details[:1000],
                req_id[:100],
            ),
        )
        self.db.commit()
        log_event(
            level="INFO",
            msg=f"Аудит: {action}",
            service="panel",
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
                "SELECT * FROM audit_log WHERE action=? ORDER BY ts DESC LIMIT ?", (action, limit)
            ).fetchall()
        else:
            rows = self.db.execute("SELECT * FROM audit_log ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    # ---------- управление сессиями ----------
    def save_session(self, session_id: str, user_login: str, role: str, expires_at: int, ip_address: str = "") -> None:
        """Сохраняет активную пользовательскую сессию в базе."""
        self.db.execute(
            "INSERT INTO sessions(session_id, user_login, role, created_at, expires_at, ip_address) "
            "VALUES(?,?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET "
            "user_login=excluded.user_login, role=excluded.role, "
            "expires_at=excluded.expires_at, ip_address=excluded.ip_address",
            (session_id, user_login, role, int(time.time()), expires_at, ip_address),
        )
        self.db.commit()

    def get_session(self, session_id: str) -> dict[str, Any] | None:
        """Возвращает сессию, если она существует и не истекла."""
        now = int(time.time())
        row = self.db.execute(
            "SELECT session_id, user_login, role, created_at, expires_at, ip_address "
            "FROM sessions WHERE session_id=? AND expires_at > ?",
            (session_id, now),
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

    # ---------- пользователи, зарегистрированные самостоятельно (10.12b) ----------
    # full_name — ПДн: наружу отдаёт только list_users() (для встроенного администратора), логин и хэш
    # в список не попадают; get_user_by_login() нужен входу и отдаёт хэш только внутрь процесса.
    def create_user(self, full_name: str, full_name_key: str, login: str, password_hash: str) -> int:
        """Создаёт учётную запись без роли. Повтор логина или ФИО — UserExistsError (какое поле — в .field)."""
        try:
            cur = self.db.execute(
                "INSERT INTO users(full_name, full_name_key, login, password_hash, role, disabled, created_at) "
                "VALUES(?,?,?,?,NULL,0,?)",
                (full_name, full_name_key, login, password_hash, int(time.time())),
            )
            self.db.commit()
        except sqlite3.IntegrityError as exc:
            self.db.rollback()
            text = str(exc)
            if "users.login" in text:
                raise UserExistsError("login") from None
            if "users.full_name_key" in text:
                raise UserExistsError("full_name") from None
            raise
        return int(cur.lastrowid or 0)

    def get_user_by_login(self, login: str) -> dict[str, Any] | None:
        row = self.db.execute(
            "SELECT id, login, password_hash, role, disabled FROM users WHERE login=?", (login,)
        ).fetchone()
        return dict(row) if row else None

    def get_user(self, user_id: int) -> dict[str, Any] | None:
        """Учётная запись без логина и хэша: id, full_name, role, disabled, created_at."""
        row = self.db.execute(
            "SELECT id, full_name, role, disabled, created_at FROM users WHERE id=?", (user_id,)
        ).fetchone()
        return dict(row) if row else None

    def full_name_taken(self, full_name_key: str) -> bool:
        return self.db.execute("SELECT 1 FROM users WHERE full_name_key=?", (full_name_key,)).fetchone() is not None

    def login_taken(self, login: str) -> bool:
        return self.db.execute("SELECT 1 FROM users WHERE login=?", (login,)).fetchone() is not None

    def list_users(self) -> list[dict[str, Any]]:
        """Все учётные записи без логина и хэша; порядок задаёт вызывающий (сортировка кириллицы — в коде)."""
        rows = self.db.execute("SELECT id, full_name, role, disabled, created_at FROM users").fetchall()
        return [dict(r) for r in rows]

    def count_pending_users(self) -> int:
        row = self.db.execute("SELECT COUNT(*) AS n FROM users WHERE role IS NULL").fetchone()
        return int(row["n"])

    def update_user_access(self, user_id: int, role: str | None, disabled: bool, drop_sessions: bool) -> bool:
        """Задаёт роль и признак отключения; при drop_sessions в той же транзакции удаляет сессии пользователя."""
        user = self.db.execute("SELECT login FROM users WHERE id=?", (user_id,)).fetchone()
        if not user:
            return False
        self.db.execute("UPDATE users SET role=?, disabled=? WHERE id=?", (role, 1 if disabled else 0, user_id))
        if drop_sessions:
            self.db.execute("DELETE FROM sessions WHERE user_login=?", (user["login"],))
        self.db.commit()
        return True

    def delete_user(self, user_id: int) -> bool:
        """Удаляет учётную запись и её сессии."""
        user = self.db.execute("SELECT login FROM users WHERE id=?", (user_id,)).fetchone()
        if not user:
            return False
        self.db.execute("DELETE FROM sessions WHERE user_login=?", (user["login"],))
        self.db.execute("DELETE FROM users WHERE id=?", (user_id,))
        self.db.commit()
        return True

    def count_sessions_of(self, login: str) -> int:
        row = self.db.execute("SELECT COUNT(*) AS n FROM sessions WHERE user_login=?", (login,)).fetchone()
        return int(row["n"])

    # ---------- сервисные коды панелей домофонии (10.12c) ----------
    # Значения кодов — СЕКРЕТ: наружу отдаём только администратору (см. API/UI).
    def upsert_service_codes(
        self, panel_id: str, site: str, entrance: str, host: str, codes: dict[str, Any], source: str, updated_by: str
    ) -> None:
        """Сохраняет коды панели (одна строка на панель)."""
        import json as _json

        self.db.execute(
            "INSERT INTO service_codes(panel_id,site,entrance,host,codes_json,updated_at,updated_by,source) "
            "VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(panel_id) DO UPDATE SET "
            "site=excluded.site, entrance=excluded.entrance, host=excluded.host, "
            "codes_json=excluded.codes_json, updated_at=excluded.updated_at, "
            "updated_by=excluded.updated_by, source=excluded.source",
            (
                panel_id,
                site,
                entrance,
                host,
                _json.dumps(codes, ensure_ascii=False),
                int(time.time()),
                updated_by,
                source,
            ),
        )
        self.db.commit()

    def list_service_codes(self) -> list[dict[str, Any]]:
        """Все сохранённые сервисные коды (с раскодированием JSON)."""
        import json as _json

        rows = self.db.execute(
            "SELECT panel_id, site, entrance, host, codes_json, updated_at, updated_by, source "
            "FROM service_codes ORDER BY site, entrance"
        ).fetchall()
        out = []
        for r in rows:
            item = dict(r)
            try:
                item["codes"] = _json.loads(item.pop("codes_json") or "{}")
            except Exception:
                item["codes"] = {}
                item.pop("codes_json", None)
            out.append(item)
        return out

    def get_service_codes(self, panel_id: str) -> dict[str, Any] | None:
        import json as _json

        row = self.db.execute(
            "SELECT panel_id, site, entrance, host, codes_json, updated_at, updated_by, source "
            "FROM service_codes WHERE panel_id=?",
            (panel_id,),
        ).fetchone()
        if not row:
            return None
        item = dict(row)
        try:
            item["codes"] = _json.loads(item.pop("codes_json") or "{}")
        except Exception:
            item["codes"] = {}
            item.pop("codes_json", None)
        return item

    def delete_service_codes(self, panel_id: str) -> bool:
        cur = self.db.execute("DELETE FROM service_codes WHERE panel_id=?", (panel_id,))
        self.db.commit()
        return cur.rowcount > 0

    # ---------- метки Mifare панелей домофонии (10.12d) ----------
    def upsert_mifare_cards(
        self, panel_id: str, site: str, entrance: str, host: str, cards: list[Any], source: str, updated_by: str
    ) -> None:
        """Сохраняет метки панели (одна строка на панель)."""
        import json as _json

        self.db.execute(
            "INSERT INTO mifare_cards(panel_id,site,entrance,host,cards_json,count,updated_at,updated_by,source) "
            "VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(panel_id) DO UPDATE SET "
            "site=excluded.site, entrance=excluded.entrance, host=excluded.host, "
            "cards_json=excluded.cards_json, count=excluded.count, updated_at=excluded.updated_at, "
            "updated_by=excluded.updated_by, source=excluded.source",
            (
                panel_id,
                site,
                entrance,
                host,
                _json.dumps(cards, ensure_ascii=False),
                len(cards),
                int(time.time()),
                updated_by,
                source,
            ),
        )
        self.db.commit()

    def list_mifare_cards(self) -> list[dict[str, Any]]:
        import json as _json

        rows = self.db.execute(
            "SELECT panel_id, site, entrance, host, cards_json, count, updated_at, updated_by, source "
            "FROM mifare_cards ORDER BY site, entrance"
        ).fetchall()
        out = []
        for r in rows:
            item = dict(r)
            try:
                item["cards"] = _json.loads(item.pop("cards_json") or "[]")
            except Exception:
                item["cards"] = []
                item.pop("cards_json", None)
            out.append(item)
        return out

    def get_mifare_cards(self, panel_id: str) -> dict[str, Any] | None:
        import json as _json

        row = self.db.execute(
            "SELECT panel_id, site, entrance, host, cards_json, count, updated_at, updated_by, source "
            "FROM mifare_cards WHERE panel_id=?",
            (panel_id,),
        ).fetchone()
        if not row:
            return None
        item = dict(row)
        try:
            item["cards"] = _json.loads(item.pop("cards_json") or "[]")
        except Exception:
            item["cards"] = []
            item.pop("cards_json", None)
        return item

    def delete_mifare_cards(self, panel_id: str) -> bool:
        cur = self.db.execute("DELETE FROM mifare_cards WHERE panel_id=?", (panel_id,))
        self.db.commit()
        return cur.rowcount > 0

    def prune_mifare_cards(self, keep_panel_ids: list[str]) -> int:
        """Удаляет записи панелей, которых нет в keep_panel_ids (устаревшие адреса
        после смены IP по DHCP сменили panel_id). Возвращает число удалённых."""
        keep = [str(x) for x in (keep_panel_ids or []) if str(x)]
        if not keep:
            return 0
        marks = ",".join("?" for _ in keep)
        cur = self.db.execute(
            f"DELETE FROM mifare_cards WHERE panel_id NOT IN ({marks})", tuple(keep))
        self.db.commit()
        return cur.rowcount or 0

    # ---------- события домофонии (логи панелей Beward) ----------
    def upsert_ic_events(self, events: list[dict[str, Any]]) -> int:
        """Сохраняет события панелей, игнорируя дубли (panel_id, ts, text).

        Возвращает число реально добавленных записей.
        """
        if not events:
            return 0
        before = self.db.execute("SELECT COUNT(*) FROM ic_events").fetchone()[0]
        now = dt.datetime.now(dt.UTC).isoformat(timespec="seconds")
        self.db.executemany(
            "INSERT OR IGNORE INTO ic_events"
            "(panel_id,site,entrance,host,ts,level,category,text,loaded_at) "
            "VALUES(?,?,?,?,?,?,?,?,?)",
            [
                (e.get("panel_id", ""), e.get("site", ""), e.get("entrance", ""), e.get("host", ""),
                 str(e.get("ts", "")), e.get("level", ""), e.get("category", "other"),
                 e.get("text", ""), now)
                for e in events
            ],
        )
        self.db.commit()
        after = self.db.execute("SELECT COUNT(*) FROM ic_events").fetchone()[0]
        return after - before

    def list_ic_events(self, *, panel_id: str = "", category: str = "",
                       site: str = "", entrance: str = "", date_from: str = "",
                       date_to: str = "", query: str = "", ack: str = "",
                       limit: int = 500) -> list[dict[str, Any]]:
        """События с фильтрами (объект, подъезд, категория, период, поиск, подтверждение)."""
        conds: list[str] = []
        args: list[Any] = []
        if panel_id:
            conds.append("panel_id=?"); args.append(panel_id)
        if site:
            conds.append("site=?"); args.append(site)
        if entrance:
            conds.append("entrance=?"); args.append(entrance)
        if category:
            conds.append("category=?"); args.append(category)
        if date_from:
            conds.append("ts>=?"); args.append(date_from)
        if date_to:
            conds.append("ts<=?"); args.append(date_to)
        if query:
            conds.append("text LIKE ?"); args.append(f"%{query}%")
        if ack == "no":
            conds.append("COALESCE(ack,0)=0")
        elif ack == "yes":
            conds.append("COALESCE(ack,0)=1")
        where = ("WHERE " + " AND ".join(conds)) if conds else ""
        args.append(int(limit))
        rows = self.db.execute(
            f"SELECT * FROM ic_events {where} ORDER BY ts DESC LIMIT ?", tuple(args)
        ).fetchall()
        return [dict(r) for r in rows]

    def count_ic_events(self) -> dict[str, int]:
        """Число событий по категориям + всего (для KPI)."""
        rows = self.db.execute(
            "SELECT category, COUNT(*) n FROM ic_events GROUP BY category"
        ).fetchall()
        out = {r["category"]: r["n"] for r in rows}
        out["total"] = sum(out.values())
        return out

    def ack_ic_events(self, ids: list[int], who: str = "") -> int:
        """Подтверждает события по id."""
        if not ids:
            return 0
        now = dt.datetime.now(dt.UTC).isoformat(timespec="seconds")
        marks = ",".join("?" for _ in ids)
        cur = self.db.execute(
            f"UPDATE ic_events SET ack=1, ack_by=?, ack_at=? WHERE id IN ({marks})",
            (who, now, *ids),
        )
        self.db.commit()
        return cur.rowcount or 0

    # ---------- заявки домофонии (автодобавление лиц) ----------
    def upsert_ic_deal(self, d: dict[str, Any]) -> None:
        """Сохраняет/обновляет заявку домофонии (не затирает итоговый статус)."""
        existing = self.db.execute(
            "SELECT stage_id, status, moved_won, face_added, fio, phone, has_photo FROM ic_deals WHERE deal_id=?",
            (d["deal_id"],),
        ).fetchone()
        stage = d.get("stage_id", "")
        status = d.get("status", "new")
        moved_won = int(existing["moved_won"] or 0) if existing else 0
        face_added = int(existing["face_added"] or 0) if existing else 0
        if (
            existing
            and existing["stage_id"] == stage
            and existing["status"] in ("done", "error", "review", "processing", "skip")
        ):
            status = existing["status"]
        fio = d.get("fio") or (existing["fio"] if existing else "") or ""
        phone = d.get("phone") or (existing["phone"] if existing else "") or ""
        has_photo = 1 if d.get("photo") else (existing["has_photo"] if existing else 0)
        queued = 1 if status == "new" else 0
        panel = d.get("panel_id", "")
        pname = d.get("panel_name", "")
        if not pname and panel:
            try:
                from devices import by_id  # type: ignore[import-not-found]  # каталог intercom/ в sys.path

                dev = by_id(panel)
                pname = dev.get("site", "") if dev else ""
            except Exception:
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
            (
                d["deal_id"],
                int(time.time()),
                stage,
                d.get("category_id", 0),
                fio,
                phone,
                d.get("city", ""),
                d.get("street", ""),
                d.get("house", ""),
                d.get("entrance", ""),
                d.get("flat", ""),
                d.get("address", ""),
                panel,
                pname,
                has_photo,
                status,
                queued,
                moved_won,
                face_added,
                d.get("title", ""),
                d.get("note", ""),
            ),
        )
        self.db.commit()

    def ic_deal_flags(self, deal_id: int) -> dict[str, int]:
        try:
            row = self.db.execute(
                "SELECT moved_won, face_added, code_sent FROM ic_deals WHERE deal_id=?",
                (deal_id,),
            ).fetchone()
        except Exception:
            row = self.db.execute(
                "SELECT moved_won, face_added FROM ic_deals WHERE deal_id=?", (deal_id,)
            ).fetchone()
        return {
            "moved_won": int(row["moved_won"] or 0) if row else 0,
            "face_added": int(row["face_added"] or 0) if row else 0,
            "code_sent": (int(row["code_sent"] or 0) if row and "code_sent" in row.keys() else 0),
        }

    def set_ic_deal_status(self, deal_id: int, status: str) -> None:
        cur = self.db.execute("UPDATE ic_deals SET status=? WHERE deal_id=?", (status, deal_id))
        if cur.rowcount == 0:
            self.db.execute(
                "INSERT INTO ic_deals(deal_id,ts,category_id,status) VALUES(?,?,?,?)",
                (deal_id, int(time.time()), 0, status),
            )
        self.db.commit()

    def set_ic_deal_processed(
        self, deal_id: int, status: str, moved_won: bool | None = None,
        face_added: bool | None = None, code_sent: bool | None = None,
    ) -> None:
        sets = ["status=?", "queued=0"]
        vals: list[Any] = [status]
        if moved_won is not None:
            sets.append("moved_won=?")
            vals.append(1 if moved_won else 0)
        if face_added is not None:
            sets.append("face_added=?")
            vals.append(1 if face_added else 0)
        if code_sent is not None:
            sets.append("code_sent=?")
            vals.append(1 if code_sent else 0)
        vals.append(deal_id)
        cur = self.db.execute(f"UPDATE ic_deals SET {', '.join(sets)} WHERE deal_id=?", tuple(vals))
        if cur.rowcount == 0:
            self.db.execute(
                "INSERT INTO ic_deals(deal_id,ts,category_id,status,queued) VALUES(?,?,?,?,0)",
                (deal_id, int(time.time()), 0, status),
            )
        self.db.commit()

    def list_ic_deals(self, limit: int = 300) -> list[dict[str, Any]]:
        rows = self.db.execute("SELECT * FROM ic_deals ORDER BY ts DESC LIMIT ?", (limit,)).fetchall()
        return [dict(r) for r in rows]

    def count_ic_deals(self) -> dict[str, int]:
        rows = self.db.execute("SELECT status, COUNT(*) n FROM ic_deals GROUP BY status").fetchall()
        return {r["status"]: r["n"] for r in rows}

    def close(self) -> None:
        conn = getattr(self._local, "conn", None)
        if conn is not None:
            conn.close()
            self._local.conn = None
