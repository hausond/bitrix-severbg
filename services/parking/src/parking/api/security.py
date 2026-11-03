"""Bearer-токены вызывающих (стандарт §6.7): PARKING_TOKEN_<CALLER>, сравнение за постоянное время."""

from __future__ import annotations

import hmac
from typing import Annotated

from fastapi import Header, Request

from parking.api.errors import APIProblem


def require_caller(request: Request, authorization: Annotated[str | None, Header()] = None) -> str:
    """Имя вызывающего по токену; нет или неверный токен — 401."""
    scheme, _, token = (authorization or "").partition(" ")
    token = token.strip()
    if scheme.lower() != "bearer" or not token:
        raise APIProblem(
            401, "unauthorized", "Требуется авторизация", "ожидается заголовок Authorization: Bearer <token>"
        )
    tokens: dict[str, str] = getattr(request.app.state, "caller_tokens", {})
    found = ""
    for caller, valid in tokens.items():
        # Проверяем все токены, чтобы время ответа не зависело от позиции совпадения.
        if hmac.compare_digest(token.encode(), valid.encode()):
            found = caller
    if not found:
        raise APIProblem(401, "unauthorized", "Неверный токен")
    request.state.caller = found
    return found
