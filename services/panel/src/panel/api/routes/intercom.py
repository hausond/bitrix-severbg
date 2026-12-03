"""Домофония (Beward)."""

from __future__ import annotations

import datetime
import re
from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends, Query, Request, Response, UploadFile
from fastapi.responses import HTMLResponse
from pydantic import BaseModel, Field

from panel.api.deps import (
    intercom_dep,
    store_dep,
)
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, operator_action, require_admin, require_operator
from panel.auth import UserSession
from panel.intercom_service import IntercomService
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter()


# ===========================================================================
# 6. ДОМОФОНИЯ (Beward DKS20211)
# ===========================================================================
# Действия модуля домофонии в аудите (кто пользовался/менял настройки).
INTERCOM_AUDIT_ACTIONS = {
    "intercom_devices": "просмотр устройств",
    "intercom_status": "проверка панелей",
    "intercom_logs": "просмотр лога панели",
    "intercom_faces": "просмотр лиц",
    "intercom_face_photo": "просмотр фото лица",
    "intercom_faces_search": "поиск лиц",
    "intercom_deals": "просмотр заявок",
    "mifare_save": "сохранение меток Mifare",
    "mifare_import": "импорт меток Mifare",
    "mifare_export": "экспорт меток Mifare",
    "mifare_scan_on": "режим сканирования ключей ВКЛ",
    "mifare_scan_off": "режим сканирования ключей ВЫКЛ",
    "service_codes_save": "сохранение сервисных кодов",
    "service_codes_write": "запись кодов в панель",
    "service_codes_generate": "генерация сервисных кодов",
    "service_codes_write_all": "запись кодов во все панели",
    "ktotam_resident_update": "правка жильца в КТО-ТАМ",
    "ktotam_resident_delete": "удаление собственника в КТО-ТАМ",
}


@router.get("/api/v1/intercom/journal")
def intercom_journal(
    _: Annotated[UserSession, Depends(require_operator)],
    store: Annotated[Store, Depends(store_dep)],
    limit: Annotated[int, Query(ge=1, le=2000)] = 500,
) -> dict[str, Any]:
    """Журнал домофонии: действия пользователей (аудит) + технические события (лог)."""
    audit = store.list_audit(limit=limit)
    actions = []
    for r in audit:
        act = r.get("action") or ""
        if act in INTERCOM_AUDIT_ACTIONS:
            actions.append(
                {
                    "ts": r.get("ts"),
                    "user": r.get("user_login") or "",
                    "role": r.get("role") or "",
                    "ip": r.get("ip_address") or "",
                    "action": act,
                    "label": INTERCOM_AUDIT_ACTIONS[act],
                    "resource_id": r.get("resource_id") or "",
                    "details": r.get("details") or "",
                }
            )
    log = store.list_log(limit=limit)
    tech = [
        {
            "ts": x.get("ts"),
            "level": x.get("level") or "",
            "source": x.get("source") or "",
            "message": x.get("message") or "",
        }
        for x in log
        if (x.get("source") or "") == "intercom"
    ]
    return {"actions": actions, "events": tech, "actions_count": len(actions), "events_count": len(tech)}


