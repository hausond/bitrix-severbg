"""video_source.py — интеграция панели с сервисом видеонаблюдения video-access через REST API.

Только режим API (docs/engineering-standards.md §1.3: прямое чтение базы исключено в 10.7b).
Клиент генерируется из api/video-access.v1.yaml (clients/python/video_access).
"""

from __future__ import annotations

import datetime
import os
import re
import sys
import uuid
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from panel.jsonlog import get_current_request_id, log_event

ENV_URL = "VIDEO_ACCESS_URL"
ENV_TOKEN = "PANEL_VIDEO_ACCESS_TOKEN"
ENV_TIMEOUT = "PANEL_VIDEO_ACCESS_TIMEOUT"
DEFAULT_URL = "http://127.0.0.1:8082"
DEFAULT_TIMEOUT = 10.0

API_PAGE = 500
# Предел заявок, собираемых в память за один запрос панели: video-access отдаёт
# страницы «новые сначала» (updated_at DESC), поэтому первые `limit` записей —
# ровно те, что нужны панели. Без него в память тянулась бы вся таблица заявок.
API_MAX_ITEMS = 5000

HERE = Path(__file__).resolve().parent


def _find_repo_root() -> Path | None:
    cur = Path(__file__).resolve()
    for parent in cur.parents:
        if (parent / "api").is_dir() and (parent / "services").is_dir():
            return parent
    return None


REPO_ROOT = _find_repo_root()
CLIENT_DIR = (REPO_ROOT / "clients" / "python" / "video_access") if REPO_ROOT else None

_EPOCH = datetime.datetime(1970, 1, 1, tzinfo=datetime.UTC)
_KEY_UNSAFE = re.compile(r"[^A-Za-z0-9_.-]")


class VideoSourceConfigError(Exception):
    """Источник данных видео настроен неверно. Текст без значений секретов."""


class VideoApiError(Exception):
    """video-access недоступен или ответил ошибкой."""

    def __init__(self, message: str, status: int = 0, code: str = "upstream_unavailable") -> None:
        super().__init__(message)
        self.status = status
        self.code = code


@dataclass(frozen=True, slots=True)
class VideoApiConfig:
    url: str
    token: str
    timeout: float

    @classmethod
    def from_env(cls) -> VideoApiConfig:
        url = (os.environ.get(ENV_URL, "").strip() or DEFAULT_URL).rstrip("/")
        if not url.startswith(("http://", "https://")):
            raise VideoSourceConfigError(f"{ENV_URL}: ожидается адрес http:// или https://")
        token = os.environ.get(ENV_TOKEN, "").strip() or os.environ.get("VIDEO_ACCESS_TOKEN_PANEL", "").strip()
        if not token:
            raise VideoSourceConfigError(f"не задан {ENV_TOKEN} (у video-access — VIDEO_ACCESS_TOKEN_PANEL)")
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
    if CLIENT_DIR and CLIENT_DIR.is_dir() and str(CLIENT_DIR) not in sys.path:
        sys.path.insert(0, str(CLIENT_DIR))
    try:
        import video_access

        return video_access
    except ImportError as exc:
        raise VideoSourceConfigError(
            f"не загружается клиент clients/python/video_access ({exc.name or exc}); нужны пакеты httpx и attrs"
        ) from None


def _uuid_or_unset(request_id: str | None) -> Any:
    from video_access.types import UNSET

    try:
        return str(uuid.UUID(request_id or ""))
    except ValueError:
        return UNSET


def _unix_s(t: datetime.datetime) -> int:
    return int((t - _EPOCH).total_seconds())


def _unix_ms(t: datetime.datetime) -> int:
    return int((t - _EPOCH).total_seconds() * 1000)


def _opt(v: Any) -> Any:
    from video_access.types import Unset

    return None if isinstance(v, Unset) else v


def _enum(v: Any) -> Any:
    v = _opt(v)
    return getattr(v, "value", v)


