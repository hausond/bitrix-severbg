"""Видеонаблюдение: данные video-access."""

from __future__ import annotations

from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request

from panel.adapters.video_source import VideoApiSource
from panel.api.deps import (
    store_dep,
    video_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_operator
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 4. ВИДЕОНАБЛЮДЕНИЕ (воронка 5 CRM, video-access)
# ===========================================================================
@router.get("/api/v1/video/status")
def video_status(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
) -> dict[str, Any]:
    return video.status()


@router.get("/api/v1/video/deals")
def video_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
    limit: int = 200,
    verdict: str | None = None,
) -> list[dict[str, Any]]:
    return video.deals(limit=limit, verdict=verdict)


@router.get("/api/v1/video/journal")
def video_journal(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
    limit: int = 100,
) -> list[dict[str, Any]]:
    return video.journal(limit=limit)


@router.post("/api/v1/video/sync/trigger")
def video_sync_trigger(
    req: Request,
    session: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    store.add_audit(session.user_login, session.role, client_ip, "video_sync_trigger", request_id=req_id)
    res = video.trigger_cycle(req_id)
    if not res.get("ok"):
        raise APIProblem(
            int(res.get("status") or 502),
            str(res.get("code") or "upstream_unavailable"),
            "Цикл video-access не запущен",
            res.get("message", ""),
        )
    return res
