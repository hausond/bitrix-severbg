"""Маршруты API парковок (api/parking.v1.yaml).

Обработчики синхронные: FastAPI выполняет их в пуле потоков, а камеры и Битрикс24 отвечают
секундами (бэкап, диагностика, статистика продаж — минутами).
"""

from __future__ import annotations

import datetime as dt
import hashlib
import json
from collections.abc import Callable
from typing import Annotated, Any, Literal

from fastapi import APIRouter, Depends, Header, Query, Request
from fastapi import Path as PathParam
from fastapi.responses import FileResponse, JSONResponse, PlainTextResponse, Response
from pydantic import BaseModel, ConfigDict, Field

from parking import __version__
from parking.adapters.b24_client import B24Error
from parking.api.errors import APIProblem, problem_body
from parking.api.security import require_caller
from parking.domain.registry import CAMERAS
from parking.service import CameraError, ParkingService

Caller = Annotated[str, Depends(require_caller)]
IdemKey = Annotated[str, Header(alias="Idempotency-Key", min_length=1, max_length=200, pattern=r"^[A-Za-z0-9_.:-]+$")]
Limit = Annotated[int, Query(ge=1, le=1000)]
FileName = Annotated[str, PathParam(max_length=200, pattern=r"^[A-Za-z0-9_.-]+$")]

service_router = APIRouter()
router = APIRouter(prefix="/v1")


def svc(request: Request) -> ParkingService:
    service: ParkingService = request.app.state.service
    return service


Service = Annotated[ParkingService, Depends(svc)]


class _Body(BaseModel):
    model_config = ConfigDict(extra="forbid")


class AutosyncSettings(_Body):
    dry_run: bool | None = None
    interval: int | None = Field(default=None, ge=10, le=86400)


class AutosyncRunRequest(_Body):
    limit: int = Field(default=50, ge=1, le=50)
    stage: str = Field(default="C1:NEW", pattern=r"^([A-Za-z0-9_:]{1,50}|all)$")


class PlateOperationRequest(_Body):
    camera_id: str = Field(max_length=64)
    op: Literal["add", "remove", "change"]
    plate: str = Field(max_length=20)
    new_plate: str = Field(default="", max_length=20)
    place: str = Field(default="", max_length=50)
    owner: str = Field(default="", max_length=200)
    phone: str = Field(default="", max_length=50)


class BackupSettingsUpdate(_Body):
    dir: str | None = Field(default=None, max_length=500)
    time: str | None = Field(default=None, pattern=r"^[0-2][0-9]:[0-5][0-9]$")
    enabled: bool | None = None
    keep: int | None = Field(default=None, ge=0, le=1000)
    templates_dir: str | None = Field(default=None, max_length=500)


class RestoreRequest(_Body):
    camera_id: str | None = Field(default=None, max_length=64)
    remove_extra: bool = False
    dry_run: bool = True


class ReconcileRequest(_Body):
    days: int | None = Field(default=None, ge=1, le=365)
    camera_id: str | None = Field(default=None, max_length=64)


class ReconcileSettings(_Body):
    days: int = Field(ge=1, le=365)


def _camera(cam_id: str) -> dict[str, Any]:
    for c in CAMERAS:
        if c["id"] == cam_id:
            return c
    raise APIProblem(404, "camera_not_found", "Камера не найдена", f"камеры {cam_id} нет в реестре")


def _idempotent(
    service: ParkingService, caller: str, key: str, body: Any, action: Callable[[], dict[str, Any]]
) -> JSONResponse:
    """Выполняет изменяющее действие один раз на ключ (стандарт §6.5).

    Повтор с тем же ключом и телом — сохранённый ответ; тот же ключ с другим телом или пока
    первый запрос идёт — 409. Сбой действия сохраняется под ключом как 500: исход мог быть
    частичным, повторять вслепую нельзя (вызывающий проверяет состояние и берёт новый ключ).
    """
    digest = hashlib.sha256(json.dumps(body, sort_keys=True, ensure_ascii=False).encode()).hexdigest()
    state, code, saved = service.store.idempotency_begin(caller, key, digest)
    if state == "done":
        return JSONResponse(json.loads(saved), status_code=code, headers={"Idempotent-Replayed": "true"})
    if state == "mismatch":
        raise APIProblem(
            409,
            "conflict",
            "Ключ идемпотентности уже использован",
            "тот же Idempotency-Key пришёл с другим телом запроса",
        )
    if state == "pending":
        raise APIProblem(409, "conflict", "Запрос с этим ключом ещё выполняется")
    try:
        result = action()
    except Exception:
        problem = problem_body(
            500,
            "internal",
            "Внутренняя ошибка сервиса",
            "исход действия неизвестен — проверьте состояние перед повтором",
        )
        service.store.idempotency_finish(caller, key, 500, json.dumps(problem, ensure_ascii=False))
        raise
    service.store.idempotency_finish(caller, key, 200, json.dumps(result, ensure_ascii=False))
    return JSONResponse(result)


