#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
video_source.py — данные видео для панели: база video-access (db) или его API (api).

Переключатель VIDEO_DATA_SOURCE=db|api (по умолчанию db). Оба источника отдают
панели один и тот же формат (его ждёт ui.html):

  status()          — {"ok", "service", "online", "daemon_url", "mode", "db_path",
                       "stats": {total, pass, review, fail}, "subsystems": {...}}
  deals(limit, verdict) — [{"deal_id", "mode", "status", "verdict", "reasons",
                       "house_id", "created_at"}], новые сделки (по deal_id) сначала;
                       reasons — коды через запятую, created_at — unixtime, с
  journal(limit)    — [{"deal_id", "step", "state", "result", "mode", "started_at"}],
                       started_at — unixtime, мс
  trigger_cycle(request_id) — {"ok", "message"} (+ "status" при отказе)

db — прежнее чтение SQLite video-access (чужая база, docs/architecture.md §1.3 п. 2;
остаётся на время A/B). api — GET /v1/status, /v1/requests, /v1/requests/{deal_id},
/v1/journal и POST /v1/cycles через clients/python/video_access.

Переменные окружения (api):
    VIDEO_ACCESS_URL             адрес video-access (по умолчанию http://127.0.0.1:8082)
    PANEL_VIDEO_ACCESS_TOKEN     токен панели (у video-access — VIDEO_ACCESS_TOKEN_PANEL) — секрет
    PANEL_VIDEO_ACCESS_TIMEOUT   таймаут запроса, с (по умолчанию 10)
"""

from __future__ import annotations

import datetime
import json
import os
import re
import sqlite3
import sys
from contextlib import closing
from pathlib import Path
import urllib.request
import uuid
from dataclasses import dataclass
from typing import Any

from structured_logger import log_event

ENV_SOURCE = "VIDEO_DATA_SOURCE"
SOURCES = ("db", "api")
ENV_URL = "VIDEO_ACCESS_URL"
ENV_TOKEN = "PANEL_VIDEO_ACCESS_TOKEN"
ENV_TIMEOUT = "PANEL_VIDEO_ACCESS_TIMEOUT"
DEFAULT_URL = "http://127.0.0.1:8082"
DEFAULT_TIMEOUT = 10.0

# Страница списков API video-access (максимум контракта).
API_PAGE = 500

HERE = os.path.dirname(os.path.abspath(__file__))
# services/parking/dashboard → services/video-access
_VIDEO_DIR = os.path.abspath(os.path.join(HERE, "..", "..", "video-access"))
_CLIENT_DIR = os.path.abspath(os.path.join(HERE, "..", "..", "..", "clients", "python", "video_access"))

_EPOCH = datetime.datetime(1970, 1, 1, tzinfo=datetime.timezone.utc)


class VideoSourceConfigError(Exception):
    """Источник данных видео настроен неверно. Текст без значений секретов."""


def source() -> str:
    """VIDEO_DATA_SOURCE: db (по умолчанию) или api."""
    value = os.environ.get(ENV_SOURCE, "").strip().lower() or "db"
    if value not in SOURCES:
        raise VideoSourceConfigError(f"{ENV_SOURCE}: ожидается db или api")
    return value


def video_url() -> str:
    return (os.environ.get(ENV_URL, "").strip() or DEFAULT_URL).rstrip("/")


# ---------------------------------------------------------------------------
# db — прямое чтение SQLite video-access (прежнее поведение панели)
# ---------------------------------------------------------------------------
def _connect_ro(path: str) -> sqlite3.Connection:
    """Чужая база — только на чтение (без создания -wal/-shm и без записи)."""
    return sqlite3.connect(f"{Path(path).resolve().as_uri()}?mode=ro", uri=True)


class VideoDbSource:
    """Чтение базы video-access напрямую (режим db)."""

    name = "db"

    def __init__(self, video_db: str | None = None, shadow_db: str | None = None) -> None:
        self.video_db = video_db or os.path.join(_VIDEO_DIR, "data", "ipeye-access.db")
        self.shadow_db = shadow_db or os.path.join(_VIDEO_DIR, "out", "shadow-step6.db")

    def _active_db(self) -> str | None:
        if os.path.isfile(self.video_db):
            try:
                with closing(_connect_ro(self.video_db)) as conn:
                    if conn.execute("SELECT COUNT(*) FROM requests").fetchone()[0] > 0:
                        return self.video_db
            except sqlite3.Error:
                pass
        if os.path.isfile(self.shadow_db):
            return self.shadow_db
        return self.video_db if os.path.isfile(self.video_db) else None

    def status(self) -> dict:
        url = video_url()
        daemon_online = False
        daemon_info: dict = {}
        try:
            req = urllib.request.Request(f"{url}/healthz", headers={"User-Agent": "OneDashboard/1.0"})
            with urllib.request.urlopen(req, timeout=1.5) as resp:  # noqa: S310 — адрес из конфига
                if resp.status == 200:
                    daemon_online = True
                    daemon_info = json.loads(resp.read().decode("utf-8"))
        except (OSError, ValueError):
            daemon_online = False

        active_db = self._active_db()
        stats = {"total": 0, "pass": 0, "review": 0, "fail": 0}
        if active_db and os.path.isfile(active_db):
            try:
                with closing(_connect_ro(active_db)) as conn:
                    cur = conn.cursor()
                    cur.execute("SELECT COUNT(*) FROM requests")
                    stats["total"] = cur.fetchone()[0]
                    cur.execute("SELECT COUNT(*) FROM requests WHERE verdict='PASS'")
                    stats["pass"] = cur.fetchone()[0]
                    cur.execute("SELECT COUNT(*) FROM requests WHERE verdict='REVIEW'")
                    stats["review"] = cur.fetchone()[0]
                    stats["fail"] = max(0, stats["total"] - stats["pass"] - stats["review"])
            except sqlite3.Error:
                pass

        return {
            "ok": True,
            "service": "video-access",
            "online": daemon_online,
            "daemon_url": url,
            "mode": daemon_info.get("mode", "shadow"),
            "db_path": active_db or "не найдена",
            "stats": stats,
            "subsystems": {
                "daemon": {
                    "name": "Go Служба (video-access)",
                    "ok": daemon_online,
                    "info": ("порт 8082 активен" if daemon_online
                             else "служба не запущена (данные из локального хранилища)"),
                },
                "bitrix": {
                    "name": "Битрикс24 CRM (видео-воронка)",
                    "ok": True,
                    "info": daemon_info.get("bitrix", {}).get("info", "вебхук сконфигурирован"),
                },
                "ocr": {
                    "name": "OCR Движок (ЕГРН / Паспорт)",
                    "ok": True,
                    "info": daemon_info.get("ocr", {}).get("info", "RussianDocs / PaddleOCR (порт 8011)"),
                },
                "ipeye": {
                    "name": "Облако IPEYE (шлюз ЛК)",
                    "ok": True,
                    "info": daemon_info.get("ipeye", {}).get("info", "создание псевдопользователей"),
                },
                "database": {
                    "name": "SQLite Хранилище (Go)",
                    "ok": active_db is not None,
                    "info": f"заявок в БД: {stats['total']}",
                },
            },
        }

    def deals(self, limit: int = 200, verdict: str | None = None) -> list[dict]:
        active_db = self._active_db()
        if not active_db or not os.path.isfile(active_db):
            return []
        out = []
        try:
            with closing(_connect_ro(active_db)) as conn:
                conn.row_factory = sqlite3.Row
                query = "SELECT deal_id, mode, status, verdict, reasons, house_id, created_at FROM requests"
                params: list[Any] = []
                if verdict:
                    query += " WHERE verdict=?"
                    params.append(verdict)
                query += " ORDER BY deal_id DESC LIMIT ?"
                params.append(limit)
                for r in conn.execute(query, params).fetchall():
                    ts = r["created_at"]
                    created_sec = ts // 1000 if ts and ts > 10000000000 else ts
                    out.append({
                        "deal_id": r["deal_id"],
                        "mode": r["mode"],
                        "status": r["status"],
                        "verdict": r["verdict"] or "REVIEW",
                        "reasons": r["reasons"] or "—",
                        "house_id": r["house_id"] or "—",
                        "created_at": created_sec,
                    })
        except sqlite3.Error as exc:
            log_event("WARN", f"чтение заявок видео из базы: {exc}", subsystem="video")
        return out

    def journal(self, limit: int = 100) -> list[dict]:
        active_db = self._active_db()
        if not active_db or not os.path.isfile(active_db):
            return []
        out = []
        try:
            with closing(_connect_ro(active_db)) as conn:
                conn.row_factory = sqlite3.Row
                rows = conn.execute(
                    "SELECT deal_id, step, state, result, mode, started_at FROM actions "
                    "ORDER BY rowid DESC LIMIT ?", (limit,)).fetchall()
                for r in rows:
                    out.append({
                        "deal_id": r["deal_id"],
                        "step": r["step"],
                        "state": r["state"],
                        "result": r["result"],
                        "mode": r["mode"],
                        "started_at": r["started_at"],
                    })
        except sqlite3.Error:
            pass
        return out

    def request(self, deal_id: int) -> dict | None:
        """Заявка и журнал по ней (для сверки с GET /v1/requests/{deal_id})."""
        deal = next((d for d in self.deals(limit=1_000_000) if d["deal_id"] == deal_id), None)
        if deal is None:
            return None
        deal["journal"] = [j for j in self.journal(limit=1_000_000) if j["deal_id"] == deal_id]
        return deal

    def trigger_cycle(self, request_id: str) -> dict:
        return {"ok": True, "message": "Цикл видеосинхронизации инициирован"}


# ---------------------------------------------------------------------------
# api — API video-access (api/video-access.v1.yaml)
# ---------------------------------------------------------------------------
@dataclass(frozen=True, slots=True)
class VideoApiConfig:
    url: str
    token: str
    timeout: float

    @classmethod
    def from_env(cls) -> VideoApiConfig:
        url = video_url()
        if not url.startswith(("http://", "https://")):
            raise VideoSourceConfigError(f"{ENV_URL}: ожидается адрес http:// или https://")
        token = os.environ.get(ENV_TOKEN, "").strip()
        if not token:
            raise VideoSourceConfigError(
                f"{ENV_SOURCE}=api: не задан {ENV_TOKEN} (у video-access — VIDEO_ACCESS_TOKEN_PANEL)")
        raw = os.environ.get(ENV_TIMEOUT, "").strip()
        try:
            timeout = float(raw) if raw else DEFAULT_TIMEOUT
        except ValueError:
            raise VideoSourceConfigError(f"{ENV_TIMEOUT}: ожидается число секунд") from None
        if timeout <= 0:
            raise VideoSourceConfigError(f"{ENV_TIMEOUT}: ожидается положительное число секунд")
        return cls(url=url, token=token, timeout=timeout)


def _load_generated() -> Any:
    """Пакет video_access: установленный или из clients/python/video_access."""
    try:
        import video_access
        return video_access
    except ImportError:
        pass
    if os.path.isdir(_CLIENT_DIR) and _CLIENT_DIR not in sys.path:
        sys.path.insert(0, _CLIENT_DIR)
    try:
        import video_access
    except ImportError as exc:
        raise VideoSourceConfigError(
            f"{ENV_SOURCE}=api: не загружается клиент clients/python/video_access "
            f"({exc.name or exc}); нужны пакеты httpx и attrs") from None
    return video_access


class VideoApiError(Exception):
    """video-access недоступен (status 0) или ответил ошибкой. Текст без ПДн и секретов."""

    def __init__(self, message: str, status: int = 0) -> None:
        super().__init__(message)
        self.status = status


def _uuid_or_unset(request_id: str | None) -> Any:
    """X-Request-ID для video-access: только UUID, строкой (сгенерированный клиент кладёт
    значение в заголовок как есть, а httpx принимает только str/bytes)."""
    from video_access.types import UNSET
    try:
        return str(uuid.UUID(request_id or ""))
    except ValueError:
        return UNSET


def _current_request_id() -> str:
    try:
        from structured_logger import get_current_request_id
        return get_current_request_id() or ""
    except ImportError:
        return ""


def _unix_s(t: datetime.datetime) -> int:
    return (t - _EPOCH) // datetime.timedelta(seconds=1)


def _unix_ms(t: datetime.datetime) -> int:
    return (t - _EPOCH) // datetime.timedelta(milliseconds=1)


def _opt(v: Any) -> Any:
    from video_access.types import Unset
    return None if isinstance(v, Unset) else v


def _enum(v: Any) -> Any:
    v = _opt(v)
    return getattr(v, "value", v)


_KEY_UNSAFE = re.compile(r"[^A-Za-z0-9_.-]")


def cycle_idempotency_key(request_id: str) -> str:
    """Ключ POST /v1/cycles: panel:cycle:<X-Request-ID запроса панели>:start (повтор того же
    запроса панели не ставит второй цикл)."""
    rid = _KEY_UNSAFE.sub("-", request_id or "")[:120] or uuid.uuid4().hex
    return f"panel:cycle:{rid}:start"


class VideoApiSource:
    """Данные видео из API video-access (режим api)."""

    name = "api"

    def __init__(self, cfg: VideoApiConfig, http_client: Any = None) -> None:
        gen = _load_generated()
        import httpx

        self.cfg = cfg
        self.client = http_client or gen.AuthenticatedClient(
            base_url=cfg.url, token=cfg.token, timeout=httpx.Timeout(cfg.timeout))

    def _call(self, op: str, fn: Any) -> Any:
        import httpx

        try:
            resp = fn()
        except httpx.HTTPError as exc:
            raise VideoApiError(f"video-access {op}: недоступен ({type(exc).__name__})") from None
        return resp

    @staticmethod
    def _problem(op: str, resp: Any) -> VideoApiError:
        code = getattr(resp.parsed, "code", None)
        code = code if isinstance(code, str) else f"http_{resp.status_code}"
        return VideoApiError(f"video-access {op}: {resp.status_code} {code}", resp.status_code)

    # ---------- чтение ----------
    def _get_status(self) -> Any:
        from video_access.api.status import get_status
        from video_access.models import ServiceStatus

        resp = self._call("getStatus", lambda: get_status.sync_detailed(
            client=self.client, x_request_id=_uuid_or_unset(_current_request_id())))
        if not isinstance(resp.parsed, ServiceStatus):
            raise self._problem("getStatus", resp)
        return resp.parsed

    def status(self) -> dict:
        try:
            st = self._get_status()
        except VideoApiError as exc:
            log_event("WARN", str(exc), subsystem="video")
            st = None
        by_status = st.requests_by_status.additional_properties if st else {}
        by_verdict = st.requests_by_verdict.additional_properties if st else {}
        total = int(sum(by_status.values()))
        passed = int(by_verdict.get("PASS", 0))
        review = int(by_verdict.get("REVIEW", 0))
        stats = {"total": total, "pass": passed, "review": review,
                 "fail": max(0, total - passed - review)}
        deps = {_enum(d.name): d for d in (st.dependencies if st else [])}

        def dep(name: str, title: str, fallback: str) -> dict:
            d = deps.get(name)
            if d is None:
                return {"name": title, "ok": False, "info": fallback}
            info = _opt(d.detail) or ("готов" if d.ok else "не готов")
            return {"name": title, "ok": bool(d.ok), "info": info}

        online = st is not None
        return {
            "ok": True,
            "service": "video-access",
            "online": online,
            "daemon_url": self.cfg.url,
            "mode": _enum(st.mode) if st else "shadow",
            "db_path": "через API video-access",
            "stats": stats,
            "deploy_role": _enum(st.deploy_role) if st else None,
            "subsystems": {
                "daemon": {
                    "name": "Go Служба (video-access)",
                    "ok": online,
                    "info": "API /v1/status отвечает" if online else "API video-access недоступен",
                },
                "bitrix": dep("bitrix-gateway", "Битрикс24 CRM (через bitrix-gateway)", "нет данных"),
                "ocr": dep("documents", "OCR Движок (сервис documents)", "нет данных"),
                "ipeye": dep("ipeye-gateway", "Облако IPEYE (ipeye-gateway)", "нет данных"),
                "database": dep("db", "SQLite Хранилище (video-access)", "нет данных"),
            },
        }

    def _list_all_requests(self, verdict: str | None) -> list[Any]:
        from video_access.api.requests import list_requests
        from video_access.models import AccessRequestList, Verdict
        from video_access.types import UNSET

        verdict_arg = Verdict(verdict) if verdict else UNSET
        items: list[Any] = []
        cursor: Any = UNSET
        rid = _uuid_or_unset(_current_request_id())
        while True:
            resp = self._call("listRequests", lambda c=cursor: list_requests.sync_detailed(
                client=self.client, verdict=verdict_arg, cursor=c, limit=API_PAGE, x_request_id=rid))
            if not isinstance(resp.parsed, AccessRequestList):
                raise self._problem("listRequests", resp)
            items.extend(resp.parsed.items)
            nxt = _opt(resp.parsed.next_cursor)
            if not nxt:
                return items
            cursor = nxt

    @staticmethod
    def _deal_row(r: Any) -> dict:
        reasons = ",".join(r.reasons)
        return {
            "deal_id": r.deal_id,
            "mode": _enum(r.mode),
            "status": _enum(r.status),
            "verdict": _enum(r.verdict) or "REVIEW",
            "reasons": reasons or "—",
            "house_id": _opt(r.house_id) or "—",
            "created_at": _unix_s(r.created_at),
        }

    def deals(self, limit: int = 200, verdict: str | None = None) -> list[dict]:
        if verdict and verdict not in ("PASS", "REVIEW"):
            return []  # других вердиктов у video-access нет (в режиме db — тоже пусто)
        try:
            items = self._list_all_requests(verdict)
        except VideoApiError as exc:
            log_event("WARN", str(exc), subsystem="video")
            return []
        rows = sorted((self._deal_row(r) for r in items), key=lambda d: d["deal_id"], reverse=True)
        return rows[:limit]

    @staticmethod
    def _journal_row(e: Any) -> dict:
        return {
            "deal_id": e.deal_id,
            "step": e.step,
            "state": _enum(e.state),
            "result": _opt(e.result) or "",
            "mode": _enum(e.mode),
            "started_at": _unix_ms(e.started_at),
        }

    def journal(self, limit: int = 100) -> list[dict]:
        from video_access.api.requests import list_journal
        from video_access.models import JournalEntryList

        size = max(1, min(int(limit), API_PAGE))
        try:
            resp = self._call("listJournal", lambda: list_journal.sync_detailed(
                client=self.client, limit=size, x_request_id=_uuid_or_unset(_current_request_id())))
            if not isinstance(resp.parsed, JournalEntryList):
                raise self._problem("listJournal", resp)
        except VideoApiError as exc:
            log_event("WARN", str(exc), subsystem="video")
            return []
        return [self._journal_row(e) for e in resp.parsed.items]

    def request(self, deal_id: int) -> dict | None:
        """Заявка и журнал по ней (GET /v1/requests/{deal_id}); нет заявки — None."""
        from video_access.api.requests import get_request
        from video_access.models import AccessRequestDetail

        resp = self._call("getRequest", lambda: get_request.sync_detailed(
            int(deal_id), client=self.client, x_request_id=_uuid_or_unset(_current_request_id())))
        if resp.status_code == 404:
            return None
        if not isinstance(resp.parsed, AccessRequestDetail):
            raise self._problem("getRequest", resp)
        row = self._deal_row(resp.parsed)
        row["journal"] = [self._journal_row(e) for e in resp.parsed.journal]
        return row

    # ---------- действие ----------
    def trigger_cycle(self, request_id: str) -> dict:
        """POST /v1/cycles: 202 — цикл поставлен; 409 — уже идёт или поставлен."""
        from video_access.api.status import start_cycle
        from video_access.models import CycleAccepted

        key = cycle_idempotency_key(request_id)
        try:
            resp = self._call("startCycle", lambda: start_cycle.sync_detailed(
                client=self.client, idempotency_key=key, x_request_id=_uuid_or_unset(request_id)))
        except VideoApiError as exc:
            return {"ok": False, "status": 502, "code": "upstream_unavailable", "message": str(exc)}
        if isinstance(resp.parsed, CycleAccepted):
            return {"ok": True, "message": "Цикл поставлен в очередь video-access",
                    "queued_at": resp.parsed.queued_at.isoformat()}
        if resp.status_code == 409:
            return {"ok": False, "status": 409, "code": "conflict",
                    "message": "Цикл video-access уже идёт или уже поставлен"}
        err = self._problem("startCycle", resp)
        return {"ok": False, "status": 502, "code": "upstream_unavailable", "message": str(err)}

    # ---------- проверка при старте ----------
    def probe(self) -> tuple[str, str]:
        """("", "") — токен принят; ("error", текст) — ошибка настройки; ("warn", текст) — недоступен."""
        try:
            self._get_status()
        except VideoApiError as exc:
            if exc.status == 401:
                return "error", (f"video-access отклонил {ENV_TOKEN} (401): у video-access не задан "
                                 f"VIDEO_ACCESS_TOKEN_PANEL или значения различаются")
            return "warn", str(exc)
        return "", ""


def make_source() -> VideoDbSource | VideoApiSource:
    """Источник данных видео по VIDEO_DATA_SOURCE."""
    if source() == "api":
        return VideoApiSource(VideoApiConfig.from_env())
    return VideoDbSource()


def check_config(probe: bool = True) -> tuple[list[str], list[str]]:
    """(ошибки, предупреждения) источника данных видео для проверки при старте панели."""
    try:
        src = make_source()
    except VideoSourceConfigError as exc:
        return [str(exc)], []
    if probe and isinstance(src, VideoApiSource):
        level, text = src.probe()
        if level == "error":
            return [text], []
        if level == "warn":
            return [], [text]
    return [], []
