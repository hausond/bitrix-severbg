"""Формирование ответов об ошибках RFC 9457 (application/problem+json)."""

from __future__ import annotations

from collections.abc import Mapping

from fastapi import HTTPException
from fastapi.responses import JSONResponse

from redline_gateway.api.schemas import ProblemDetails


class APIProblem(HTTPException):
    """Исключение API со структурой RFC 9457."""

    def __init__(
        self,
        status_code: int,
        code: str,
        title: str,
        detail: str | None = None,
        headers: Mapping[str, str] | None = None,
    ) -> None:
        dict_headers = dict(headers) if headers else None
        super().__init__(status_code=status_code, detail=detail, headers=dict_headers)
        self.code = code
        self.title = title


def problem_response(
    status_code: int,
    code: str,
    title: str,
    detail: str | None = None,
    request_id: str | None = None,
    headers: Mapping[str, str] | None = None,
) -> JSONResponse:
    """Генерирует ответ application/problem+json."""
    data = ProblemDetails(
        type="about:blank",
        title=title,
        status=status_code,
        code=code,
        detail=detail,
        request_id=request_id,
    ).model_dump(exclude_none=True)

    resp_headers = {"Content-Type": "application/problem+json"}
    if headers:
        resp_headers.update(headers)
    if request_id:
        resp_headers["X-Request-ID"] = request_id

    return JSONResponse(status_code=status_code, content=data, headers=resp_headers)
