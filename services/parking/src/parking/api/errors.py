"""Ответы об ошибках RFC 9457 (стандарт §6.4) и обработчики исключений FastAPI."""

from __future__ import annotations

from typing import Any

from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from starlette.exceptions import HTTPException as StarletteHTTPException

from parking.jsonlog import get_current_request_id, log_event

PROBLEM_TYPE = "application/problem+json"


class APIProblem(Exception):  # noqa: N818 — как в redline-gateway
    """Ошибка API с кодом из §6.4."""

    def __init__(
        self, status: int, code: str, title: str, detail: str = "", headers: dict[str, str] | None = None
    ) -> None:
        super().__init__(title)
        self.status = status
        self.code = code
        self.title = title
        self.detail = detail or title
        self.headers = headers or {}


def problem_body(status: int, code: str, title: str, detail: str = "") -> dict[str, Any]:
    body: dict[str, Any] = {
        "type": "about:blank",
        "title": title,
        "status": status,
        "code": code,
        "detail": detail or title,
    }
    if rid := get_current_request_id():
        body["request_id"] = rid
    return body


def problem_response(
    status: int, code: str, title: str, detail: str = "", headers: dict[str, str] | None = None
) -> JSONResponse:
    return JSONResponse(
        problem_body(status, code, title, detail), status_code=status, media_type=PROBLEM_TYPE, headers=headers
    )


def install(app: FastAPI) -> None:
    @app.exception_handler(APIProblem)
    async def _problem(_: Request, exc: APIProblem) -> JSONResponse:
        return problem_response(exc.status, exc.code, exc.title, exc.detail, exc.headers)

    @app.exception_handler(RequestValidationError)
    async def _validation(_: Request, exc: RequestValidationError) -> JSONResponse:
        # Значения полей в ответ не попадают (в телах бывают номера и ФИО).
        fields = ", ".join(".".join(str(x) for x in e.get("loc", ()) if x != "body") or "body" for e in exc.errors())
        return problem_response(400, "validation_failed", "Ошибка валидации запроса", f"неверные параметры: {fields}")

    @app.exception_handler(StarletteHTTPException)
    async def _http(_: Request, exc: StarletteHTTPException) -> JSONResponse:
        if exc.status_code == 404:
            return problem_response(404, "not_found", "Ресурс не найден")
        if exc.status_code == 405:
            return problem_response(405, "method_not_allowed", "Метод не поддерживается")
        return problem_response(exc.status_code, "http_error", str(exc.detail))

    @app.exception_handler(Exception)
    async def _internal(_: Request, exc: Exception) -> JSONResponse:
        log_event("ERROR", "внутренняя ошибка обработки запроса", subsystem="api", error=type(exc).__name__)
        return problem_response(500, "internal", "Внутренняя ошибка сервиса")
