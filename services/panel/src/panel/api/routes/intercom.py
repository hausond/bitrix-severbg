"""Домофония (Beward)."""

from __future__ import annotations

import datetime
from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Request, Response, UploadFile
from fastapi.responses import HTMLResponse
from pydantic import BaseModel, Field

from panel.api.deps import (
    intercom_dep,
    store_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_admin, require_operator
from panel.auth import UserSession
from panel.intercom_service import IntercomService
from panel.jsonlog import get_current_request_id
from panel.store import Store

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


# ===========================================================================
# СЕРВИСНЫЕ КОДЫ ПАНЕЛЕЙ (Настройки → Домофон → Сервисные коды) — только admin
# ===========================================================================
class ServiceCodeItem(BaseModel):
    active: str = ""
    code: str = ""
    password: str = ""


class ServiceCodesWriteRequest(BaseModel):
    panel_id: str = Field(min_length=1)
    codes: dict[str, ServiceCodeItem] = Field(default_factory=dict)
    write_to_panel: bool = False


class ServiceCodesWriteManyRequest(BaseModel):
    panel_ids: list[str] = Field(default_factory=list)


@router.get("/api/v1/intercom/service-codes")
def intercom_service_codes(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Список сохранённых сервисных кодов (БД). При id= — только одна панель."""
    items = intercom.service_codes_list()
    if id:
        items = [x for x in items if x.get("panel_id") == id]
    return {"items": items}


@router.post("/api/v1/intercom/service-codes/collect")
def intercom_service_codes_collect(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Считывает сервисные коды с панели (одной или со всех) — без записи в БД."""
    return intercom.service_codes_collect(dev_id=id)


@router.post("/api/v1/intercom/service-codes/save")
def intercom_service_codes_save(
    items: list[dict[str, Any]],
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Сохраняет прочитанные коды в БД панели (без записи в устройства)."""
    res = intercom.service_codes_save(items, updated_by=session.user_login)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "service_codes_save",
        resource_id=str(res.get("saved", 0)),
        request_id=get_current_request_id(),
    )
    return res


@router.put("/api/v1/intercom/service-codes")
@router.post("/api/v1/intercom/service-codes/write")
def intercom_service_codes_write(
    body: ServiceCodesWriteRequest,
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Сохраняет коды в БД и (при write_to_panel) пишет их в саму панель."""
    codes = {k: v.model_dump() for k, v in body.codes.items()}
    intercom.service_codes_save(
        [{"panel_id": body.panel_id, "codes": codes, "source": "manual", "site": "", "entrance": "", "host": ""}],
        updated_by=session.user_login,
    )
    result: dict[str, Any] = {"ok": True, "saved": True}
    if body.write_to_panel:
        result["write"] = intercom.service_codes_write(body.panel_id, codes)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "service_codes_write",
        resource_id=body.panel_id,
        request_id=get_current_request_id(),
    )
    return result


@router.post("/api/v1/intercom/service-codes/generate")
def intercom_service_codes_generate(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Генерирует новые Code/Password (6 цифр) на 7 операций и сохраняет в БД.

    id задан — одна панель; пусто — все панели. В панели не пишет.
    """
    res = intercom.service_codes_generate(dev_id=id, updated_by=session.user_login)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "service_codes_generate",
        resource_id=id or "all",
        request_id=get_current_request_id(),
    )
    return res


@router.post("/api/v1/intercom/service-codes/write-all")
def intercom_service_codes_write_all(
    body: ServiceCodesWriteManyRequest,
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Записывает сохранённые в БД коды в панели (по списку id или во все)."""
    res = intercom.service_codes_write_many(body.panel_ids or None, updated_by=session.user_login)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "service_codes_write_all",
        resource_id=str(len(body.panel_ids) or "all"),
        request_id=get_current_request_id(),
    )
    return res


# ===========================================================================
# МЕТКИ MIFARE ПАНЕЛЕЙ (Настройки → Метки Mifare → Основные) — только admin
# ===========================================================================
@router.get("/api/v1/intercom/mifare")
def intercom_mifare(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Список сохранённых меток (БД). При id= — только одна панель."""
    items = intercom.mifare_list()
    if id:
        items = [x for x in items if x.get("panel_id") == id]
    return {"items": items}


@router.post("/api/v1/intercom/mifare/collect")
def intercom_mifare_collect(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Считывает метки с панели (одной или со всех) — без записи в БД."""
    return intercom.mifare_collect(dev_id=id)


@router.post("/api/v1/intercom/mifare/save")
def intercom_mifare_save(
    items: list[dict[str, Any]],
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Сохраняет прочитанные метки в БД панели (без записи в устройства)."""
    res = intercom.mifare_save(items, updated_by=session.user_login)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "mifare_save",
        resource_id=str(res.get("saved", 0)),
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/mifare/export")
def intercom_mifare_export(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> Response:
    """Экспорт CSV меток из панели (как кнопка Export в веб-интерфейсе панели)."""
    res = intercom.mifare_export_csv(id)
    if not res.get("ok"):
        raise APIProblem(502, "mifare_export_failed", str(res.get("error") or "экспорт не удался"))
    name = str(res.get("filename") or "dks_mifare.csv")
    return Response(
        content=(res.get("csv") or "").encode("utf-8"),
        media_type="text/csv; charset=utf-8",
        headers={"Content-Disposition": f'attachment; filename="{name}"'},
    )


@router.post("/api/v1/intercom/mifare/import")
async def intercom_mifare_import(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    id: str = "",
    file: UploadFile | None = None,
) -> dict[str, Any]:
    """Импорт CSV меток в панель (как кнопка Import в веб-интерфейсе панели)."""
    data = await file.read() if file else b""
    if not data:
        raise APIProblem(400, "validation_failed", "нужен CSV-файл меток")
    name = (file.filename if file else "") or "dks_mifare.csv"
    res = intercom.mifare_import_csv(id, data, filename=Path(name).name)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "mifare_import",
        resource_id=id,
        request_id=get_current_request_id(),
    )
    return res
