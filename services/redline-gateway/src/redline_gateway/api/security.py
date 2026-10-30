"""Аутентификация вызывающих сервисов по заголовку Authorization: Bearer <token>."""

from __future__ import annotations

import secrets
import uuid
from typing import Annotated

from fastapi import Header, Request

from redline_gateway.api.errors import APIProblem


def get_request_id(x_request_id: Annotated[str | None, Header()] = None) -> str:
    """Извлекает входящий X-Request-ID или генерирует новый UUIDv7/UUIDv4."""
    if x_request_id and x_request_id.strip():
        return x_request_id.strip()
    try:
        # Python 3.14+ or uuid.uuid7 if supported
        return str(uuid.uuid7())  # type: ignore[attr-defined]
    except AttributeError:
        return str(uuid.uuid4())


async def require_caller(
    request: Request,
    authorization: Annotated[str | None, Header()] = None,
) -> str:
    """Проверяет Bearer-токен и возвращает имя вызывающего сервиса (caller)."""
    if not authorization:
        raise APIProblem(
            status_code=401,
            code="unauthorized",
            title="Требуется авторизация",
            detail="Заголовок Authorization отсутствует",
        )

    scheme, _, token = authorization.partition(" ")
    if scheme.lower() != "bearer" or not token.strip():
        raise APIProblem(
            status_code=401,
            code="unauthorized",
            title="Неверный формат авторизации",
            detail="Ожидается заголовок вида Authorization: Bearer <token>",
        )

    provided = token.strip()
    caller_tokens: dict[str, str] = getattr(request.app.state, "caller_tokens", {})

    # Если токены не сконфигурированы (например, в тестах без токенов)
    if not caller_tokens:
        # Проверяем тестовый режим
        if getattr(request.app.state, "allow_anonymous", False):
            return "ANONYMOUS"
        raise APIProblem(
            status_code=401,
            code="unauthorized",
            title="Токены не сконфигурированы",
            detail="На сервере не настроены переменные REDLINE_GW_TOKEN_<CALLER>",
        )

    for caller, valid_token in caller_tokens.items():
        if secrets.compare_digest(provided, valid_token):
            return caller

    raise APIProblem(
        status_code=401,
        code="unauthorized",
        title="Неверный токен",
        detail="Передан недействительный Bearer-токен",
    )