# ---------- служебные ----------
@service_router.get("/healthz")
def healthz() -> dict[str, Any]:
    return {"status": "ok", "service": "parking", "version": __version__, "time": dt.datetime.now(dt.UTC).isoformat()}


@service_router.get("/readyz")
def readyz(service: Service) -> JSONResponse:
    checks = []
    try:
        service.store._one("SELECT 1")
        checks.append({"name": "db", "ok": True})
    except Exception as exc:
        checks.append({"name": "db", "ok": False, "detail": type(exc).__name__})
    st = service.services.status()
    if getattr(service, "background", False):
        checks.append({"name": "monitor", "ok": bool(st["monitor_alive"])})
        checks.append({"name": "backup_scheduler", "ok": bool(st["scheduler_alive"])})
    ok = all(c["ok"] for c in checks)
    return JSONResponse({"status": "ready" if ok else "not_ready", "checks": checks}, status_code=200 if ok else 503)


@service_router.get("/metrics")
def metrics(service: Service) -> PlainTextResponse:
    cams = service.status(with_sessions=False)
    online = sum(1 for c in cams if c.get("ping_ok"))
    running = 1 if service.engine_is_running() else 0
    dry = 1 if service.store.get_setting("autosync_dry_run", "1") == "1" else 0
    lines = [
        "# HELP parking_cameras_total Total number of registered cameras",
        "# TYPE parking_cameras_total gauge",
        f"parking_cameras_total {len(cams)}",
        "# HELP parking_cameras_online Cameras reachable over TCP at the last check",
        "# TYPE parking_cameras_online gauge",
        f"parking_cameras_online {online}",
        "# HELP parking_plates_total Plates in the latest camera snapshots",
        "# TYPE parking_plates_total gauge",
        f"parking_plates_total {service.store.plates_total()}",
        "# HELP parking_autosync_running Autosync engine state (1=running, 0=stopped)",
        "# TYPE parking_autosync_running gauge",
        f"parking_autosync_running {running}",
        "# HELP parking_autosync_dry_run Dry run mode (1=dry_run, 0=live)",
        "# TYPE parking_autosync_dry_run gauge",
        f"parking_autosync_dry_run {dry}",
        "# HELP parking_deals_total Deals in the parking database",
        "# TYPE parking_deals_total gauge",
        f"parking_deals_total {service.store.deals_total()}",
        "# HELP parking_camera_ping_seconds TCP connect time at the last check",
        "# TYPE parking_camera_ping_seconds gauge",
    ]
    for c in cams:
        if c.get("ping_ms") is not None:
            lines.append(f'parking_camera_ping_seconds{{camera_id="{c["id"]}"}} {float(c["ping_ms"]) / 1000:.4f}')
    return PlainTextResponse("\n".join(lines) + "\n", media_type="text/plain; version=0.0.4; charset=utf-8")


# ---------- камеры ----------
@router.get("/cameras")
def list_cameras(_: Caller, service: Service) -> dict[str, Any]:
    return {"items": service.status()}


@router.get("/cameras/checks")
@router.post("/cameras/checks")
def run_camera_checks(_: Caller, service: Service) -> dict[str, Any]:
    items = service.check_all()
    return {"checked": len(items), "items": items}


@router.get("/cameras/{camera_id}/plates")
def get_plate_snapshot(camera_id: str, _: Caller, service: Service) -> dict[str, Any]:
    _camera(camera_id)
    return service.store.get_plates(camera_id) or {"ts": 0, "plates": []}


