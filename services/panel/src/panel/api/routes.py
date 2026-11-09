"""Маршрутизация HTTP API One Dashboard (api/panel.v1.yaml и legacy-пути).

Все эндпоинты панели публикуются строго под префиксом /api/v1/... (с сохранением
временных алиасов для /api/* и legacy-путей ui.html).
"""

from __future__ import annotations

import datetime
from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request, Response, UploadFile
from fastapi.responses import HTMLResponse, JSONResponse, PlainTextResponse
from pydantic import BaseModel, Field
from starlette.concurrency import run_in_threadpool

from panel import __version__
from panel.accounts import AccountService
from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiSource
from panel.api.errors import APIProblem, problem_response
from panel.api.security import get_client_ip, get_session, require_admin, require_operator
from panel.auth import AuthManager, UserSession
from panel.intercom_service import IntercomService
from panel.jsonlog import get_current_request_id
from panel.sales_report import format_sales_report_html
from panel.store import Store

HERE = Path(__file__).resolve().parent.parent


def _find_repo_root() -> Path | None:
    cur = Path(__file__).resolve()
    for parent in cur.parents:
        if (parent / "api").is_dir() and (parent / "services").is_dir():
            return parent
    return None


REPO_ROOT = _find_repo_root()
OPENAPI_SPEC = (REPO_ROOT / "api" / "panel.v1.yaml") if REPO_ROOT else None
UI_HTML_PATH = HERE / "ui.html"

router = APIRouter()


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


def parking_dep(request: Request) -> ParkingAdapter:
    return request.app.state.parking  # type: ignore[no-any-return]


def video_dep(request: Request) -> VideoApiSource:
    return request.app.state.video  # type: ignore[no-any-return]


def intercom_dep(request: Request) -> IntercomService:
    return request.app.state.intercom  # type: ignore[no-any-return]


def auth_dep(request: Request) -> AuthManager:
    return request.app.state.auth  # type: ignore[no-any-return]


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


# ===========================================================================
# 2. АУТЕНТИФИКАЦИЯ (RBAC)
# ===========================================================================
class LoginRequest(BaseModel):
    login: str = Field(default="")
    password: str = Field(default="")


@router.post("/api/v1/auth/login")
@router.post("/api/auth/login")
@router.post("/auth/login")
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
@router.post("/api/auth/logout")
@router.post("/auth/logout")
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
@router.get("/api/auth/me")
@router.get("/auth/me")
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


# ===========================================================================
# 3. СИСТЕМНЫЕ ЭНДПОИНТЫ И АУДИТ
# ===========================================================================
@router.get("/api/v1/system/status")
@router.get("/api/system/status")
@router.get("/system/status")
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
@router.get("/api/system/audit")
@router.get("/audit")
def system_audit(
    _: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    limit: int = 300,
) -> list[dict[str, Any]]:
    return store.list_audit(limit=limit)


@router.get("/api/v1/system/log")
@router.get("/api/system/log")
@router.get("/log")
def system_log(
    _: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    limit: int = 200,
) -> list[dict[str, Any]]:
    return store.list_log(limit=limit)


# ===========================================================================
# 4. ВИДЕОНАБЛЮДЕНИЕ (воронка 5 CRM, video-access)
# ===========================================================================
@router.get("/api/v1/video/status")
@router.get("/api/video/status")
def video_status(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
) -> dict[str, Any]:
    return video.status()


@router.get("/api/v1/video/deals")
@router.get("/api/video/deals")
def video_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
    limit: int = 200,
    verdict: str | None = None,
) -> list[dict[str, Any]]:
    return video.deals(limit=limit, verdict=verdict)


@router.get("/api/v1/video/journal")
@router.get("/api/video/journal")
def video_journal(
    _: Annotated[UserSession, Depends(require_operator)],
    video: Annotated[VideoApiSource, Depends(video_dep)],
    limit: int = 100,
) -> list[dict[str, Any]]:
    return video.journal(limit=limit)


@router.post("/api/v1/video/sync/trigger")
@router.post("/api/video/sync/trigger")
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


