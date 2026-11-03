"""Ответы об ошибках RFC 9457 (стандарт §6.4) для panel."""

from __future__ import annotations

from typing import Any

from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from starlette.exceptions import HTTPException as StarletteHTTPException

from panel.adapters.parking import ParkingAPIError
from panel.adapters.video_source import VideoApiError
from panel.jsonlog import get_current_request_id, log_event

PROBLEM_TYPE = "application/problem+json"


class APIProblem(Exception):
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

    @app.exception_handler(ParkingAPIError)
    async def _parking_problem(_: Request, exc: ParkingAPIError) -> JSONResponse:
        return problem_response(exc.status, exc.code, exc.title, exc.detail)

    @app.exception_handler(VideoApiError)
    async def _video_problem(_: Request, exc: VideoApiError) -> JSONResponse:
        return problem_response(exc.status, exc.code, "Ошибка video-access", str(exc))

    @app.exception_handler(RequestValidationError)
    async def _validation(_: Request, exc: RequestValidationError) -> JSONResponse:
        fields = ", ".join(".".join(str(x) for x in e.get("loc", ()) if x != "body") or "body" for e in exc.errors())
        return problem_response(400, "validation_failed", "Ошибка валидации параметров", f"Некорректные поля: {fields}")

    @app.exception_handler(StarletteHTTPException)
    async def _http(_: Request, exc: StarletteHTTPException) -> JSONResponse:
        code = {400: "bad_request", 401: "unauthorized", 403: "forbidden", 404: "not_found", 409: "conflict"}.get(
            exc.status_code, "http_error"
        )
        return problem_response(exc.status_code, code, str(exc.detail))

    @app.exception_handler(Exception)
    async def _unhandled(_: Request, exc: Exception) -> JSONResponse:
        log_event("ERROR", f"необработанная ошибка: {exc}", subsystem="http")
        return problem_response(500, "internal", "Внутренняя ошибка сервера")
