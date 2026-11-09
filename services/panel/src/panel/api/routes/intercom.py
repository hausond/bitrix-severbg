"""Домофония (Beward)."""

from __future__ import annotations

import datetime
from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Response, UploadFile
from fastapi.responses import HTMLResponse

from panel.api.deps import (
    intercom_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import require_admin, require_operator
from panel.auth import UserSession
from panel.intercom_service import IntercomService

router = APIRouter()


# ===========================================================================
# 6. ДОМОФОНИЯ (Beward DKS20211)
# ===========================================================================
@router.get("/api/v1/intercom/devices")
def intercom_devices(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return {"ok": intercom.is_available(), "devices": intercom.devices()}


@router.get("/api/v1/intercom/status")
def intercom_status(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str | None = None,
) -> list[dict[str, Any]]:
    return intercom.check(id)


@router.get("/api/v1/intercom/logs")
def intercom_logs(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    limit: int = 500,
) -> dict[str, Any]:
    return intercom.logs(id, limit=limit)


@router.get("/api/v1/intercom/logs-download")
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
def intercom_logs_collect(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return intercom.collect_logs()


@router.get("/api/v1/intercom/logfiles")
def intercom_logfiles(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> list[dict[str, Any]]:
    return intercom.log_files()


@router.get("/api/v1/intercom/logfiles-download")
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
def intercom_faces(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    return intercom.faces_list(id)


@router.get("/api/v1/intercom/faces-search")
def intercom_faces_search(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    q: str = "",
) -> dict[str, Any]:
    return intercom.faces_search(q)


@router.get("/api/v1/intercom/face-photo")
def intercom_face_photo(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    face_id: str = "",
) -> Response:
    code, data, ctype = intercom.face_photo(id, face_id)
    return Response(content=data, status_code=code, media_type=ctype)


@router.get("/api/v1/intercom/faces-report")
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
def intercom_faces_reports(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> HTMLResponse:
    return HTMLResponse(intercom.faces_report_index())


@router.post("/api/v1/intercom/faces-add")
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
def intercom_faces_remove(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    face_id: str = "",
) -> dict[str, Any]:
    return intercom.faces_remove(dev_id=id, face_id=face_id)


@router.post("/api/v1/intercom/faces-remove-name")
def intercom_faces_remove_name(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    q: str = "",
) -> dict[str, Any]:
    return intercom.faces_remove_by_name(query=q)


@router.get("/api/v1/intercom/ic-deals")
def intercom_ic_deals(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    limit: int = 300,
) -> list[dict[str, Any]]:
    return intercom.ic_deals(limit=limit)


@router.get("/api/v1/intercom/ic-state")
def intercom_ic_state(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return intercom.ic_state()


@router.post("/api/v1/intercom/ic-run")
def intercom_ic_run(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    live: str = "0",
    limit: int = 20,
) -> dict[str, Any]:
    return intercom.ic_run_once(live=live == "1", limit=limit)


@router.post("/api/v1/intercom/ic-set")
def intercom_ic_set(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    action: str = "state",
    dry_run: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    dry_bool = dry_run == "1" if dry_run is not None else None
    return intercom.ic_set(action=action, dry_run=dry_bool, interval=interval)