# ===========================================================================
# 5. ПАРКОВКИ (проксирование в parking:8081 с Bearer и аудитом)
# ===========================================================================
@router.get("/api/v1/parking/cameras")
@router.get("/api/parking/cameras")
@router.get("/api/cameras")
@router.get("/cameras")
@router.get("/api/v1/parking/status")
@router.get("/api/parking/status")
@router.get("/status")
def parking_cameras(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> list[dict[str, Any]]:
    return parking.get_cameras()


@router.get("/api/v1/parking/cameras/check")
@router.post("/api/v1/parking/cameras/check")
@router.get("/api/v1/parking/check")
@router.post("/api/v1/parking/check")
@router.get("/api/parking/cameras/check")
@router.post("/api/parking/cameras/check")
@router.get("/api/check")
@router.post("/api/check")
@router.get("/check")
@router.post("/check")
def parking_check(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    items = parking.check_cameras()
    return {"checked": len(items), "items": items}


@router.get("/api/v1/parking/log")
@router.get("/api/parking/log")
def parking_log(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: Annotated[int, Query(ge=1, le=1000)] = 200,
) -> list[dict[str, Any]]:
    return parking.get_log(limit=limit)


@router.get("/api/v1/parking/plates")
@router.get("/api/plates")
@router.get("/plates")
def parking_plates(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "plates": []}
    return parking.get_plates(id)


@router.get("/api/v1/parking/details")
@router.get("/api/details")
@router.get("/details")
def parking_details(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "details": []}
    return parking.get_plate_details(id)


@router.post("/api/v1/parking/cameras/load-details")
@router.post("/api/load-details")
@router.post("/load-details")
def parking_load_details(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    id: str = "",
) -> dict[str, Any]:
    if not id:
        return {"ts": 0, "details": []}
    return parking.refresh_plate_details(id)


@router.get("/api/v1/parking/deals")
@router.get("/api/deals")
@router.get("/deals")
def parking_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    limit: int = 300,
    status: str | None = None,
) -> list[dict[str, Any]]:
    return parking.get_deals(limit=limit, status=status)


@router.get("/api/v1/parking/requests")
@router.get("/api/requests")
@router.get("/requests")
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
@router.get("/api/stats")
@router.get("/stats")
def parking_stats(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_operations_stats()


@router.get("/api/v1/parking/autosync")
@router.get("/api/autosync")
@router.get("/autosync")
@router.get("/api/sync/state")
def parking_autosync_state(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_autosync()


@router.post("/api/v1/parking/sync/trigger")
@router.post("/api/sync/trigger")
@router.post("/sync/trigger")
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
@router.post("/api/emergency/stop")
@router.post("/emergency/stop")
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
@router.post("/api/autosync")
@router.post("/api/sync")
@router.post("/sync")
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
@router.post("/api/manual-open")
@router.post("/manual-open")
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
@router.post("/api/manual")
@router.post("/manual")
@router.post("/api/plates/manual")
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


@router.get("/api/v1/parking/backups")
@router.get("/api/backups")
@router.get("/backups")
def parking_backups(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> list[dict[str, Any]]:
    return parking.get_backups()


@router.get("/api/v1/parking/backup")
@router.get("/api/backup")
@router.get("/api/v1/parking/backup/state")
@router.get("/api/backup/state")
@router.get("/backup/state")
def parking_backup_state(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_backup_settings()


@router.post("/api/v1/parking/backup")
@router.post("/api/backup")
@router.post("/api/v1/parking/backup/trigger")
@router.post("/api/backup/trigger")
@router.post("/backup/trigger")
def parking_backup_trigger(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    res = parking.trigger_backup()
    store.add_audit(session.user_login, session.role, client_ip, "backup_trigger", request_id=req_id)
    return res


@router.post("/api/v1/parking/backup/set")
@router.post("/api/v1/parking/backup-set")
@router.post("/api/backup-set")
@router.post("/backup-set")
def parking_backup_set(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    dir: str | None = None,
    time: str | None = None,
    enabled: str | None = None,
    keep: int | None = None,
    templates: str | None = None,
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    en_bool = enabled == "1" if enabled is not None else None
    res = parking.set_backup_settings(dir_=dir, time_=time, enabled=en_bool, keep=keep, templates=templates)
    store.add_audit(session.user_login, session.role, client_ip, "backup_config_set", request_id=req_id)
    return res


@router.post("/api/v1/parking/backup/restore")
@router.post("/api/v1/parking/backup-restore")
@router.post("/api/backup-restore")
@router.post("/backup-restore")
def parking_backup_restore(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    file: str = "",
    camera: str | None = None,
    remove_extra: str = "0",
    dry_run: str = "1",
) -> dict[str, Any]:
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    res = parking.restore_backup(
        file_name=file,
        camera_id=camera,
        remove_extra=remove_extra == "1",
        dry_run=dry_run == "1",
    )
    store.add_audit(session.user_login, session.role, client_ip, "backup_restore", resource_id=file, request_id=req_id)
    return res


@router.get("/api/v1/parking/backup-download")
@router.get("/api/backup-download")
@router.get("/backup-download")
def parking_backup_download(
    _: Annotated[UserSession, Depends(require_admin)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    file: str = "",
) -> Response:
    data = parking.download_backup(file)
    return Response(
        content=data,
        media_type="application/json",
        headers={"Content-Disposition": f'attachment; filename="{Path(file).name}"'},
    )


@router.get("/api/v1/parking/backup-imports")
@router.get("/api/backup-imports")
@router.get("/backup-imports")
def parking_backup_imports(
    _: Annotated[UserSession, Depends(require_admin)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    data = parking.get_import_files()
    # parking отдаёт список в «items», UI панели ждёт «files».
    if "files" not in data and "items" in data:
        data = {**data, "files": data.get("items") or []}
    return data


@router.get("/api/v1/parking/import-download")
@router.get("/api/import-download")
@router.get("/import-download")
def parking_import_download(
    _: Annotated[UserSession, Depends(require_admin)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    file: str = "",
) -> Response:
    data = parking.download_import_file(file)
    return Response(
        content=data,
        media_type="text/csv",
        headers={"Content-Disposition": f'attachment; filename="{Path(file).name}"'},
    )


@router.get("/api/v1/parking/diagnostics")
@router.post("/api/v1/parking/diagnostics")
@router.get("/api/diagnostics")
@router.post("/api/diagnostics")
@router.get("/diagnostics")
@router.post("/diagnostics")
def parking_diagnostics(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_diagnostics()


@router.get("/api/v1/parking/sales/stats")
@router.get("/api/sales/stats")
@router.get("/sales/stats")
def parking_sales_stats(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    months: int = 0,
    refresh: str | int = 0,
) -> dict[str, Any]:
    ref_bool = refresh in ("1", 1, True, "true")
    return parking.get_sales_stats(months=months, refresh=ref_bool)


@router.get("/api/v1/parking/sales/report")
@router.get("/api/sales/report")
@router.get("/sales/report")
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


# ===========================================================================
# 6. ДОМОФОНИЯ (Beward DKS20211)
# ===========================================================================
@router.get("/api/v1/intercom/devices")
@router.get("/api/intercom/devices")
@router.get("/intercom/devices")
def intercom_devices(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return {"ok": intercom.is_available(), "devices": intercom.devices()}


@router.get("/api/v1/intercom/status")
@router.get("/api/intercom/status")
@router.get("/intercom/status")
def intercom_status(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str | None = None,
) -> list[dict[str, Any]]:
    return intercom.check(id)


@router.get("/api/v1/intercom/logs")
@router.get("/api/intercom/logs")
@router.get("/intercom/logs")
def intercom_logs(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    limit: int = 500,
) -> dict[str, Any]:
    return intercom.logs(id, limit=limit)


@router.get("/api/v1/intercom/logs-download")
@router.get("/api/intercom/logs-download")
@router.get("/intercom/logs-download")
def intercom_logs_download(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> Response:
    fname, text = intercom.logs_txt(id)
    return Response(
        content=text.encode("utf-8"),
        media_type="text/plain; charset=utf-8",
        headers={"Content-Disposition": f'attachment; filename="{fname}"'},
    )


@router.post("/api/v1/intercom/logs-collect")
@router.post("/api/intercom/logs-collect")
@router.post("/intercom/logs-collect")
def intercom_logs_collect(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return intercom.collect_logs()


@router.get("/api/v1/intercom/logfiles")
@router.get("/api/intercom/logfiles")
@router.get("/intercom/logfiles")
def intercom_logfiles(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> list[dict[str, Any]]:
    return intercom.log_files()


@router.get("/api/v1/intercom/logfiles-download")
@router.get("/api/intercom/logfiles-download")
@router.get("/intercom/logfiles-download")
def intercom_logfiles_download(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    file: str = "",
) -> Response:
    path = intercom.logs_dir / Path(file).name
    if not path.is_file():
        raise APIProblem(404, "file_not_found", "Файл не найден", f"Файл {file} не найден на диске")
    return Response(
        content=path.read_bytes(),
        media_type="text/plain; charset=utf-8",
        headers={"Content-Disposition": f'attachment; filename="{path.name}"'},
    )


@router.get("/api/v1/intercom/faces")
@router.get("/api/intercom/faces")
@router.get("/intercom/faces")
def intercom_faces(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    return intercom.faces_list(id)


@router.get("/api/v1/intercom/faces-search")
@router.get("/api/intercom/faces-search")
@router.get("/intercom/faces-search")
def intercom_faces_search(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    q: str = "",
) -> dict[str, Any]:
    return intercom.faces_search(q)


@router.get("/api/v1/intercom/face-photo")
@router.get("/api/intercom/face-photo")
@router.get("/intercom/face-photo")
def intercom_face_photo(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    face_id: str = "",
) -> Response:
    code, data, ctype = intercom.face_photo(id, face_id)
    return Response(content=data, status_code=code, media_type=ctype)


@router.get("/api/v1/intercom/faces-report")
@router.get("/api/intercom/faces-report")
@router.get("/intercom/faces-report")
def intercom_faces_report(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    photos: str = "1",
    download: str = "0",
) -> Response:
    html = intercom.faces_report(id, with_photos=photos != "0")
    headers = {"Content-Type": "text/html; charset=utf-8"}
    if download == "1":
        ts = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
        headers["Content-Disposition"] = f'attachment; filename="faces-{id}-{ts}.html"'
    return Response(content=html, media_type="text/html", headers=headers)


@router.get("/api/v1/intercom/faces-reports")
@router.get("/api/intercom/faces-reports")
@router.get("/intercom/faces-reports")
def intercom_faces_reports(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> HTMLResponse:
    return HTMLResponse(intercom.faces_report_index())


@router.post("/api/v1/intercom/faces-add")
@router.post("/api/intercom/faces-add")
@router.post("/intercom/faces-add")
async def intercom_faces_add(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    name: str = "",
    photo: UploadFile | None = None,
    photo_path: str = "",
    target: str = "one",
    gender: str = "0",
    phone: str = "",
    address: str = "",
) -> dict[str, Any]:
    photo_bytes = await photo.read() if photo else b""
    return intercom.faces_add(
        dev_id=id,
        name=name,
        photo_path=photo_path,
        target=target,
        photo_bytes=photo_bytes,
        gender=gender,
        phone=phone,
        address=address,
    )


@router.post("/api/v1/intercom/faces-set-photo")
@router.post("/api/intercom/faces-set-photo")
@router.post("/intercom/faces-set-photo")
async def intercom_faces_set_photo(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    face_id: str = "",
    name: str = "",
    photo: UploadFile | None = None,
) -> dict[str, Any]:
    photo_bytes = await photo.read() if photo else b""
    return intercom.faces_set_photo(dev_id=id, face_id=face_id, name=name, photo_bytes=photo_bytes)


@router.post("/api/v1/intercom/faces-remove")
@router.post("/api/intercom/faces-remove")
@router.post("/intercom/faces-remove")
def intercom_faces_remove(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    face_id: str = "",
) -> dict[str, Any]:
    return intercom.faces_remove(dev_id=id, face_id=face_id)


@router.post("/api/v1/intercom/faces-remove-name")
@router.post("/api/intercom/faces-remove-name")
@router.post("/intercom/faces-remove-name")
def intercom_faces_remove_name(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    q: str = "",
) -> dict[str, Any]:
    return intercom.faces_remove_by_name(query=q)


@router.get("/api/v1/intercom/ic-deals")
@router.get("/api/intercom/ic-deals")
@router.get("/intercom/ic-deals")
def intercom_ic_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    limit: int = 300,
) -> list[dict[str, Any]]:
    return intercom.ic_deals(limit=limit)


@router.get("/api/v1/intercom/ic-state")
@router.get("/api/intercom/ic-state")
@router.get("/intercom/ic-state")
def intercom_ic_state(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return intercom.ic_state()


@router.post("/api/v1/intercom/ic-run")
@router.post("/api/intercom/ic-run")
@router.post("/intercom/ic-run")
def intercom_ic_run(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    live: str = "0",
    limit: int = 20,
) -> dict[str, Any]:
    return intercom.ic_run_once(live=live == "1", limit=limit)


@router.post("/api/v1/intercom/ic-set")
@router.post("/api/intercom/ic-set")
@router.post("/intercom/ic-set")
def intercom_ic_set(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    action: str = "state",
    dry_run: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    dry_bool = dry_run == "1" if dry_run is not None else None
    return intercom.ic_set(action=action, dry_run=dry_bool, interval=interval)
