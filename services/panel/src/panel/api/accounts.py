"""Самостоятельная регистрация и управление учётными записями (api/panel.v1.yaml, теги Accounts).

Регистрация — без входа, роль не принимается. Список, смена роли, отключение и удаление — у администратора
(встроенного из окружения или с ролью admin из таблицы; security.require_account_admin); свою запись
администратор менять не может. ФИО нигде, кроме ответа списка
и таблицы users, не появляется: ни в журнале, ни в аудите, ни в тексте ошибок.
"""

from __future__ import annotations

import datetime as dt
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Path, Request, Response
from fastapi.responses import JSONResponse
from pydantic import BaseModel, StrictBool

from panel.accounts import REGISTERED_MESSAGE, ROLES, AccountService, full_name_key
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_account_admin, verify_ip
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter(prefix="/api/v1")


def accounts_dep(request: Request) -> AccountService:
    return request.app.state.accounts  # type: ignore[no-any-return]


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


Accounts = Annotated[AccountService, Depends(accounts_dep)]
StoreDep = Annotated[Store, Depends(store_dep)]
Admin = Annotated[UserSession, Depends(require_account_admin)]


class RegisterRequest(BaseModel):
    """Поля с пустым значением по умолчанию: ошибку «не заполнено» формулирует check_*, а не pydantic.

    Лишние поля (в том числе role) pydantic отбрасывает: роль при регистрации не принимается.
    """

    full_name: str = ""
    login: str = ""
    password: str = ""


class UserPatch(BaseModel):
    role: str | None = None
    disabled: StrictBool | None = None


def _iso(ts: int) -> str:
    return dt.datetime.fromtimestamp(ts, dt.UTC).isoformat(timespec="seconds").replace("+00:00", "Z")


def _public(row: dict[str, Any]) -> dict[str, Any]:
    return {
        "id": row["id"],
        "full_name": row["full_name"],
        "role": row["role"],
        "disabled": bool(row["disabled"]),
        "created_at": _iso(int(row["created_at"])),
    }


def _forbid_self(store: Store, admin: UserSession, user_id: int) -> None:
    """Администратор из таблицы не меняет собственную запись: иначе можно случайно лишить себя доступа."""
    own = store.get_user_by_login(admin.user_login.lower())
    if own is not None and own["id"] == user_id:
        raise APIProblem(
            409, "self_change", "Свою запись менять нельзя", "Роль, отключение и удаление своей записи недоступны"
        )


def _audit(store: Store, admin: UserSession, req: Request, action: str, user_id: int, details: str = "") -> None:
    store.add_audit(
        admin.user_login,
        admin.role,
        get_client_ip(req),
        action,
        resource_id=str(user_id),
        details=details,
        request_id=get_current_request_id(),
    )


@router.post("/auth/register", status_code=201)
def register(body: RegisterRequest, req: Request, accounts: Accounts, store: StoreDep) -> JSONResponse:
    verify_ip(req)
    user_id, login = accounts.register(body.full_name, body.login, body.password, get_client_ip(req))
    store.add_audit(
        login,
        "none",
        get_client_ip(req),
        "user_register",
        resource_id=str(user_id),
        details="Заявка на доступ",
        request_id=get_current_request_id(),
    )
    return JSONResponse({"ok": True, "message": REGISTERED_MESSAGE}, status_code=201)


@router.get("/admin/users")
def list_users(_: Admin, store: StoreDep) -> dict[str, Any]:
    rows = sorted(store.list_users(), key=lambda r: (r["role"] is not None, full_name_key(r["full_name"]), r["id"]))
    return {"items": [_public(r) for r in rows], "pending_count": sum(1 for r in rows if r["role"] is None)}


@router.patch("/admin/users/{user_id}")
def update_user(
    body: UserPatch,
    req: Request,
    admin: Admin,
    store: StoreDep,
    user_id: Annotated[int, Path(ge=1)],
) -> dict[str, Any]:
    role_given = "role" in body.model_fields_set
    if not role_given and body.disabled is None:
        raise APIProblem(400, "validation_failed", "Ошибка валидации", "Нужно передать role или disabled")
    if role_given and body.role is not None and body.role not in ROLES:
        raise APIProblem(400, "validation_failed", "Ошибка валидации", "Роль: admin, operator, pc_admin или null")
    user = store.get_user(user_id)
    if not user:
        raise APIProblem(404, "user_not_found", "Пользователь не найден")
    _forbid_self(store, admin, user_id)

    new_role = body.role if role_given else user["role"]
    new_disabled = body.disabled if body.disabled is not None else bool(user["disabled"])
    role_changed = new_role != user["role"]
    disabled_changed = new_disabled != bool(user["disabled"])
    store.update_user_access(user_id, new_role, new_disabled, drop_sessions=role_changed or disabled_changed)

    if role_changed:
        _audit(store, admin, req, "user_role_change", user_id, f"роль: {user['role'] or 'нет'} → {new_role or 'нет'}")
    if disabled_changed:
        _audit(store, admin, req, "user_disable" if new_disabled else "user_enable", user_id)
    updated = store.get_user(user_id)
    return _public(updated) if updated else _public(user)


@router.delete("/admin/users/{user_id}", status_code=204)
def delete_user(req: Request, admin: Admin, store: StoreDep, user_id: Annotated[int, Path(ge=1)]) -> Response:
    if not store.get_user(user_id):
        raise APIProblem(404, "user_not_found", "Пользователь не найден")
    _forbid_self(store, admin, user_id)
    if not store.delete_user(user_id):
        raise APIProblem(404, "user_not_found", "Пользователь не найден")
    _audit(store, admin, req, "user_delete", user_id)
    return Response(status_code=204)
