"""Парковки: резервные копии и файлы импорта камер."""

from __future__ import annotations

from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request, Response, UploadFile

from panel.adapters.parking import ParkingAdapter
from panel.api.deps import (
    parking_dep,
    store_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_admin, require_operator
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter()


@router.get("/api/v1/parking/backups")
def parking_backups(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> list[dict[str, Any]]:
    return parking.get_backups()


@router.get("/api/v1/parking/backup")
@router.get("/api/v1/parking/backup/state")
def parking_backup_state(
    _: Annotated[UserSession, Depends(require_operator)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
) -> dict[str, Any]:
    return parking.get_backup_settings()


@router.post("/api/v1/parking/backup/upload")
@router.post("/api/v1/parking/backup-upload")
async def parking_backup_upload(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    file: UploadFile | None = None,
) -> dict[str, Any]:
    """Загрузка своего файла бэкапа паркинга (для восстановления)."""
    data = await file.read() if file else b""
    if not data:
        raise APIProblem(400, "validation_failed", "нужен файл бэкапа")
    res = parking.upload_backup((file.filename if file else "") or "", data)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "backup_upload",
        resource_id=str(res.get("file") or ""),
        request_id=get_current_request_id(),
    )
    return res


@router.post("/api/v1/parking/backup")
@router.post("/api/v1/parking/backup/trigger")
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


@router.post("/api/v1/parking/backup/restore-groups")
@router.post("/api/v1/parking/backup-restore-groups")
def parking_backup_restore_groups(
    req: Request,
    session: Annotated[UserSession, Depends(require_admin)],
    store: Annotated[Store, Depends(store_dep)],
    parking: Annotated[ParkingAdapter, Depends(parking_dep)],
    file: str = "",
    camera: str | None = None,
    dry_run: str = "1",
) -> dict[str, Any]:
    """Восстановление конфигурации доступа камеры (группы) из бэкапа паркинга."""
    client_ip = get_client_ip(req)
    req_id = get_current_request_id()
    res = parking.restore_backup_groups(file_name=file, camera_id=camera, dry_run=dry_run == "1")
    store.add_audit(
        session.user_login, session.role, client_ip, "backup_restore_groups", resource_id=file, request_id=req_id
    )
    return res


@router.get("/api/v1/parking/backup-download")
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