@router.get("/cameras/{camera_id}/plate-details")
def get_plate_details(camera_id: str, _: Caller, service: Service) -> dict[str, Any]:
    _camera(camera_id)
    return service.store.get_details(camera_id) or {"ts": 0, "details": []}


@router.post("/cameras/{camera_id}/plate-details/refresh")
def refresh_plate_details(camera_id: str, _: Caller, service: Service) -> dict[str, Any]:
    _camera(camera_id)
    try:
        return service.load_details(camera_id)
    except CameraError as exc:
        raise APIProblem(502, "upstream_unavailable", "Камера не ответила", str(exc)) from None


# ---------- заявки и журналы ----------
@router.get("/deals")
def list_deals(
    _: Caller, service: Service, status: Annotated[str | None, Query(max_length=20)] = None, limit: Limit = 300
) -> dict[str, Any]:
    return {"items": service.store.list_deals(limit, status)}


@router.get("/operations")
def list_operations(_: Caller, service: Service, limit: Limit = 300) -> dict[str, Any]:
    return {"items": service.store.list_requests(limit)}


@router.get("/operations/stats")
def get_operation_stats(_: Caller, service: Service) -> dict[str, Any]:
    return service.store.stats()


@router.get("/log")
def list_log(_: Caller, service: Service, limit: Limit = 200) -> dict[str, Any]:
    return {"items": service.store.list_log(limit)}


