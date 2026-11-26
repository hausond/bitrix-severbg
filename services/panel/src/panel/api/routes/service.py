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
    CHANGELOG_PATH,
    OPENAPI_SPEC,
    UI_HTML_PATH,
    parking_dep,
    store_dep,
    video_dep,
)
from panel.api.errors import APIProblem, problem_response
from panel.store import Store

router = APIRouter()

# Кэш UI-шаблона в памяти: файл ~580 КБ, читать его на каждый запрос и делать
# копию через replace() — лишние мегабайты на каждое открытие панели. Перечитываем
# только при изменении файла (mtime), поэтому правки UI подхватываются сразу.
_UI_CACHE: dict[str, object] = {"mtime": None, "text": ""}


def _ui_html_text() -> str:
    """Содержимое ui.html; читается с диска только при изменении файла."""
    try:
        mtime = UI_HTML_PATH.stat().st_mtime_ns
    except OSError:
        return ""
    if _UI_CACHE["mtime"] != mtime:
        _UI_CACHE["text"] = UI_HTML_PATH.read_text(encoding="utf-8")
        _UI_CACHE["mtime"] = mtime
    return str(_UI_CACHE["text"])


# ===========================================================================
# 1. СЛУЖЕБНЫЕ ЭНДПОИНТЫ И UI
# ===========================================================================
@router.get("/", response_class=HTMLResponse)
@router.get("/index.html", response_class=HTMLResponse)
def get_ui(request: Request) -> HTMLResponse:
    if not UI_HTML_PATH.is_file():
        return HTMLResponse("<h1>UI file not found</h1>", status_code=404)
    template = _ui_html_text()
    banner = str(getattr(request.app.state.settings, "env_banner", "") or "").strip()
    html = template.replace("<!--ENV_BANNER-->", _env_banner_html(banner) if banner else "")
    # HTML не кэшируем: правки UI и баннер окружения должны подхватываться сразу.
    return HTMLResponse(html, headers={"Cache-Control": "no-store, must-revalidate, max-age=0", "Pragma": "no-cache"})


def _env_banner_html(text: str) -> str:
    """Баннер окружения в шапке (например «ТЕСТОВАЯ ПАНЕЛЬ»). Текст экранируется."""
    safe = text.replace("&", "&").replace("<", "<").replace(">", ">")
    return (
        '<div class="envbanner" data-no-collapse="1" '
        'style="width:100%;text-align:center;background:#7a1f1f;color:#fff;'
        "font-weight:700;letter-spacing:.14em;padding:6px 10px;font-size:13px;"
        'border-bottom:1px solid #a33">⚠ ' + safe + " · НЕ РАБОЧАЯ СРЕДА</div>"
    )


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


@router.get("/api/v1/changelog")
@router.get("/api/changelog")
def app_changelog() -> dict[str, Any]:
    """История изменений панели (файл services/panel/CHANGELOG.md, попадает в образ)."""
    if CHANGELOG_PATH.is_file():
        text = CHANGELOG_PATH.read_text(encoding="utf-8")
    else:
        text = "# История изменений панели\n\nФайл CHANGELOG.md не найден."
    return {"version": __version__, "markdown": text}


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