@router.get("/api/v1/intercom/devices")
def intercom_devices(
    _: Annotated[UserSession, Depends(operator_action("intercom_devices", "просмотр устройств"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return {"ok": intercom.is_available(), "devices": intercom.devices()}


class IntercomDeviceAdd(BaseModel):
    site: str = Field(..., min_length=1, max_length=200)
    entrance: str = Field(default="", max_length=100)
    host: str = Field(..., min_length=1, max_length=200)
    user: str = Field(default="admin", max_length=100)
    password: str = Field(default="", max_length=200)
    ktotam_idi: str = Field(default="", max_length=50)
    kind: str = Field(default="beward", max_length=20)


@router.post("/api/v1/intercom/devices")
def intercom_device_add(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    body: IntercomDeviceAdd,
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Добавить домофон (панель) в систему — доступно администратору."""
    res = intercom.device_add(
        site=body.site,
        entrance=body.entrance,
        host=body.host,
        user=body.user,
        password=body.password,
        ktotam_idi=body.ktotam_idi,
        kind=body.kind,
    )
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "intercom_device_add",
        resource_id=body.host,
        request_id=get_current_request_id(),
    )
    return res


@router.delete("/api/v1/intercom/devices")
def intercom_device_remove(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    host: str = "",
) -> dict[str, Any]:
    """Удалить домофон, добавленный через панель (по host)."""
    res = intercom.device_remove(host)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "intercom_device_remove",
        resource_id=host,
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/firmware")
def intercom_firmware(
    _: Annotated[UserSession, Depends(operator_action("intercom_firmware", "чтение версии прошивки"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Версия прошивки/модель панели (CGI systeminfo)."""
    return intercom.device_firmware(id)


@router.post("/api/v1/intercom/backup/make")
def intercom_backup_make(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Бэкап всех панелей одной кнопкой (конфиг + метки + коды)."""
    res = intercom.backup_make()
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "intercom_backup_make",
        resource_id=str(res.get("file") or ""),
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/backup/list")
def intercom_backup_list(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> list[dict[str, Any]]:
    """Список бэкапов домофонии."""
    return intercom.backup_list()


@router.get("/api/v1/intercom/backup-share/state")
def intercom_backup_share_state(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Настройки автобекапа домофонов в сетевую шару (SMB)."""
    return intercom.backup_share_state()


class BackupShareSet(BaseModel):
    """Тело изменения настроек автобекапа в шару (все поля необязательны)."""

    on: bool | None = None
    time: str | None = None
    keep: int | None = None
    host: str | None = None
    share: str | None = None
    path: str | None = None
    user: str | None = None
    # password: не задано в теле — не менять; "" — очистить; иначе — новое значение.
    password: str | None = None
    domain: str | None = None
    port: int | None = None


@router.post("/api/v1/intercom/backup-share/set")
def intercom_backup_share_set(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    body: BackupShareSet,
) -> dict[str, Any]:
    """Меняет настройки автобекапа в шару: расписание, папка и учётные данные.

    Пароль принимается в теле и в аудит/ответ не попадает. Значения из тела
    заменяют сохранённые; отсутствующие — не меняются.
    """
    res = intercom.backup_share_set(
        on=body.on, time_=body.time, keep=body.keep,
        host=body.host, share=body.share, path=body.path,
        user=body.user, password=body.password, domain=body.domain, port=body.port,
    )
    # В аудит — что изменено (без значений), пароль не упоминаем.
    changed = ",".join(f for f, v in {
        "on": body.on, "time": body.time, "keep": body.keep, "host": body.host,
        "share": body.share, "path": body.path, "user": body.user,
        "password": body.password, "domain": body.domain, "port": body.port,
    }.items() if v is not None)
    store.add_audit(
        session.user_login, session.role, get_client_ip(req),
        "intercom_backup_share_set", resource_id="",
        details=f"fields={changed}",
        request_id=get_current_request_id(),
    )
    return res


@router.post("/api/v1/intercom/backup-share/test")
def intercom_backup_share_test(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Проверка подключения к шаре с текущими настройками (создать/прочитать папку)."""
    return intercom.backup_share_test()


@router.post("/api/v1/intercom/backup-share/run")
def intercom_backup_share_run(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Снимает бэкапы всех панелей и кладёт их в сетевую шару (сейчас)."""
    res = intercom.backup_share_run()
    store.add_audit(
        session.user_login, session.role, get_client_ip(req),
        "intercom_backup_share_run", resource_id="",
        details=f"ok={res.get('ok')} written={res.get('written')} errors={res.get('errors')}",
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/backup/imports")
@router.get("/api/v1/intercom/backup-imports")
def intercom_backup_imports(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Файлы для прямой загрузки в панель (CSV меток) — в обход панели."""
    return intercom.backup_import_files()


@router.get("/api/v1/intercom/import-download")
def intercom_import_download(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    file: str = "",
) -> Response:
    """Скачать CSV меток для прямой загрузки в панель."""
    path = intercom.backup_import_path(file)
    if not path:
        raise APIProblem(404, "file_not_found", "Файл не найден")
    return Response(
        content=Path(path).read_bytes(),
        media_type="text/csv",
        headers={"Content-Disposition": f'attachment; filename="{Path(path).name}"'},
    )


@router.get("/api/v1/intercom/backup/download")
def intercom_backup_download(
    _: Annotated[UserSession, Depends(require_admin)],
    file: str = "",
) -> Response:
    """Скачать файл бэкапа домофонии."""
    import backup as ic_backup  # type: ignore[import-not-found]

    path = Path(ic_backup.DEFAULT_BACKUP_DIR) / Path(file).name
    if not path.is_file():
        raise APIProblem(404, "file_not_found", "Файл бэкапа не найден")
    return Response(
        content=path.read_bytes(),
        media_type="application/json",
        headers={"Content-Disposition": f'attachment; filename="{path.name}"'},
    )


@router.post("/api/v1/intercom/backup/restore")
def intercom_backup_restore(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    file: str = "",
    panel_id: str = "",
    dry_run: str = "1",
) -> dict[str, Any]:
    """Восстановление из бэкапа домофонии (по умолчанию теневой режим)."""
    res = intercom.backup_restore(file, panel_id=panel_id, dry_run=dry_run == "1")
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "intercom_backup_restore",
        resource_id=file,
        details=f"panel={panel_id} dry_run={dry_run}",
        request_id=get_current_request_id(),
    )
    return res


@router.post("/api/v1/intercom/backup/upload")
async def intercom_backup_upload(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    file: UploadFile | None = None,
) -> dict[str, Any]:
    """Загрузить свой файл бэкапа в систему (для восстановления)."""
    data = await file.read() if file else b""
    if not data:
        raise APIProblem(400, "validation_failed", "нужен файл бэкапа")
    import backup as ic_backup

    backup_dir = Path(ic_backup.DEFAULT_BACKUP_DIR)
    backup_dir.mkdir(parents=True, exist_ok=True)
    name = Path((file.filename if file else "") or "intercom-backup.json").name
    (backup_dir / name).write_bytes(data)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "intercom_backup_upload",
        resource_id=name,
        request_id=get_current_request_id(),
    )
    return {"ok": True, "file": name}


@router.get("/api/v1/intercom/status")
def intercom_status(
    _: Annotated[UserSession, Depends(operator_action("intercom_status", "проверка панелей"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str | None = None,
) -> list[dict[str, Any]]:
    return intercom.check(id)


@router.get("/api/v1/intercom/logs")
def intercom_logs(
    _: Annotated[UserSession, Depends(operator_action("intercom_logs", "просмотр лога панели"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
    limit: Annotated[int, Query(ge=1, le=5000)] = 500,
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
    _: Annotated[UserSession, Depends(operator_action("intercom_faces", "просмотр лиц"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    return intercom.faces_list(id)


@router.get("/api/v1/intercom/faces-search")
def intercom_faces_search(
    _: Annotated[UserSession, Depends(operator_action("intercom_faces_search", "поиск лиц"))],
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
        safe_id = re.sub(r"[^A-Za-z0-9_-]", "", id)[:40]
        headers["Content-Disposition"] = f'attachment; filename="faces-{safe_id}-{ts}.html"'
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
    limit: Annotated[int, Query(ge=1, le=2000)] = 300,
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
    limit: Annotated[int, Query(ge=1, le=500)] = 20,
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
# ПРОВЕДЕНИЕ ЗАЯВОК ПО КОДАМ КТО-ТАМ (движок codeadd, теневой/боевой)
# ===========================================================================
@router.get("/api/v1/intercom/ic-code-state")
def intercom_ic_code_state(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    return intercom.ic_code_state()


@router.post("/api/v1/intercom/ic-code-run")
def intercom_ic_code_run(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    live: str = "0",
    limit: Annotated[int, Query(ge=1, le=500)] = 20,
) -> dict[str, Any]:
    return intercom.ic_code_run_once(live=live == "1", limit=limit)


@router.post("/api/v1/intercom/ic-code-set")
def intercom_ic_code_set(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    action: str = "state",
    dry_run: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    dry_bool = dry_run == "1" if dry_run is not None else None
    return intercom.ic_code_set(action=action, dry_run=dry_bool, interval=interval)


# ===========================================================================
# ПОСТОЯННЫЙ МОНИТОРИНГ ПАНЕЛЕЙ (фоновая проверка всех устройств)
# ===========================================================================
@router.post("/api/v1/intercom/mifare/poll-set")
def intercom_mifare_poll_set(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    on: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    """Автосбор меток Mifare: включение/выключение и интервал (в составе монитора панелей)."""
    on_bool = (on == "1") if on is not None else None
    return intercom.mifare_poll_set(on=on_bool, interval=interval)


# ===========================================================================
# СОБЫТИЯ ДОМОФОНИИ (сводная лента логов со всех панелей)
# ===========================================================================
@router.get("/api/v1/intercom/events")
def intercom_events(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    panel_id: str = "",
    site: str = "",
    entrance: str = "",
    category: str = "",
    date_from: str = "",
    date_to: str = "",
    query: str = "",
    ack: str = "",
    limit: Annotated[int, Query(ge=1, le=2000)] = 500,
) -> dict[str, Any]:
    """События домофонии с фильтрами (объект, подъезд, категория, период, поиск) + KPI."""
    return intercom.events_list(panel_id=panel_id, site=site, entrance=entrance,
                                category=category, date_from=date_from, date_to=date_to,
                                query=query, ack=ack, limit=limit)


@router.post("/api/v1/intercom/events/collect")
def intercom_events_collect(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Собирает логи панелей (одной или всех) и сохраняет события в БД."""
    return intercom.events_collect(dev_id=id)


@router.get("/api/v1/intercom/events/export")
def intercom_events_export(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    panel_id: str = "",
    site: str = "",
    entrance: str = "",
    category: str = "",
    date_from: str = "",
    date_to: str = "",
    query: str = "",
    ack: str = "",
) -> Response:
    """Выгрузка событий в CSV с учётом фильтров."""
    csv = intercom.events_csv(panel_id=panel_id, site=site, entrance=entrance,
                              category=category, date_from=date_from, date_to=date_to,
                              query=query, ack=ack)
    return Response(content="\ufeff" + csv, media_type="text/csv; charset=utf-8",
                    headers={"Content-Disposition": "attachment; filename=intercom_events.csv"})


@router.post("/api/v1/intercom/events/ack")
def intercom_events_ack(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    ids: list[int],
) -> dict[str, Any]:
    """Подтверждает выбранные события."""
    return intercom.events_ack(ids, who=session.user_login)


@router.post("/api/v1/intercom/events/poll-set")
def intercom_events_poll_set(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    on: str | None = None,
    interval: int | None = None,
) -> dict[str, Any]:
    """Автосбор событий домофонии: включение/выключение и интервал (в составе монитора панелей)."""
    on_bool = (on == "1") if on is not None else None
    return intercom.events_poll_set(on=on_bool, interval=interval)


# ===========================================================================
# ВРЕМЯ ПАНЕЛЕЙ (диагностика расхождения и синхронизация)
# ===========================================================================
@router.get("/api/v1/intercom/panels-time")
def intercom_panels_time(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Время панелей и расхождение с нашим (Екб). id= — одна панель."""
    return intercom.panels_time(dev_id=id)


@router.post("/api/v1/intercom/panels-time/sync")
def intercom_panels_time_sync(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Устанавливает на панелях наше текущее время (Екб). id= — одна панель."""
    res = intercom.panels_time_sync(dev_id=id)
    store.add_audit(
        session.user_login, session.role, get_client_ip(req),
        "panels_time_sync", resource_id=(id or "all"),
        details=f"успешно {res.get('done')} из {int(res.get('done', 0)) + int(res.get('fail', 0))}",
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/monitor")
def intercom_monitor_status(
    _: Annotated[UserSession, Depends(require_operator)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Состояние фонового мониторинга: идёт ли опрос, интервал и итог последнего круга."""
    return intercom.monitor_status()


@router.post("/api/v1/intercom/monitor/start")
def intercom_monitor_start(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    interval: int = 60,
) -> dict[str, Any]:
    """Включает постоянный мониторинг всех панелей с заданным интервалом (сек)."""
    return intercom.monitor_start(interval=interval)


@router.post("/api/v1/intercom/monitor/stop")
def intercom_monitor_stop(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Останавливает фоновый мониторинг."""
    return intercom.monitor_stop()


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


@router.post("/api/v1/intercom/mifare/scan")
def intercom_mifare_scan(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    id: str = "",
    on: str = "1",
) -> dict[str, Any]:
    """Режим чтения ключей на панели (кнопка «Сканировать»): on=1 включить, on=0 выключить.

    Пока режим включён, панель записывает поднесённый к ней ключ (по одному за включение).
    """
    res = intercom.mifare_scan(id, on == "1")
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "mifare_scan_on" if on == "1" else "mifare_scan_off",
        resource_id=id,
        request_id=get_current_request_id(),
    )
    return res


@router.get("/api/v1/intercom/mifare/scan-status")
def intercom_mifare_scan_status(
    _: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    id: str = "",
) -> dict[str, Any]:
    """Состояние режима чтения (on/off) и число меток панели — для отслеживания записи."""
    return intercom.mifare_scan_status(id)


# ===========================================================================
# КТО-ТАМ (платформа кодов доступа): ПРОСМОТР — доступен всем пользователям (operator+)
# ===========================================================================
@router.get("/api/v1/intercom/ktotam/status")
def intercom_ktotam_status(
    _: Annotated[UserSession, Depends(operator_action("ktotam_status", "открытие раздела КТО-ТАМ"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Доступность КТО-ТАМ: вход, организация, число домов/устройств."""
    return intercom.ktotam_status()


@router.get("/api/v1/intercom/ktotam/tree")
def intercom_ktotam_tree(
    _: Annotated[UserSession, Depends(operator_action("ktotam_tree", "просмотр дерева КТО-ТАМ"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
) -> dict[str, Any]:
    """Дерево объектов КТО-ТАМ: улица → дом → устройства (просмотр)."""
    return intercom.ktotam_tree()


@router.get("/api/v1/intercom/ktotam/codes")
def intercom_ktotam_codes(
    _: Annotated[UserSession, Depends(operator_action("ktotam_codes", "просмотр кодов КТО-ТАМ"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    device_id: str = "",
    building_id: str = "",
    apartment: str = "",
    fullname: str = "",
    limit: Annotated[int, Query(ge=1, le=1000)] = 200,
) -> dict[str, Any]:
    """Коды доступа КТО-ТАМ (просмотр) по устройству/дому/квартире/жильцу."""
    return intercom.ktotam_codes(
        device_id=device_id, building_id=building_id, apartment=apartment, fullname=fullname, limit=limit
    )


@router.get("/api/v1/intercom/ktotam/residents")
def intercom_ktotam_residents(
    _: Annotated[UserSession, Depends(operator_action("ktotam_residents", "поиск жильцов КТО-ТАМ"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    q: str = "",
    device_id: str = "",
    limit: Annotated[int, Query(ge=1, le=1000)] = 100,
) -> dict[str, Any]:
    """Поиск жильцов КТО-ТАМ по ФИО (просмотр)."""
    return intercom.ktotam_residents(fio=q, device_id=device_id, limit=limit)


@router.get("/api/v1/intercom/ktotam/table")
def intercom_ktotam_table(
    _: Annotated[UserSession, Depends(operator_action("ktotam_table", "просмотр таблицы квартир КТО-ТАМ"))],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    device_id: str = "",
    building_id: str = "",
) -> dict[str, Any]:
    """Полная таблица панели: все квартиры (ФИО/телефон) + дверные коды (просмотр)."""
    return intercom.ktotam_table(device_id=device_id, building_id=building_id)


class KtoTamResidentUpdate(BaseModel):
    apartment_id: str = Field(..., min_length=1)
    user_id: str = ""
    apartment_number: str = ""
    lastname: str = ""
    firstname: str = ""
    patronymic: str = ""
    phone: str = ""


@router.post("/api/v1/intercom/ktotam/resident/update")
def intercom_ktotam_resident_update(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    body: KtoTamResidentUpdate,
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
) -> dict[str, Any]:
    """Правка ФИО/телефона собственника в КТО-ТАМ (только администратор)."""
    res = intercom.ktotam_update_resident(
        apartment_id=body.apartment_id,
        user_id=body.user_id,
        apartment_number=body.apartment_number,
        lastname=body.lastname,
        firstname=body.firstname,
        patronymic=body.patronymic,
        phone=body.phone,
    )
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "ktotam_resident_update",
        resource_id=body.apartment_id,
        request_id=get_current_request_id(),
    )
    return res


@router.post("/api/v1/intercom/ktotam/resident/delete")
def intercom_ktotam_resident_delete(
    session: Annotated[UserSession, Depends(require_admin)],
    intercom: Annotated[IntercomService, Depends(intercom_dep)],
    req: Request,
    store: Annotated[Store, Depends(store_dep)],
    apartment_id: str = "",
) -> dict[str, Any]:
    """Удаление собственника (деактивация квартиры) в КТО-ТАМ (только администратор)."""
    if not apartment_id:
        raise APIProblem(400, "validation_failed", "нужен apartment_id")
    res = intercom.ktotam_deactivate_apartment(apartment_id=apartment_id)
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        "ktotam_resident_delete",
        resource_id=apartment_id,
        request_id=get_current_request_id(),
    )
    return res
