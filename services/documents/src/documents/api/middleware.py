"""Сквозной слой запроса (чистый ASGI): X-Request-ID, журнал доступа, счётчик метрик, 500.

В журнал — метод, путь без query, статус, длительность, request_id, caller.
Тела, тексты документов, ФИО и имена файлов не пишутся; исключение — только
тип, без текста и трассировки.
"""

import logging
import time
from typing import Any

from starlette.types import ASGIApp, Message, Receive, Scope, Send

from documents.api import problems, request_id
from documents.api.metrics import Metrics

log = logging.getLogger("documents.access")


class RequestMiddleware:
    def __init__(self, app: ASGIApp, metrics: Metrics) -> None:
        self.app = app
        self.metrics = metrics

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        started = time.monotonic()
        incoming = _header(scope, request_id.HEADER)
        rid = incoming if incoming is not None and request_id.valid(incoming) else request_id.new()
        state: dict[str, Any] = scope.setdefault("state", {})
        state["request_id"] = rid
        status = 500
        response_started = False

        async def send_wrapper(message: Message) -> None:
            nonlocal status, response_started
            if message["type"] == "http.response.start":
                response_started = True
                status = message["status"]
                headers = [
                    (k, v) for k, v in message.get("headers", []) if k.lower() != b"x-request-id"
                ]
                headers.append((b"x-request-id", rid.encode("ascii")))
                message["headers"] = headers
            await send(message)

        try:
            await self.app(scope, receive, send_wrapper)
        except Exception as e:
            log.error("ошибка обработки запроса", extra={"error_type": type(e).__name__})
            if not response_started:
                await _send_problem(send_wrapper, problems.internal(type(e).__name__), rid)
        finally:
            path = scope.get("path", "")
            duration = time.monotonic() - started
            self.metrics.observe_request(path, status)
            log.info(
                "запрос",
                extra={
                    "request_id": rid,
                    "method": scope.get("method"),
                    "path": path,
                    "status": status,
                    "duration_ms": int(duration * 1000),
                    "caller": state.get("caller"),
                },
            )


async def _send_problem(send: Send, problem: problems.ProblemError, rid: str) -> None:
    payload = problems.body(problem, rid)
    await send(
        {
            "type": "http.response.start",
            "status": problem.status,
            "headers": [
                (b"content-type", problems.PROBLEM_JSON.encode("ascii")),
                (b"content-length", str(len(payload)).encode("ascii")),
            ],
        }
    )
    await send({"type": "http.response.body", "body": payload})


def _header(scope: Scope, name: str) -> str | None:
    raw = name.encode("ascii")
    for key, value in scope.get("headers", []):
        if key.lower() == raw:
            return str(value.decode("latin-1"))
    return None
