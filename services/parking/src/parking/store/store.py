"""
store.py — база сервиса parking (SQLite, стандартная библиотека).

Таблицы — store/migrations/*.sql (применяются при открытии, стандарт §11):
  camera_check        — история проверок камер (пинг + HTTP API);
  plate_snapshot      — последний снимок списка номеров камеры;
  plate_details_cache — детали номеров (Id, Owner, Phone, цвет);
  request_log         — журнал операций с номерами (по заявкам и ручных);
  deals               — прочитанные заявки воронки 1;
  settings            — настройки (режим автодобавления, расписание бэкапов, кэш продаж);
  contact_cache       — кэш контактов Битрикс24;
  app_log             — журнал сервиса для операторов;
  idempotency_keys    — ключи идемпотентности API.

Сессии, аудит и заявки домофонии — в базе панели (services/panel).
"""

from __future__ import annotations

import datetime as dt
import json
import sqlite3
import sys
import threading
import time
from importlib import resources
from pathlib import Path
from typing import Any

from parking.jsonlog import get_current_request_id, log_event, mask_text

# Стадия «заявка в очереди на обработку» (совпадает с domain.rules.NEW_STAGE).
QUEUED_STAGE = "C1:NEW"


def _migrations() -> list[tuple[str, str]]:
    """Миграции пакета по порядку имён: [(версия, SQL)]."""
    files = resources.files("parking.store").joinpath("migrations")
    out = [(f.name.split("_", 1)[0], f.read_text(encoding="utf-8")) for f in files.iterdir() if f.name.endswith(".sql")]
    return sorted(out)


def migrate(db: sqlite3.Connection) -> list[str]:
    """Применяет недостающие миграции, каждую — в своей транзакции. Возвращает применённые версии."""
    db.execute("CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)")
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
    db = sqlite3.connect(path, check_same_thread=False, isolation_level=None)
    db.row_factory = sqlite3.Row
    db.execute("PRAGMA journal_mode=WAL;")
    db.execute("PRAGMA busy_timeout=5000;")
    db.execute("PRAGMA foreign_keys=ON;")
    return db


