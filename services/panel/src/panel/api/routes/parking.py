"""Парковки: проксирование в сервис parking с аудитом."""

from __future__ import annotations

import datetime
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Query, Request, Response

from panel.adapters.parking import ParkingAdapter
from panel.api.deps import (
    parking_dep,
    store_dep,
)
from panel.api.security import get_client_ip, require_admin, require_operator
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.sales_report import format_sales_report_html
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 5. ПАРКОВКИ (проксирование в parking:8081 с Bearer и аудитом)
# ===========================================================================
@router.get("/api/v1/parking/cameras")
@router.get("/api/v1/parking/status")
def parking_cameras(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> list[dict[str, Any]]:
    return parking.get_cameras()


@router.get("/api/v1/parking/cameras/check")
@router.post("/api/v1/parking/cameras/check")
@router.get("/api/v1/parking/check")
@router.post("/api/v1/parking/check")
def parking_check(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    items = parking.check_cameras()
    return {"checked": len(items), "items": items}


@router.get("/api/v1/parking/log")
def parking_log(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: Annotated[int, Query(ge=1, le=1000)] = 200,
) -> list[dict[str, Any]]:
    return parking.get_log(limit=limit)


@router.get("/api/v1/parking/plates")
def parking_plates(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "plates": []}
    return parking.get_plates(id)


@router.get("/api/v1/parking/details")
def parking_details(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "details": []}
    return parking.get_plate_details(id)


@router.post("/api/v1/parking/cameras/load-details")
@router.post("/api/v1/parking/load-details")
def parking_load_details(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "details": []}
    return parking.refresh_plate_details(id)


@router.get("/api/v1/parking/deals")
def parking_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: int = 300,
    status: str | None = None,
) -> list[dict[str, Any]]:
    return parking.get_deals(limit=limit, status=status)


@router.get("/api/v1/parking/requests")
def parking_requests(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: int = 200,
) -> list[dict[str, Any]]:
    return parking.get_operations(limit=limit)


@router.get("/api/v1/parking/operations")
def parking_operations(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: int = 200,
) -> list[dict[str, Any]]:
    return parking.get_operations(limit=limit)


@router.get("/api/v1/parking/stats")
def parking_stats(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_operations_stats()


@router.get("/api/v1/parking/autosync")
def parking_autosync_state(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_autosync()


# ---------- обратная сверка (камера ↔ заявки) ----------
@router.get("/api/v1/parking/reconcile")
def parking_reconcile_state(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_reconcile()


@router.post("/api/v1/parking/reconcile")
def parking_reconcile_run(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    days: int | None = None,
    camera_id: str | None = None,
) -> dict[str, Any]:
    """Обратная сверка: только читает камеры и заявки, ничего не меняет (теневой режим)."""
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(
        session.user_login, session.role, client_ip, "reconcile_run",
        resource_id=camera_id or "", details=f"days={days}", request_id=req_id,
    )
    return parking.run_reconcile(days=days, camera_id=camera_id)


@router.post("/api/v1/parking/reconcile-set")
def parking_reconcile_set_days(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    days: int = 30,
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(
        session.user_login, session.role, client_ip, "reconcile_set_days",
        details=f"days={days}", request_id=req_id,
    )
    return parking.set_reconcile_days(days)


@router.post("/api/v1/parking/sync/trigger")
def parking_sync_trigger(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: int = 50,
    stage: str = "C1:NEW",
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(session.user_login, session.role, client_ip, "autosync_trigger_once", request_id=req_id)
    return parking.trigger_autosync(limit=limit, stage=stage)


@router.post("/api/v1/parking/emergency/stop")
def parking_emergency_stop(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(session.user_login, session.role, client_ip, "emergency_stop", request_id=req_id)
    return parking.stop_autosync()


@router.post("/api/v1/parking/emergency/clear-halt")
def parking_clear_halt(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(session.user_login, session.role, client_ip, "clear_halt", request_id=req_id)
    return parking.clear_halt()


@router.post("/api/v1/parking/autosync")
def parking_autosync_control(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    action: str = "state",
    dry_run: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    dry_bool = dry_run == "1" if dry_run is not None else None

    if action == "start":
        res = parking.start_autosync(dry_run=dry_bool, interval=interval)
    elif action == "stop":
        res = parking.stop_autosync()
    elif action == "set":
        # Только меняем настройки (режим/интервал), движок не запускаем.
        res = parking.update_autosync(dry_run=dry_bool, interval=interval)
    elif action == "once":
        # Разовый прогон очереди C1:NEW (кнопка «Прогнать очередь»).
        # UI ждёт результат в ключе «result».
        res = {"result": parking.trigger_autosync(limit=50, stage="C1:NEW")}
    elif action == "read-old":
        # Прочитать все заявки воронки в историю (кнопка «Прочитать старые заявки»).
        res = parking.read_all_deals()
    elif action == "clear_halt":
        res = parking.clear_halt()
    else:
        res = parking.get_autosync()

    store.add_audit(
        session.user_login, session.role, client_ip, "autosync_control", details=f"action={action}", request_id=req_id
    )
    return res


@router.post("/api/v1/parking/manual-open")
def parking_manual_open(
    req: Request,
    session: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    cam_id: str = "",
    cam: str = "",
    reason: str = "Ручное открытие оператором",
) -> dict[str, Any]:
    camera = cam_id or cam
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(
        session.user_login,
        session.role,
        client_ip,
        "manual_open",
        resource_id=camera,
        details=reason,
        request_id=req_id,
    )
    return {"ok": True, "cam_id": camera, "operator": session.user_login}


@router.post("/api/v1/parking/plates/manual")
@router.post("/api/v1/parking/manual")
def parking_plate_manual(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    cam: str = "",
    camera_id: str = "",
    op: str = "add",
    plate: str = "",
    new_plate: str = "",
    place: str = "",
    owner: str = "",
    phone: str = "",
) -> dict[str, Any]:
    target_cam = camera_id or cam
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    res = parking.apply_plate_op(
        camera_id=target_cam,
        op=op,
        plate=plate,
        new_plate=new_plate,
        place=place,
        owner=owner,
        phone=phone,
    )
    store.add_audit(
        session.user_login,
        session.role,
        client_ip,
        f"plate_{op}",
        resource_id=target_cam,
        details=f"plate={plate}",
        request_id=req_id,
    )
    return res


@router.get("/api/v1/parking/diagnostics")
@router.post("/api/v1/parking/diagnostics")
def parking_diagnostics(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_diagnostics()


@router.get("/api/v1/parking/sales/stats")
def parking_sales_stats(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    months: int = 0,
    refresh: str | int = 0,
) -> dict[str, Any]:
    ref_bool = refresh in ("1", 1, True, "true")
    return parking.get_sales_stats(months=months, refresh=ref_bool)


@router.get("/api/v1/parking/sales/report")
def parking_sales_report(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    months: int = 0,
    download: str = "0",
) -> Response:
    stats = parking.get_sales_stats(months=months)
    html = format_sales_report_html(stats, months=months)
    headers = {"Content-Type": "text/html; charset=utf-8"}
    if download == "1":
        ts = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
        headers["Content-Disposition"] = f'attachment; filename="sales-services-{months or "all"}-{ts}.html"'
    return Response(content=html, media_type="text/html", headers=headers)