# ---------- автодобавление ----------
@router.get("/autosync")
def get_autosync(_: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_state()


@router.patch("/autosync")
def update_autosync(body: AutosyncSettings, _: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_set(dry_run=body.dry_run, interval=body.interval)


@router.post("/autosync/start")
def start_autosync(_: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_start()


@router.post("/autosync/stop")
def stop_autosync(_: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_stop()


@router.post("/autosync/clear-halt")
def clear_autosync_halt(_: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_clear_halt()


@router.post("/autosync/runs")
def run_autosync_once(
    caller: Caller, service: Service, key: IdemKey, body: AutosyncRunRequest | None = None
) -> JSONResponse:
    req = body or AutosyncRunRequest()
    return _idempotent(
        service, caller, key, req.model_dump(), lambda: service.autosync_run_once(limit=req.limit, stage=req.stage)
    )


@router.post("/autosync/reads")
def read_all_deals(_: Caller, service: Service) -> dict[str, Any]:
    return service.autosync_read_all()


# ---------- обратная сверка ----------
@router.get("/reconcile")
def get_reconcile(_: Caller, service: Service) -> dict[str, Any]:
    """Настройки и последний отчёт обратной сверки (камера ↔ заявки)."""
    return service.reconcile_state()


@router.post("/reconcile")
def run_reconcile(caller: Caller, service: Service, key: IdemKey, body: ReconcileRequest | None = None) -> JSONResponse:
    """Запускает обратную сверку (только отчёт; в камерах ничего не меняется)."""
    req = body or ReconcileRequest()
    body_dump = req.model_dump()
    return _idempotent(service, caller, key, body_dump, lambda: service.run_reconcile(
        days=req.days, camera_id=req.camera_id))


@router.post("/reconcile-set")
def set_reconcile(_: Caller, service: Service, body: ReconcileSettings) -> dict[str, Any]:
    """Задаёт окно сверки в днях."""
    return service.reconcile_set_days(body.days)


# ---------- ручные операции ----------
@router.post("/plate-operations")
def apply_plate_operation(body: PlateOperationRequest, caller: Caller, service: Service, key: IdemKey) -> JSONResponse:
    from parking.actions import apply_op

    def run() -> dict[str, Any]:
        res: dict[str, Any] = apply_op(
            cam_id=body.camera_id,
            op=body.op,
            plate=body.plate,
            new_plate=body.new_plate,
            place=body.place,
            owner=body.owner,
            phone=body.phone,
            mode="manual",
            store=service.store,
            dry_run=False,
        )
        return res

    return _idempotent(service, caller, key, body.model_dump(), run)


# ---------- бэкапы ----------
@router.get("/backups")
def list_backups(_: Caller, service: Service) -> dict[str, Any]:
    return {"items": service.backup_list()}


@router.post("/backups")
def create_backup(_: Caller, service: Service) -> dict[str, Any]:
    return service.backup_run()


@router.post("/backups/upload")
async def upload_backup(
    request: Request, _: Caller, service: Service, filename: str = Query(default="")
) -> dict[str, Any]:
    """Загрузка своего файла бэкапа (сырое тело JSON) для последующего восстановления.

    Имя файла — в query-параметре `filename` (без multipart, чтобы не тянуть лишнюю зависимость).
    """
    data = await request.body()
    if not data:
        raise APIProblem(400, "validation_failed", "нужен файл бэкапа")
    res = service.backup_upload(filename, data)
    if not res.get("ok"):
        raise APIProblem(400, "validation_failed", res.get("error") or "некорректный файл")
    return res


@router.get("/backup-settings")
def get_backup_settings(_: Caller, service: Service) -> dict[str, Any]:
    return service.backup_state()


@router.patch("/backup-settings")
def update_backup_settings(body: BackupSettingsUpdate, _: Caller, service: Service) -> dict[str, Any]:
    return service.backup_set(body.dir, body.time, body.enabled, keep=body.keep, templates=body.templates_dir)


@router.get("/backups/{file_name}")
def download_backup(file_name: FileName, _: Caller, service: Service) -> Response:
    path = service.backup_file(file_name)
    if path is None:
        raise APIProblem(404, "file_not_found", "Файл не найден", f"бэкапа {file_name} нет")
    return FileResponse(path, media_type="application/octet-stream", filename=path.name)


@router.post("/backups/{file_name}/restore")
def restore_backup(
    file_name: FileName, body: RestoreRequest, caller: Caller, service: Service, key: IdemKey
) -> JSONResponse:
    if service.backup_file(file_name) is None:
        raise APIProblem(404, "file_not_found", "Файл не найден", f"бэкапа {file_name} нет")

    def run() -> dict[str, Any]:
        res = service.backup_restore(file_name, body.camera_id, remove_extra=body.remove_extra, dry_run=body.dry_run)
        return res or {}

    return _idempotent(service, caller, key, {"file": file_name, **body.model_dump()}, run)


@router.post("/backups/{file_name}/restore-groups")
def restore_groups(
    file_name: FileName, body: RestoreRequest, caller: Caller, service: Service, key: IdemKey
) -> JSONResponse:
    """Восстановление конфигурации доступа камеры (группы) из бекапа."""
    if service.backup_file(file_name) is None:
        raise APIProblem(404, "file_not_found", "Файл не найден", f"бэкапа {file_name} нет")

    def run() -> dict[str, Any]:
        return service.backup_restore_groups(file_name, body.camera_id, dry_run=body.dry_run) or {}

    return _idempotent(service, caller, key, {"file": file_name, **body.model_dump()}, run)


@router.get("/import-files")
def list_import_files(_: Caller, service: Service) -> dict[str, Any]:
    return {"dir": service.import_dir(), "items": service.import_files()}


@router.get("/import-files/{file_name}")
def download_import_file(file_name: FileName, _: Caller, service: Service) -> Response:
    path = service.import_file(file_name)
    if path is None:
        raise APIProblem(404, "file_not_found", "Файл не найден", f"файла {file_name} нет")
    return FileResponse(path, media_type="application/octet-stream", filename=path.name)


# ---------- отчёты ----------
@router.get("/diagnostics")
@router.post("/diagnostics")
def run_diagnostics(_: Caller, service: Service) -> dict[str, Any]:
    return service.diagnostics()


@router.get("/sales/stats")
def get_sales_stats(
    _: Caller, service: Service, months: Annotated[int, Query(ge=0, le=120)] = 0, refresh: bool = False
) -> dict[str, Any]:
    try:
        res = service.sales_stats(months=months, refresh=refresh)
    except B24Error as exc:
        raise APIProblem(502, "upstream_unavailable", "Битрикс24 недоступен", str(exc)) from None
    if res.get("error"):
        raise APIProblem(502, "upstream_unavailable", "Статистика продаж не собрана", str(res["error"]))
    return res