def cycle_idempotency_key(request_id: str) -> str:
    """Ключ POST /v1/cycles: panel:cycle:<X-Request-ID запроса панели>:start."""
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
            base_url=cfg.url, token=cfg.token, timeout=httpx.Timeout(cfg.timeout)
        )

    def _call(self, op: str, fn: Any) -> Any:
        import httpx

        try:
            resp = fn()
        except httpx.HTTPError as exc:
            raise VideoApiError(
                f"video-access {op}: недоступен ({type(exc).__name__})", 502, "upstream_unavailable"
            ) from None
        return resp

    @staticmethod
    def _problem(op: str, resp: Any) -> VideoApiError:
        code = getattr(resp.parsed, "code", None)
        code_str = code if isinstance(code, str) else f"http_{resp.status_code}"
        detail = getattr(resp.parsed, "detail", "") or f"video-access {op}: {resp.status_code} {code_str}"
        return VideoApiError(detail, resp.status_code, code_str)

    def _get_status(self) -> Any:
        from video_access.api.status import get_status
        from video_access.models import ServiceStatus

        resp = self._call(
            "getStatus",
            lambda: get_status.sync_detailed(client=self.client, x_request_id=_uuid_or_unset(get_current_request_id())),
        )
        if not isinstance(resp.parsed, ServiceStatus):
            raise self._problem("getStatus", resp)
        return resp.parsed

    def status(self) -> dict[str, Any]:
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
        stats = {
            "total": total,
            "pass": passed,
            "review": review,
            "fail": max(0, total - passed - review),
        }
        deps = {_enum(d.name): d for d in (st.dependencies if st else [])}

        def dep(name: str, title: str, fallback: str) -> dict[str, Any]:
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

    def _list_all_requests(self, verdict: str | None, limit: int = API_MAX_ITEMS) -> list[Any]:
        from video_access.api.requests import list_requests
        from video_access.models import AccessRequestList, Verdict
        from video_access.types import UNSET

        verdict_arg = Verdict(verdict) if verdict else UNSET
        cap = max(1, int(limit))
        items: list[Any] = []
        cursor: Any = UNSET
        rid = _uuid_or_unset(get_current_request_id())
        while True:
            # Берём не больше страницы и не больше предела: ответы video-access
            # упорядочены «новые сначала», дальше нужного собирать нечего.
            size = min(API_PAGE, cap - len(items))
            if size <= 0:
                return items
            resp = self._call(
                "listRequests",
                lambda c=cursor, n=size: list_requests.sync_detailed(
                    client=self.client, verdict=verdict_arg, cursor=c, limit=n, x_request_id=rid
                ),
            )
            if not isinstance(resp.parsed, AccessRequestList):
                raise self._problem("listRequests", resp)
            if not resp.parsed.items:
                return items  # пустая страница: прогресса нет, дальше не крутим
            items.extend(resp.parsed.items)
            nxt = _opt(resp.parsed.next_cursor)
            if not nxt or len(items) >= cap:
                return items
            cursor = nxt

    @staticmethod
    def _deal_row(r: Any) -> dict[str, Any]:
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

    def deals(self, limit: int = 200, verdict: str | None = None) -> list[dict[str, Any]]:
        if verdict and verdict not in ("PASS", "REVIEW"):
            return []
        want = min(max(1, int(limit)), API_MAX_ITEMS)
        try:
            items = self._list_all_requests(verdict, want)
        except VideoApiError as exc:
            log_event("WARN", str(exc), subsystem="video")
            return []
        rows = sorted((self._deal_row(r) for r in items), key=lambda d: d["deal_id"], reverse=True)
        return rows[:limit]

    @staticmethod
    def _journal_row(e: Any) -> dict[str, Any]:
        return {
            "deal_id": e.deal_id,
            "step": e.step,
            "state": _enum(e.state),
            "result": _opt(e.result) or "",
            "mode": _enum(e.mode),
            "started_at": _unix_ms(e.started_at),
        }

    def journal(self, limit: int = 100) -> list[dict[str, Any]]:
        from video_access.api.requests import list_journal
        from video_access.models import JournalEntryList

        size = max(1, min(int(limit), API_PAGE))
        try:
            resp = self._call(
                "listJournal",
                lambda: list_journal.sync_detailed(
                    client=self.client, limit=size, x_request_id=_uuid_or_unset(get_current_request_id())
                ),
            )
            if not isinstance(resp.parsed, JournalEntryList):
                raise self._problem("listJournal", resp)
        except VideoApiError as exc:
            log_event("WARN", str(exc), subsystem="video")
            return []
        return [self._journal_row(e) for e in resp.parsed.items]

    def request(self, deal_id: int) -> dict[str, Any] | None:
        from video_access.api.requests import get_request
        from video_access.models import AccessRequestDetail

        resp = self._call(
            "getRequest",
            lambda: get_request.sync_detailed(
                int(deal_id), client=self.client, x_request_id=_uuid_or_unset(get_current_request_id())
            ),
        )
        if resp.status_code == 404:
            return None
        if not isinstance(resp.parsed, AccessRequestDetail):
            raise self._problem("getRequest", resp)
        row = self._deal_row(resp.parsed)
        row["journal"] = [self._journal_row(e) for e in resp.parsed.journal]
        return row

    def trigger_cycle(self, request_id: str) -> dict[str, Any]:
        from video_access.api.status import start_cycle
        from video_access.models import CycleAccepted

        key = cycle_idempotency_key(request_id)
        try:
            resp = self._call(
                "startCycle",
                lambda: start_cycle.sync_detailed(
                    client=self.client, idempotency_key=key, x_request_id=_uuid_or_unset(request_id)
                ),
            )
        except VideoApiError as exc:
            return {"ok": False, "status": 502, "code": "upstream_unavailable", "message": str(exc)}
        if isinstance(resp.parsed, CycleAccepted):
            return {
                "ok": True,
                "message": "Цикл поставлен в очередь video-access",
                "queued_at": resp.parsed.queued_at.isoformat(),
            }
        if resp.status_code == 409:
            return {
                "ok": False,
                "status": 409,
                "code": "conflict",
                "message": "Цикл video-access уже идёт или уже поставлен",
            }
        err = self._problem("startCycle", resp)
        return {"ok": False, "status": 502, "code": "upstream_unavailable", "message": str(err)}

    def probe(self) -> tuple[str, str]:
        try:
            self._get_status()
        except VideoApiError as exc:
            if exc.status == 401:
                return "error", (
                    f"video-access отклонил {ENV_TOKEN} (401): у video-access не задан "
                    f"VIDEO_ACCESS_TOKEN_PANEL или значения различаются"
                )
            return "warn", str(exc)
        return "", ""


def make_source() -> VideoApiSource:
    return VideoApiSource(VideoApiConfig.from_env())


def check_config(probe: bool = True) -> tuple[list[str], list[str]]:
    try:
        src = make_source()
    except VideoSourceConfigError as exc:
        return [str(exc)], []
    if probe:
        level, text = src.probe()
        if level == "error":
            return [text], []
        if level == "warn":
            return [], [text]
    return [], []
