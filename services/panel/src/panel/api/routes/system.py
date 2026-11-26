"""Системные эндпоинты и аудит."""

from __future__ import annotations

import datetime
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Query, Request

from panel import __version__
from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiSource
from panel.api.deps import (
    parking_dep,
    store_dep,
    video_dep,
)
from panel.api.security import require_admin, require_operator
from panel.auth import UserSession
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 3. СИСТЕМНЫЕ ЭНДПОИНТЫ И АУДИТ
# ===========================================================================
@router.get("/api/v1/system/status")
def system_status(
    request: Request,
    _: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
) -> dict[str, Any]:
    # Сводный системный статус всех компонентов One Dashboard
    st = request.app.state.settings
    v_stat = video.status()
    try:
        p_stat = parking.get_autosync()
        parking_online = True
    except Exception:
        p_stat = {}
        parking_online = False

    return {
        "ok": True,
        "panel": {
            "status": "online",
            "version": __version__,
            "build_version": getattr(st, "build_version", "") or "",
            "build_date": getattr(st, "build_date", "") or "",
            "time": datetime.datetime.now(datetime.UTC).isoformat(),
        },
        "parking": {
            "status": "online" if parking_online else "offline",
            "autosync": p_stat,
        },
        "video": v_stat,
    }


@router.get("/api/v1/system/audit")
def system_audit(
    _: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    limit: Annotated[int, Query(ge=1, le=2000)] = 300,
) -> list[dict[str, Any]]:
    return store.list_audit(limit=limit)


@router.get("/api/v1/system/log")
def system_log(
    _: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    limit: Annotated[int, Query(ge=1, le=5000)] = 200,
) -> list[dict[str, Any]]:
    return store.list_log(limit=limit)
