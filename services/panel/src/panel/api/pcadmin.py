"""Раздел «Администрирование ПК»: проксирование в pc-admin (api/pc-admin.v1.yaml) с проверкой роли и аудитом.

Доступ — роли pc_admin и admin. Имя вошедшего администратора уходит в pc-admin как X-Actor.
Каждое изменяющее действие пишется и в аудит панели, и в аудит pc-admin.
"""

from __future__ import annotations

import re
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request

from panel.adapters.pc_admin import PcAdminAdapter, PcAdminError
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_pc_admin
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter(prefix="/api/v1/pcadmin")

_MACHINE_ID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
MAX_CSV_BYTES = 256 * 1024


def pc_admin_dep(request: Request) -> PcAdminAdapter:
    return request.app.state.pc_admin  # type: ignore[no-any-return]


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


Session = Annotated[UserSession, Depends(require_pc_admin)]
Pc = Annotated[PcAdminAdapter, Depends(pc_admin_dep)]
StoreDep = Annotated[Store, Depends(store_dep)]


def _machine_id(machine_id: str) -> str:
    if not _MACHINE_ID.match(machine_id):
        raise APIProblem(400, "validation_failed", "Неверный идентификатор машины")
    return machine_id


def _call(pc: PcAdminAdapter, session: UserSession, method: str, path: str, **kwargs: Any) -> Any:
    """Вызов pc-admin: ошибка сервиса становится ответом панели с тем же кодом и текстом."""
    try:
        return pc.request(method, path, actor=session.user_login, request_id=get_current_request_id(), **kwargs)
    except PcAdminError as exc:
        raise APIProblem(exc.status, exc.code, exc.title, exc.detail) from None


def _audit(
    store: Store, session: UserSession, req: Request, action: str, resource: str = "", details: str = ""
) -> None:
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        action,
        resource_id=resource,
        details=details,
        request_id=get_current_request_id(),
    )


# --- сведения и реестр -------------------------------------------------------------------------
@router.get("/info")
def info(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/info")


@router.get("/machines")
def list_machines(
    session: Session,
    pc: Pc,
    group: str | None = None,
    online: bool | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if group:
        params["group"] = group
    if online is not None:
        params["online"] = "true" if online else "false"
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/machines", params=params)


@router.post("/machines")
def create_machine(body: dict[str, Any], req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_machine_create")
    return _call(pc, session, "POST", "/v1/machines", json=body, idempotency_action="machine-create")


@router.post("/machines/import")
async def import_machines(req: Request, session: Session, pc: Pc, store: StoreDep, dry_run: bool = True) -> Any:
    raw = await req.body()
    if len(raw) > MAX_CSV_BYTES:
        raise APIProblem(413, "payload_too_large", "Файл больше 256 КБ")
    if not dry_run:
        _audit(store, session, req, "pcadmin_machines_import")
    return _call(
        pc,
        session,
        "POST",
        "/v1/machines/import",
        params={"dry_run": "true" if dry_run else "false"},
        content=raw,
        content_type="text/csv; charset=utf-8",
        idempotency_action="machines-import",
    )


@router.post("/machines/refresh")
def refresh_all(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_refresh_all")
    return _call(pc, session, "POST", "/v1/machines/refresh")


@router.patch("/machines/{machine_id}")
def update_machine(
    machine_id: str,
    body: dict[str, Any],
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_machine_update", mid)
    return _call(pc, session, "PATCH", f"/v1/machines/{mid}", json=body, idempotency_action="machine-update")


@router.delete("/machines/{machine_id}")
def delete_machine(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> dict[str, bool]:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_machine_delete", mid)
    _call(pc, session, "DELETE", f"/v1/machines/{mid}", idempotency_action="machine-delete")
    return {"ok": True}


# --- состояние и SSH ---------------------------------------------------------------------------
@router.get("/machines/{machine_id}/status")
def machine_status(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/status")


@router.post("/machines/{machine_id}/refresh")
def refresh_machine(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/status/refresh")


@router.post("/machines/{machine_id}/install-key")
def install_key(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_install_key", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/ssh/install-key", idempotency_action="install-key")


@router.post("/machines/{machine_id}/forget-host-key")
def forget_host_key(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_forget_host_key", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/ssh/forget-host-key", idempotency_action="forget-host-key")


# --- установленное ПО (только чтение; опрос по SSH — по кнопке) -------------------------------------
def _software_params(q: str | None, limit: int, cursor: str | None) -> dict[str, Any]:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if q is not None:
        params["q"] = q
    if cursor:
        params["cursor"] = cursor
    return params


@router.get("/machines/{machine_id}/software")
def machine_software(
    machine_id: str,
    session: Session,
    pc: Pc,
    q: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    mid = _machine_id(machine_id)
    return _call(pc, session, "GET", f"/v1/machines/{mid}/software", params=_software_params(q, limit, cursor))


@router.post("/machines/{machine_id}/software/refresh")
def refresh_machine_software(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    # В аудит панели — только действие и машина: списков и названий программ там нет.
    _audit(store, session, req, "pcadmin_software_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/software/refresh")


@router.post("/software/refresh", status_code=202)
def refresh_all_software(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_software_refresh_all")
    return _call(pc, session, "POST", "/v1/software/refresh")


@router.get("/software")
def search_software(
    session: Session,
    pc: Pc,
    q: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    return _call(pc, session, "GET", "/v1/software", params=_software_params(q, limit, cursor))


@router.get("/software/machines")
def software_machines(session: Session, pc: Pc, name: str, version: str | None = None) -> Any:
    params: dict[str, Any] = {"name": name}
    if version is not None:
        params["version"] = version
    return _call(pc, session, "GET", "/v1/software/machines", params=params)


# --- журнал --------------------------------------------------------------------------------------
@router.get("/audit")
def audit(
    session: Session,
    pc: Pc,
    machine_id: str | None = None,
    actor: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if machine_id:
        params["machine_id"] = _machine_id(machine_id)
    if actor:
        params["actor"] = actor
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/audit", params=params)
