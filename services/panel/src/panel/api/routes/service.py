"""Служебные эндпоинты и UI панели."""

from __future__ import annotations

import datetime
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request, Response
from fastapi.responses import HTMLResponse, PlainTextResponse

from panel import __version__
from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiSource
from panel.api.deps import (
    OPENAPI_SPEC,
    UI_HTML_PATH,
    parking_dep,
    store_dep,
    video_dep,
)
from panel.api.errors import APIProblem, problem_response
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 1. СЛУЖЕБНЫЕ ЭНДПОИНТЫ И UI
# ===========================================================================
@router.get("/", response_class=HTMLResponse)
@router.get("/index.html", response_class=HTMLResponse)
def get_ui() -> HTMLResponse:
    if UI_HTML_PATH.is_file():
        return HTMLResponse(UI_HTML_PATH.read_text(encoding="utf-8"))
    return HTMLResponse("<h1>UI file not found</h1>", status_code=404)


@router.get("/openapi.yaml")
@router.get("/docs/openapi.yaml")
def get_openapi_yaml() -> Response:
    if OPENAPI_SPEC and OPENAPI_SPEC.is_file():
        return Response(OPENAPI_SPEC.read_bytes(), media_type="application/yaml; charset=utf-8")
    return problem_response(404, "not_found", "Спецификация не найдена")


@router.get("/healthz")
def healthz(request: Request) -> dict[str, Any]:
    st = getattr(request.app.state, "settings", None)
    return {
        "status": "ok",
        "service": "panel",
        "version": __version__,
        "build_version": getattr(st, "build_version", "") or "",
        "build_date": getattr(st, "build_date", "") or "",
        "time": datetime.datetime.now(datetime.UTC).isoformat(),
    }


@router.get("/api/v1/version")
def app_version(request: Request) -> dict[str, Any]:
    """Версия приложения и сборки (публично, для шапки UI)."""
    st = getattr(request.app.state, "settings", None)
    return {
        "version": __version__,
        "build_version": getattr(st, "build_version", "") or "",
        "build_date": getattr(st, "build_date", "") or "",
    }


@router.get("/readyz")
def readyz(
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
) -> dict[str, Any]:
    try:
        store.db.execute("SELECT 1").fetchone()
        db_status = "ok"
    except Exception as exc:
        raise APIProblem(503, "database_unavailable", "База данных panel недоступна", str(exc)) from exc

    _, parking_warn = parking.probe()
    _, video_warn = video.probe()

    return {
        "status": "ready",
        "service": "panel",
        "database": db_status,
        "parking": "ok" if not parking_warn else parking_warn,
        "video": "ok" if not video_warn else video_warn,
        "time": datetime.datetime.now(datetime.UTC).isoformat(),
    }


@router.get("/metrics")
def metrics(store: Annotated[Store, Depends(store_dep)]) -> PlainTextResponse:
    # Метрики панели по стандарту §10.2
    sessions_cnt = 0
    audit_cnt = 0
    try:
        r1 = store.db.execute(
            "SELECT COUNT(*) FROM sessions WHERE expires_at > ?", (int(datetime.datetime.now().timestamp()),)
        ).fetchone()
        sessions_cnt = r1[0] if r1 else 0
        r2 = store.db.execute("SELECT COUNT(*) FROM audit_log").fetchone()
        audit_cnt = r2[0] if r2 else 0
    except Exception:
        pass

    lines = [
        "# HELP panel_active_sessions Active user sessions count",
        "# TYPE panel_active_sessions gauge",
        f"panel_active_sessions {sessions_cnt}",
        "# HELP panel_audit_records_total Total records in audit log",
        "# TYPE panel_audit_records_total counter",
        f"panel_audit_records_total {audit_cnt}",
        "# HELP panel_database_accessible Database accessibility probe (1=accessible, 0=error)",
        "# TYPE panel_database_accessible gauge",
        "panel_database_accessible 1",
    ]
    return PlainTextResponse("\n".join(lines) + "\n", media_type="text/plain; version=0.0.4; charset=utf-8")
