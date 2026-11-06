"""Безопасность и проверка прав доступа для API панели (auth.py, RBAC, IP filter)."""

from __future__ import annotations

from typing import Annotated

from fastapi import Depends, Request

from panel.api.errors import APIProblem
from panel.auth import AuthManager, UserSession

LOCAL_IPS = {"127.0.0.1", "::1", "localhost", "testclient"}


def get_client_ip(request: Request) -> str:
    if request.client:
        return request.client.host
    return "127.0.0.1"


def verify_ip(request: Request) -> None:
    settings = request.app.state.settings
    raw = (settings.allowed_ips or "").strip()
    if not raw or raw == "*":
        return
    ip = get_client_ip(request)
    if ip in LOCAL_IPS:
        return
    allowed = {item.strip() for item in raw.replace(";", ",").split(",") if item.strip()}
    if ip not in allowed:
        raise APIProblem(403, "forbidden", "Доступ запрещён с данного IP-адреса")


def get_session(request: Request) -> UserSession | None:
    verify_ip(request)
    auth: AuthManager = request.app.state.auth
    return auth.get_session_from_headers(request.headers, client_ip=get_client_ip(request))


def require_operator(session: Annotated[UserSession | None, Depends(get_session)]) -> UserSession:
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not AuthManager.has_permission(session.role, "operator"):
        raise APIProblem(403, "forbidden", "Недостаточно прав доступа")
    return session


def require_admin(session: Annotated[UserSession | None, Depends(get_session)]) -> UserSession:
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not AuthManager.has_permission(session.role, "admin"):
        raise APIProblem(403, "forbidden", "Требуется роль администратора")
    return session


def require_builtin_admin(
    request: Request, session: Annotated[UserSession | None, Depends(get_session)]
) -> UserSession:
    """Управление учётными записями: только встроенный администратор из окружения (не admin из таблицы, не Bearer)."""
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not request.app.state.accounts.can_manage_users(session):
        raise APIProblem(403, "forbidden", "Управлять учётными записями может только встроенный администратор")
    return session


def require_pc_admin(session: Annotated[UserSession | None, Depends(get_session)]) -> UserSession:
    """Раздел «Администрирование ПК»: роли pc_admin и admin (admin имеет доступ ко всему)."""
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not AuthManager.has_permission(session.role, "pc_admin"):
        raise APIProblem(403, "forbidden", "Раздел «Администрирование ПК» доступен ролям pc_admin и admin")
    return session
