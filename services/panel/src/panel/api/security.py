"""Безопасность и проверка прав доступа для API панели (auth.py, RBAC, IP filter)."""

from __future__ import annotations

import contextlib
from collections.abc import Callable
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


def operator_action(action: str, label: str = "") -> Callable[..., UserSession]:
    """Зависимость: проверяет роль operator и пишет в аудит «кто пользовался разделом».

    Возвращает фабрику: Depends(operator_action('intercom_devices', 'просмотр устройств')).
    """
    from panel.jsonlog import get_current_request_id

    def dep(request: Request, session: Annotated[UserSession, Depends(require_operator)]) -> UserSession:
        with contextlib.suppress(Exception):  # сбой аудита не должен ломать просмотр
            request.app.state.store.add_audit(
                session.user_login,
                session.role,
                get_client_ip(request),
                action,
                details=label,
                request_id=get_current_request_id(),
            )
        return session

    return dep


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


def require_account_admin(
    request: Request, session: Annotated[UserSession | None, Depends(get_session)]
) -> UserSession:
    """Управление учётными записями: администратор (встроенный или из таблицы), но не Bearer-служба."""
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not request.app.state.accounts.can_manage_users(session):
        raise APIProblem(403, "forbidden", "Управлять учётными записями может только администратор")
    return session


def require_pc_admin(session: Annotated[UserSession | None, Depends(get_session)]) -> UserSession:
    """Раздел «Администрирование ПК»: роли pc_admin и admin (admin имеет доступ ко всему)."""
    if not session:
        raise APIProblem(401, "unauthorized", "Требуется вход в систему")
    if not AuthManager.has_permission(session.role, "pc_admin"):
        raise APIProblem(403, "forbidden", "Раздел «Администрирование ПК» доступен ролям pc_admin и admin")
    return session