class Store:
    def __init__(self, path: str | Path) -> None:
        self.db_path = str(path)
        self.db = connect(path)
        # Одно соединение на процесс делят HTTP-потоки и фоновые службы.
        self._lock = threading.RLock()
        migrate(self.db)

    def _exec(self, sql: str, params: tuple[Any, ...] = ()) -> sqlite3.Cursor:
        with self._lock:
            return self.db.execute(sql, params)

    def _one(self, sql: str, params: tuple[Any, ...] = ()) -> sqlite3.Row | None:
        with self._lock:
            row: sqlite3.Row | None = self.db.execute(sql, params).fetchone()
            return row

    def _all(self, sql: str, params: tuple[Any, ...] = ()) -> list[sqlite3.Row]:
        with self._lock:
            return self.db.execute(sql, params).fetchall()

    # ---------- проверки камер ----------
    def add_check(
        self,
        camera_id: str,
        host: str,
        ping_ok: bool,
        ping_ms: float | None,
        http_ok: bool,
        site_version: str = "",
        plates_count: int | None = None,
        error: str = "",
    ) -> None:
        self._exec(
            "INSERT INTO camera_check(camera_id,host,ts,ping_ok,ping_ms,http_ok,"
            "site_version,plates_count,error) VALUES(?,?,?,?,?,?,?,?,?)",
            (camera_id, host, int(time.time()), int(ping_ok), ping_ms, int(http_ok), site_version, plates_count, error),
        )

    def last_check(self, camera_id: str) -> dict[str, Any] | None:
        row = self._one("SELECT * FROM camera_check WHERE camera_id=? ORDER BY ts DESC LIMIT 1", (camera_id,))
        return dict(row) if row else None

    def uptime_pct(self, camera_id: str, hours: int = 24) -> float:
        since = int(time.time()) - hours * 3600
        row = self._one(
            "SELECT COUNT(*) n, SUM(ping_ok) ok FROM camera_check WHERE camera_id=? AND ts>=?", (camera_id, since)
        )
        if not row or not row["n"]:
            return 0.0
        return round(100.0 * float(row["ok"] or 0) / float(row["n"]), 1)

    # ---------- снимок номеров ----------
    def save_plates(self, camera_id: str, plates: list[str]) -> None:
        self._exec(
            "INSERT INTO plate_snapshot(camera_id,ts,plates_json) VALUES(?,?,?) "
            "ON CONFLICT(camera_id) DO UPDATE SET ts=excluded.ts, plates_json=excluded.plates_json",
            (camera_id, int(time.time()), json.dumps(plates, ensure_ascii=False)),
        )

    def get_plates(self, camera_id: str) -> dict[str, Any] | None:
        row = self._one("SELECT ts, plates_json FROM plate_snapshot WHERE camera_id=?", (camera_id,))
        if not row:
            return None
        return {"ts": row["ts"], "plates": json.loads(row["plates_json"])}

    def save_details(self, camera_id: str, details: list[dict[str, Any]]) -> None:
        self._exec(
            "INSERT INTO plate_details_cache(camera_id,ts,details_json) VALUES(?,?,?) "
            "ON CONFLICT(camera_id) DO UPDATE SET ts=excluded.ts, details_json=excluded.details_json",
            (camera_id, int(time.time()), json.dumps(details, ensure_ascii=False)),
        )

    def get_details(self, camera_id: str) -> dict[str, Any] | None:
        row = self._one("SELECT ts, details_json FROM plate_details_cache WHERE camera_id=?", (camera_id,))
        if not row:
            return None
        return {"ts": row["ts"], "details": json.loads(row["details_json"])}

    # ---------- журнал операций ----------
    def add_request(
        self,
        deal_id: int | None,
        camera_id: str,
        park: str,
        op: str,
        plate: str,
        new_plate: str,
        place: str,
        result: str,
        message: str,
        mode: str,
        source: str = "auto",
    ) -> None:
        self._exec(
            "INSERT INTO request_log(ts,deal_id,camera_id,park,op,plate,new_plate,"
            "place,result,message,mode,source) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
            (int(time.time()), deal_id, camera_id, park, op, plate, new_plate, place, result, message, mode, source),
        )

    def list_requests(self, limit: int = 300) -> list[dict[str, Any]]:
        rows = self._all("SELECT * FROM request_log ORDER BY ts DESC LIMIT ?", (limit,))
        return [dict(r) for r in rows]

    def stats(self) -> dict[str, int]:
        row = self._one(
            "SELECT COUNT(*) total, "
            "SUM(CASE WHEN result='ok' THEN 1 ELSE 0 END) ok, "
            "SUM(CASE WHEN result='error' THEN 1 ELSE 0 END) err, "
            "SUM(CASE WHEN result='review' THEN 1 ELSE 0 END) review "
            "FROM request_log",
        )
        if row is None:
            return {"total": 0, "ok": 0, "error": 0, "review": 0}
        return {
            "total": row["total"] or 0,
            "ok": row["ok"] or 0,
            "error": row["err"] or 0,
            "review": row["review"] or 0,
        }

    def plates_total(self) -> int:
        """Номеров во всех снимках камер (для метрики)."""
        rows = self._all("SELECT plates_json FROM plate_snapshot")
        return sum(len(json.loads(r["plates_json"])) for r in rows)

    # ---------- заявки (история) ----------
    def upsert_deal(self, d: dict[str, Any]) -> None:
        """Сохраняет/обновляет заявку.

        Важно: `status` — РЕЗУЛЬТАТ обработки сервисом (его не затирает повторное
        чтение, пока стадия не менялась). `queued` — признак, что заявка СЕЙЧАС
        стоит в очереди C1:NEW (её прогонит автозакрытие). Это разные вещи.
        """
        with self._lock:
            existing = self.db.execute(
                "SELECT stage_id, status, moved_won, fio, phone FROM deals WHERE deal_id=?", (d["deal_id"],)
            ).fetchone()

            stage = d.get("stage_id", "")
            status = d.get("status", "")
            # moved_won = 1 означает, что МЫ уже переводили заявку в C1:WON.
            # Если сделка снова в C1:NEW — значит сотрудник вернул её вручную;
            # письмо жильцу повторно НЕ отправляем (защита от дублей писем).
            moved_won = int(existing["moved_won"] or 0) if existing else 0
            if existing:
                old_stage, old_status = existing["stage_id"], existing["status"]
                same_stage = old_stage == stage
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
                "INSERT INTO deals(deal_id,ts,created_at,stage_id,category_id,op,plate,"
                "new_plate,place,park,camera_id,plates_n,removed_n,title,status,note,"
                "queued,moved_won,fio,phone) "
                "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) "
                "ON CONFLICT(deal_id) DO UPDATE SET ts=excluded.ts, "
                "created_at=COALESCE(NULLIF(excluded.created_at,0), deals.created_at), "
                "stage_id=excluded.stage_id, "
                "category_id=excluded.category_id, op=excluded.op, plate=excluded.plate, "
                "new_plate=excluded.new_plate, place=excluded.place, park=excluded.park, "
                "camera_id=excluded.camera_id, plates_n=excluded.plates_n, "
                "removed_n=excluded.removed_n, title=excluded.title, status=excluded.status, "
                "note=excluded.note, queued=excluded.queued, moved_won=excluded.moved_won, "
                "fio=excluded.fio, phone=excluded.phone",
                (
                    d["deal_id"],
                    int(time.time()),
                    int(d.get("created_at") or 0),
                    stage,
                    d.get("category_id", 0),
                    d.get("op", ""),
                    d.get("plate", ""),
                    d.get("new_plate", ""),
                    d.get("place", ""),
                    d.get("park", ""),
                    d.get("camera_id", ""),
                    d.get("plates_n", 0),
                    d.get("removed_n", 0),
                    d.get("title", ""),
                    status,
                    d.get("note", ""),
                    queued,
                    moved_won,
                    fio,
                    phone,
                ),
            )

    def deal_flags(self, deal_id: int) -> dict[str, int]:
        """Служебные флаги заявки: moved_won (уже переводили в WON?) и won_attempt
        (номер попытки перевода для ключа идемпотентности шлюза)."""
        row = self._one("SELECT moved_won, won_attempt FROM deals WHERE deal_id=?", (deal_id,))
        return {
            "moved_won": int(row["moved_won"] or 0) if row else 0,
            "won_attempt": int(row["won_attempt"] or 1) if row else 1,
        }

    def bump_won_attempt(self, deal_id: int) -> int:
        """Следующая попытка перевода в WON — после неизвестного исхода прежней:
        шлюз хранит ответ 504 под старым ключом, повтор с ним снова вернул бы 504."""
        with self._lock:
            cur = self.db.execute("UPDATE deals SET won_attempt=COALESCE(won_attempt,1)+1 WHERE deal_id=?", (deal_id,))
            if cur.rowcount == 0:
                self.db.execute(
                    "INSERT INTO deals(deal_id,ts,category_id,won_attempt) VALUES(?,?,?,2)",
                    (deal_id, int(time.time()), 0),
                )
        return self.deal_flags(deal_id)["won_attempt"]

    def set_deal_status(self, deal_id: int, status: str) -> None:
        with self._lock:
            cur = self.db.execute("UPDATE deals SET status=? WHERE deal_id=?", (status, deal_id))
            if cur.rowcount == 0:
                # строки ещё нет — создаём минимальную (чтобы статус не потерялся)
                self.db.execute(
                    "INSERT INTO deals(deal_id,ts,category_id,status) VALUES(?,?,?,?)",
                    (deal_id, int(time.time()), 0, status),
                )

    def set_deal_processed(self, deal_id: int, status: str, moved_won: bool | None = None) -> None:
        """Итог обработки: статус + снятие признака очереди.

        `moved_won=True` фиксирует, что мы перевели заявку в C1:WON (письмо жильцу
        отправлено автоматизацией Битрикса) — чтобы не отправить его повторно.
        """
        with self._lock:
            if moved_won is None:
                cur = self.db.execute("UPDATE deals SET status=?, queued=0 WHERE deal_id=?", (status, deal_id))
            else:
                cur = self.db.execute(
                    "UPDATE deals SET status=?, queued=0, moved_won=? WHERE deal_id=?",
                    (status, 1 if moved_won else 0, deal_id),
                )
            if cur.rowcount == 0:
                # строки ещё нет — создаём (важно для флага moved_won: защита от писем)
                self.db.execute(
                    "INSERT INTO deals(deal_id,ts,category_id,status,queued,moved_won) VALUES(?,?,?,?,0,?)",
                    (deal_id, int(time.time()), 0, status, 1 if moved_won else 0),
                )

    def list_deals(self, limit: int = 300, status: str | None = None) -> list[dict[str, Any]]:
        if status:
            rows = self._all("SELECT * FROM deals WHERE status=? ORDER BY ts DESC LIMIT ?", (status, limit))
        else:
            rows = self._all("SELECT * FROM deals ORDER BY ts DESC LIMIT ?", (limit,))
        return [dict(r) for r in rows]

    def count_deals(self) -> dict[str, int]:
        rows = self._all("SELECT status, COUNT(*) n FROM deals GROUP BY status")
        return {r["status"]: r["n"] for r in rows}

    def deals_total(self) -> int:
        row = self._one("SELECT COUNT(*) n FROM deals")
        return int(row["n"]) if row else 0

    # ---------- обратная сверка (reconcile) ----------
    def save_reconcile_run(self, summary: dict[str, Any], findings: list[dict[str, Any]]) -> int:
        """Сохраняет прогон сверки и его расхождения. Возвращает id прогона."""
        with self._lock:
            cur = self.db.execute(
                "INSERT INTO reconcile_run(ts,days,cameras_ok,cameras_err,missing,extra,"
                "stale_owner,color,total,error) VALUES(?,?,?,?,?,?,?,?,?,?)",
                (
                    int(summary.get("ts") or time.time()),
                    int(summary.get("days") or 0),
                    int(summary.get("cameras_ok") or 0),
                    int(summary.get("cameras_err") or 0),
                    int(summary.get("missing") or 0),
                    int(summary.get("extra") or 0),
                    int(summary.get("stale_owner") or 0),
                    int(summary.get("color") or 0),
                    int(summary.get("total") or 0),
                    str(summary.get("error") or ""),
                ),
            )
            run_id = int(cur.lastrowid or 0)
            self.db.executemany(
                "INSERT INTO reconcile_report(run_id,camera_id,kind,plate,deal_id,place,detail) "
                "VALUES(?,?,?,?,?,?,?)",
                [
                    (
                        run_id,
                        f.get("camera_id", ""),
                        f.get("kind", ""),
                        f.get("plate", ""),
                        f.get("deal_id"),
                        f.get("place", ""),
                        f.get("detail", ""),
                    )
                    for f in findings
                ],
            )
        return run_id

    def last_reconcile_run(self) -> dict[str, Any] | None:
        """Последний прогон сверки с его расхождениями (без строк — None)."""
        row = self._one("SELECT * FROM reconcile_run ORDER BY ts DESC, id DESC LIMIT 1")
        if not row:
            return None
        run = dict(row)
        items = self._all(
            "SELECT camera_id,kind,plate,deal_id,place,detail FROM reconcile_report "
            "WHERE run_id=? ORDER BY kind, camera_id, plate",
            (row["id"],),
        )
        run["items"] = [dict(r) for r in items]
        return run

    # ---------- настройки ----------
    def set_setting(self, key: str, value: str) -> None:
        self._exec(
            "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
            (key, value),
        )

    def get_setting(self, key: str, default: str = "") -> str:
        row = self._one("SELECT value FROM settings WHERE key=?", (key,))
        return str(row["value"]) if row else default

    # ---------- причина аварийной остановки ----------
    def set_halt(self, reason: str) -> None:
        """Фиксирует причину автоматической остановки автодобавления."""
        self.set_setting("autosync_halt_reason", reason[:500])
        self.set_setting("autosync_halt_time", dt.datetime.now().isoformat(timespec="seconds"))  # noqa: DTZ005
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
        row = self._one("SELECT ts, fio, phone FROM contact_cache WHERE contact_id=?", (contact_id,))
        if not row:
            return None
        if ttl_hours and (time.time() - (row["ts"] or 0)) > ttl_hours * 3600:
            return None
        return {"fio": row["fio"] or "", "phone": row["phone"] or ""}

    def set_contact_cache(self, contact_id: int, fio: str, phone: str) -> None:
        self._exec(
            "INSERT INTO contact_cache(contact_id,ts,fio,phone) VALUES(?,?,?,?) "
            "ON CONFLICT(contact_id) DO UPDATE SET ts=excluded.ts, fio=excluded.fio, "
            "phone=excluded.phone",
            (contact_id, int(time.time()), fio, phone),
        )

    # ---------- журнал сервиса ----------
    def log(
        self, level: str, source: str, message: str, request_id: str | None = None, **kwargs: Any
    ) -> dict[str, Any]:
        """Пишет запись журнала с маскированием ПДн: в SQLite (для панели) и JSON в stdout (§10.1)."""
        clean_msg = mask_text(message)
        req_id = request_id or get_current_request_id() or None
        self._exec(
            "INSERT INTO app_log(ts,level,source,message) VALUES(?,?,?,?)",
            (int(time.time()), level.lower(), source, clean_msg[:1000]),
        )
        return log_event(
            level=level.upper(),
            msg=clean_msg,
            service="parking",
            subsystem=source,
            request_id=req_id,
            **kwargs,
        )

    def list_log(self, limit: int = 200) -> list[dict[str, Any]]:
        rows = self._all("SELECT * FROM app_log ORDER BY ts DESC LIMIT ?", (limit,))
        return [dict(r) for r in rows]

    # ---------- ключи идемпотентности ----------
    def idempotency_begin(self, caller: str, key: str, request_hash: str) -> tuple[str, int, str]:
        """Занимает ключ. Возвращает (состояние, код, ответ):
        ("new", 0, "") — выполнять; ("done", код, тело) — вернуть сохранённое;
        ("pending", 0, "") — запрос с этим ключом ещё идёт; ("mismatch", 0, "") — ключ с другим телом."""
        now = dt.datetime.now(dt.UTC).isoformat(timespec="seconds").replace("+00:00", "Z")
        with self._lock:
            row = self.db.execute(
                "SELECT request_hash, status_code, response FROM idempotency_keys WHERE caller=? AND key=?",
                (caller, key),
            ).fetchone()
            if row is None:
                self.db.execute(
                    "INSERT INTO idempotency_keys(caller,key,request_hash,created_at) VALUES(?,?,?,?)",
                    (caller, key, request_hash, now),
                )
                return "new", 0, ""
            if row["request_hash"] != request_hash:
                return "mismatch", 0, ""
            if row["status_code"] is None:
                return "pending", 0, ""
            return "done", int(row["status_code"]), str(row["response"] or "")

    def idempotency_finish(self, caller: str, key: str, status_code: int, response: str) -> None:
        self._exec(
            "UPDATE idempotency_keys SET status_code=?, response=? WHERE caller=? AND key=?",
            (status_code, response, caller, key),
        )

    def idempotency_release(self, caller: str, key: str) -> None:
        """Освобождает ключ, если действие не началось (ошибка до обращения наружу)."""
        self._exec("DELETE FROM idempotency_keys WHERE caller=? AND key=? AND status_code IS NULL", (caller, key))

    def idempotency_cleanup(self, older_than_hours: int = 48) -> int:
        """Удаляет ключи старше срока (хранятся не меньше 24 ч, по умолчанию — 48 ч)."""
        edge = (
            (dt.datetime.now(dt.UTC) - dt.timedelta(hours=older_than_hours))
            .isoformat(timespec="seconds")
            .replace("+00:00", "Z")
        )
        cur = self._exec("DELETE FROM idempotency_keys WHERE created_at < ? AND status_code IS NOT NULL", (edge,))
        return cur.rowcount

    def close(self) -> None:
        with self._lock:
            self.db.close()
