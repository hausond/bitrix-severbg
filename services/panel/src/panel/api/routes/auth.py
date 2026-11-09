"""Аутентификация и сессии (RBAC)."""

from __future__ import annotations

from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request, Response
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field
from starlette.concurrency import run_in_threadpool

from panel.accounts import AccountService
from panel.api.deps import (
    auth_dep,
    store_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, get_session
from panel.auth import AuthManager, UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 2. АУТЕНТИФИКАЦИЯ (RBAC)
# ===========================================================================
class LoginRequest(BaseModel):
    login: str = Field(default="")
    password: str = Field(default="")


@router.post("/api/v1/auth/login")
async def auth_login(
    req: Request,
    auth: Annotated[AuthManager, Depends(auth_dep)],
    store: Annotated[Store, Depends(store_dep)],
) -> Response:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()

    login = ""
    password = ""
    ct = req.headers.get("content-type", "")
    if "application/json" in ct:
        try:
            data = await req.json()
            if isinstance(data, dict):
                login = str(data.get("login") or "").strip()
                password = str(data.get("password") or "").strip()
        except Exception:
            pass
    elif "application/x-www-form-urlencoded" in ct or "multipart/form-data" in ct:
        try:
            form = await req.form()
            login = str(form.get("login") or "").strip()
            password = str(form.get("password") or "").strip()
        except Exception:
            pass
    if not login:
        login = str(req.query_params.get("login") or "").strip()
    if not password:
        password = str(req.query_params.get("password") or "").strip()

    accounts: AccountService = req.app.state.accounts
    result = await run_in_threadpool(accounts.authenticate, login, password, client_ip)
    name = login or "anonymous"
    if result.status == "blocked":
        raise APIProblem(
            429,
            "rate_limited",
            "Вход временно заблокирован",
            "Слишком много неудачных попыток входа. Повторите позже",
            headers={"Retry-After": str(result.retry_after)},
        )
    if result.status == "bad_credentials":
        store.add_audit(name, "none", client_ip, "login_failed", details="Неверный логин или пароль", request_id=req_id)
        if result.newly_blocked:
            store.add_audit(
                name,
                "none",
                client_ip,
                "user_login_blocked",
                details="Вход заблокирован на 15 минут",
                request_id=req_id,
            )
        raise APIProblem(401, "unauthorized", "Ошибка авторизации", "Неверный логин или пароль")
    if result.status == "pending":
        store.add_audit(
            result.user_login, "none", client_ip, "login_denied", details="Ожидает назначения роли", request_id=req_id
        )
        raise APIProblem(
            403,
            "account_pending",
            "Доступ не назначен",
            "Учётная запись ожидает назначения роли администратором",
        )
    if result.status == "disabled":
        store.add_audit(result.user_login, "none", client_ip, "login_denied", details="Отключена", request_id=req_id)
        raise APIProblem(403, "account_disabled", "Учётная запись отключена", "Учётная запись отключена")

    user_login, role = result.user_login, result.role
    session = auth.create_session(user_login, role, client_ip)
    store.add_audit(
        user_login, role, client_ip, "login_success", details=f"Вход в систему с ролью {role}", request_id=req_id
    )

    is_https = req.headers.get("x-forwarded-proto") == "https" or req.url.scheme == "https"
    cookie_val = auth.cookie_set_header(session.session_id, secure=is_https)
    resp = JSONResponse(
        {
            "ok": True,
            "user": user_login,
            "role": role,
            "expires_at": session.expires_at,
            "can_manage_users": accounts.can_manage_users(session),
        }
    )
    resp.headers["Set-Cookie"] = cookie_val
    return resp


@router.post("/api/v1/auth/logout")
def auth_logout(
    req: Request,
    auth: Annotated[AuthManager, Depends(auth_dep)],
    store: Annotated[Store, Depends(store_dep)],
    session: Annotated[UserSession | None, Depends(get_session)],
) -> Response:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    if session and session.session_id != "bearer_service":
        auth.destroy_session(session.session_id)
        store.add_audit(session.user_login, session.role, client_ip, "logout", request_id=req_id)

    is_https = req.headers.get("x-forwarded-proto") == "https" or req.url.scheme == "https"
    resp = JSONResponse({"ok": True})
    resp.headers["Set-Cookie"] = auth.cookie_clear_header(secure=is_https)
    return resp


@router.get("/api/v1/auth/me")
def auth_me(req: Request, session: Annotated[UserSession | None, Depends(get_session)]) -> dict[str, Any]:
    if session:
        return {
            "authenticated": True,
            "user": session.user_login,
            "role": session.role,
            "expires_at": session.expires_at,
            "can_manage_users": req.app.state.accounts.can_manage_users(session),
        }
    return {
        "authenticated": False,
        "user": None,
        "role": None,
        "can_manage_users": False,
    }
