"""ASGI-обвязка: X-Request-ID (стандарт §6.8) и журнал запросов без тел и query (§10.1)."""

from __future__ import annotations

import time
from typing import Any

from parking.jsonlog import generate_uuidv7, log_event, set_current_request_id

Scope = dict[str, Any]


def _header(scope: Scope, name: bytes) -> str:
    for k, v in scope.get("headers") or []:
        if k.lower() == name:
            return str(v.decode("latin-1")).strip()
    return ""


class RequestContext:
    """Принимает или создаёт X-Request-ID, возвращает его в ответе, пишет строку журнала на запрос."""

    QUIET = ("/healthz", "/readyz", "/metrics")

    def __init__(self, app: Any) -> None:
        self.app = app

    async def __call__(self, scope: Scope, receive: Any, send: Any) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        rid = _header(scope, b"x-request-id")[:100] or generate_uuidv7()
        set_current_request_id(rid)
        scope.setdefault("state", {})["request_id"] = rid
        started = time.monotonic()
        status = 500

        async def send_wrapper(message: dict[str, Any]) -> None:
            nonlocal status
            if message["type"] == "http.response.start":
                status = int(message["status"])
                headers = list(message.get("headers") or [])
                headers.append((b"x-request-id", rid.encode("latin-1", errors="replace")))
                message["headers"] = headers
            await send(message)

        try:
            await self.app(scope, receive, send_wrapper)
        finally:
            path = scope.get("path", "")
            if path not in self.QUIET or status >= 400:
                log_event(
                    "INFO" if status < 500 else "ERROR",
                    "запрос обработан",
                    subsystem="http",
                    request_id=rid,
                    method=scope.get("method"),
                    path=path,
                    status=status,
                    duration_ms=int((time.monotonic() - started) * 1000),
                    caller=scope.get("state", {}).get("caller"),
                )
