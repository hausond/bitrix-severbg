"""Раздел «Администрирование ПК»: проксирование в pc-admin (api/pc-admin.v1.yaml) с проверкой роли и аудитом.

Доступ — роли pc_admin и admin. Имя вошедшего администратора уходит в pc-admin как X-Actor.
Каждое изменяющее действие пишется и в аудит панели, и в аудит pc-admin.
"""

from __future__ import annotations

import re
from datetime import UTC, datetime
from typing import Annotated, Any, Literal

from fastapi import APIRouter, Depends, Query, Request, Response
from fastapi.responses import JSONResponse, StreamingResponse
from pydantic import BaseModel, ConfigDict, Field, SecretStr, StrictBool, field_validator, model_validator

from panel.adapters.pc_admin import PcAdminAdapter, PcAdminError
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_admin, require_pc_admin
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter(prefix="/api/v1/pcadmin")

_MACHINE_ID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
MAX_CSV_BYTES = 256 * 1024


def pc_admin_dep(request: Request) -> PcAdminAdapter:
    return request.app.state.pc_admin  # type: ignore[no-any-return]


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


Session = Annotated[UserSession, Depends(require_pc_admin)]
# Опасные действия над роутерами (ограничение SSH): только роль admin.
AdminSession = Annotated[UserSession, Depends(require_admin)]
Pc = Annotated[PcAdminAdapter, Depends(pc_admin_dep)]
StoreDep = Annotated[Store, Depends(store_dep)]


def _machine_id(machine_id: str) -> str:
    if not _MACHINE_ID.match(machine_id):
        raise APIProblem(400, "validation_failed", "Неверный идентификатор машины")
    return machine_id


def _call(pc: PcAdminAdapter, session: UserSession, method: str, path: str, **kwargs: Any) -> Any:
    """Вызов pc-admin: ошибка сервиса становится ответом панели с тем же кодом и текстом."""
    try:
        return pc.request(method, path, actor=session.user_login, request_id=get_current_request_id(), **kwargs)
    except PcAdminError as exc:
        headers = {"Retry-After": exc.retry_after} if exc.retry_after else None
        raise APIProblem(exc.status, exc.code, exc.title, exc.detail, headers) from None


def _audit(
    store: Store, session: UserSession, req: Request, action: str, resource: str = "", details: str = ""
) -> None:
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        action,
        resource_id=resource,
        details=details,
        request_id=get_current_request_id(),
    )


# --- сведения и реестр -------------------------------------------------------------------------
@router.get("/info")
def info(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/info")


class PollToggleBody(BaseModel):
    """Рабочий выключатель автоопроса: поле обязательное, других полей нет."""

    model_config = ConfigDict(extra="forbid")

    enabled: StrictBool


@router.get("/poll")
def get_poll(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/poll")


@router.put("/poll")
def set_poll(body: PollToggleBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Имя администратора уходит в pc-admin как X-Actor (его аудит), в аудит панели — само действие и новое состояние.
    _audit(store, session, req, "pcadmin_poll_toggle", details="resume" if body.enabled else "pause")
    return _call(
        pc,
        session,
        "PUT",
        "/v1/poll",
        json={"enabled": body.enabled},
        idempotency_action="poll-toggle",
    )


@router.get("/machines")
def list_machines(
    session: Session,
    pc: Pc,
    group: str | None = None,
    online: bool | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if group:
        params["group"] = group
    if online is not None:
        params["online"] = "true" if online else "false"
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/machines", params=params)


@router.post("/machines")
def create_machine(body: dict[str, Any], req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_machine_create")
    return _call(pc, session, "POST", "/v1/machines", json=body, idempotency_action="machine-create")


@router.post("/machines/import")
async def import_machines(req: Request, session: Session, pc: Pc, store: StoreDep, dry_run: bool = True) -> Any:
    raw = await req.body()
    if len(raw) > MAX_CSV_BYTES:
        raise APIProblem(413, "payload_too_large", "Файл больше 256 КБ")
    if not dry_run:
        _audit(store, session, req, "pcadmin_machines_import")
    return _call(
        pc,
        session,
        "POST",
        "/v1/machines/import",
        params={"dry_run": "true" if dry_run else "false"},
        content=raw,
        content_type="text/csv; charset=utf-8",
        idempotency_action="machines-import",
    )


@router.post("/machines/refresh")
def refresh_all(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_refresh_all")
    return _call(pc, session, "POST", "/v1/machines/refresh")


@router.patch("/machines/{machine_id}")
def update_machine(
    machine_id: str,
    body: dict[str, Any],
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_machine_update", mid)
    return _call(pc, session, "PATCH", f"/v1/machines/{mid}", json=body, idempotency_action="machine-update")


@router.delete("/machines/{machine_id}")
def delete_machine(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> dict[str, bool]:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_machine_delete", mid)
    _call(pc, session, "DELETE", f"/v1/machines/{mid}", idempotency_action="machine-delete")
    return {"ok": True}


# --- состояние и SSH ---------------------------------------------------------------------------
@router.get("/machines/{machine_id}/status")
def machine_status(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/status")


@router.post("/machines/{machine_id}/refresh")
def refresh_machine(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/status/refresh")


@router.post("/machines/{machine_id}/install-key")
def install_key(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_install_key", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/ssh/install-key", idempotency_action="install-key")


@router.post("/machines/{machine_id}/forget-host-key")
def forget_host_key(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_forget_host_key", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/ssh/forget-host-key", idempotency_action="forget-host-key")


# --- установленное ПО (только чтение; опрос по SSH — по кнопке) -------------------------------------
def _software_params(q: str | None, limit: int, cursor: str | None) -> dict[str, Any]:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if q is not None:
        params["q"] = q
    if cursor:
        params["cursor"] = cursor
    return params


@router.get("/machines/{machine_id}/software")
def machine_software(
    machine_id: str,
    session: Session,
    pc: Pc,
    q: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    mid = _machine_id(machine_id)
    return _call(pc, session, "GET", f"/v1/machines/{mid}/software", params=_software_params(q, limit, cursor))


@router.post("/machines/{machine_id}/software/refresh")
def refresh_machine_software(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    # В аудит панели — только действие и машина: списков и названий программ там нет.
    _audit(store, session, req, "pcadmin_software_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/software/refresh")


@router.post("/software/refresh", status_code=202)
def refresh_all_software(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_software_refresh_all")
    return _call(pc, session, "POST", "/v1/software/refresh")


@router.get("/software")
def search_software(
    session: Session,
    pc: Pc,
    q: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    return _call(pc, session, "GET", "/v1/software", params=_software_params(q, limit, cursor))


@router.get("/software/machines")
def software_machines(session: Session, pc: Pc, name: str, version: str | None = None) -> Any:
    params: dict[str, Any] = {"name": name}
    if version is not None:
        params["version"] = version
    return _call(pc, session, "GET", "/v1/software/machines", params=params)


# --- контроль версий 1С (только чтение: эталон на обменке и версии платформы на машинах) ---------------
ONEC_STATUSES = {"current", "outdated", "ahead", "no_data", "none"}


@router.get("/onec")
def onec_info(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/onec")


@router.get("/onec/machines")
def onec_machines(
    session: Session,
    pc: Pc,
    status: str | None = None,
    group: str | None = None,
    q: str | None = None,
    include_none: bool = False,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    if status is not None and status not in ONEC_STATUSES:
        raise APIProblem(400, "validation_failed", "Неизвестный статус версии 1С")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if status:
        params["status"] = status
    if group is not None:
        params["group"] = group
    if q:
        params["q"] = q
    if include_none:
        params["include_none"] = "true"
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/onec/machines", params=params)


@router.post("/onec/check")
def onec_check(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Проверка обменки — чтение по SMB; в аудит панели попадает только действие.
    _audit(store, session, req, "pcadmin_onec_check")
    return _call(pc, session, "POST", "/v1/onec/check", idempotency_action="onec-check", timeout=WRITE_TIMEOUT)


# --- обновление платформы 1С на машине (шаг 10.16b: запись на машине через pc-admin) ------------------
ONEC_UPDATE_STATES = {"queued", "running", "succeeded", "failed", "unknown"}
# Вид задачи (шаг 10.16c): update — обновление, install — установка с нуля; определяет pc-admin по состоянию машины.
ONEC_JOB_KINDS = {"update", "install"}


class OnecUpdateBody(BaseModel):
    """Запрос обновления: ставится всегда текущий эталон, версия, пути и учётные данные не принимаются."""

    model_config = ConfigDict(extra="forbid")

    stage_only: StrictBool = False


@router.get("/machines/{machine_id}/onec/preflight")
def onec_preflight(machine_id: str, session: Session, pc: Pc, kind: str | None = None) -> Any:
    # Чтение по SSH, на машине ничего не меняется; в аудит панели не пишется. kind (install|update) — необязательная
    # сверка с видом, который сервис определяет сам; задать вид задачи этим нельзя.
    if kind is not None and kind not in ONEC_JOB_KINDS:
        raise APIProblem(400, "validation_failed", "Неизвестный вид задачи 1С")
    params = {"kind": kind} if kind else None
    return _call(
        pc,
        session,
        "GET",
        f"/v1/machines/{_machine_id(machine_id)}/onec/preflight",
        params=params,
        timeout=SLOW_TIMEOUT,
    )


@router.post("/machines/{machine_id}/onec/update")
def onec_update(
    machine_id: str, body: OnecUpdateBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> JSONResponse:
    mid = _machine_id(machine_id)
    mode = "stage_only" if body.stage_only else "install"
    # В аудит панели — действие, машина, вид (его определяет pc-admin) и режим; версия, пути и учётные данные обменки
    # там не бывают. Запись делается после ответа сервиса, отказ — с кодом причины.
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/machines/{mid}/onec/update",
            json={"stage_only": body.stage_only},
            idempotency_action="onec-update",
            timeout=WRITE_TIMEOUT,
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_onec_update", mid, f"{mode} отказ {exc.code}")
        raise
    kind = answer.get("kind") if isinstance(answer, dict) else None
    _audit(store, session, req, "pcadmin_onec_update", mid, f"{kind if kind in ONEC_JOB_KINDS else 'update'} {mode}")
    # pc-admin отвечает 202 (задача принята) или 200 (эталонная платформа уже стоит, задачи нет).
    accepted = isinstance(answer, dict) and "state" in answer
    return JSONResponse(answer, status_code=202 if accepted else 200)


@router.get("/machines/{machine_id}/onec/update")
def onec_machine_update(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/onec/update")


@router.get("/onec/updates")
def onec_updates(
    session: Session,
    pc: Pc,
    state: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    if state is not None and state not in ONEC_UPDATE_STATES:
        raise APIProblem(400, "validation_failed", "Неизвестное состояние задачи обновления 1С")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if state:
        params["state"] = state
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/onec/updates", params=params)


# --- порты и брандмауэр (опросы и закрытие порта; правила брандмауэра — только просмотр) ---------------
# Срок запроса к pc-admin для медленных операций: опрос правил брандмауэра (до 60 с на машине) и команды записи
# над службами (остановка и повторное чтение портов, до 120 с в pc-admin).
SLOW_TIMEOUT = 70.0
WRITE_TIMEOUT = 130.0

_SERVICE_NAME = re.compile(r"^[A-Za-z0-9_.$-]{1,80}$")
_PROCESS_NAME = re.compile(r"^[\w ()+.-]{1,100}$")


def _page_params(limit: int, cursor: str | None) -> dict[str, Any]:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if cursor:
        params["cursor"] = cursor
    return params


def _service_name(value: str) -> str:
    if not _SERVICE_NAME.match(value):
        raise ValueError("ожидается имя службы (буквы, цифры, _ . $ -, до 80 символов)")
    return value


class PortCloseBody(BaseModel):
    """Закрытие порта остановкой службы или процесса. Поля проверяются здесь и ещё раз в pc-admin."""

    model_config = ConfigDict(extra="forbid")

    protocol: Literal["tcp", "udp"]
    port: int = Field(ge=1, le=65535)
    expected_process: str
    action: Literal["stop_service", "stop_process"]
    service_name: str | None = None

    @field_validator("expected_process")
    @classmethod
    def _check_process(cls, value: str) -> str:
        if not _PROCESS_NAME.match(value) or value != value.strip():
            raise ValueError("ожидается имя процесса без служебных символов")
        return value

    @field_validator("service_name")
    @classmethod
    def _check_service(cls, value: str | None) -> str | None:
        return None if value is None else _service_name(value)

    @model_validator(mode="after")
    def _check_action(self) -> PortCloseBody:
        if self.action == "stop_service" and not self.service_name:
            raise ValueError("для stop_service нужно имя службы")
        if self.action == "stop_process" and self.service_name:
            raise ValueError("для stop_process имя службы не указывается")
        return self


class ServiceStartBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    service_name: str

    @field_validator("service_name")
    @classmethod
    def _check_service(cls, value: str) -> str:
        return _service_name(value)


@router.get("/machines/{machine_id}/ports")
def machine_ports(
    machine_id: str,
    session: Session,
    pc: Pc,
    proto: Literal["tcp", "udp"] | None = None,
    scope: Literal["all", "loopback", "specific"] | None = None,
    q: str | None = None,
    limit: int = 100,
    cursor: str | None = None,
) -> Any:
    params = _page_params(limit, cursor)
    for key, value in (("proto", proto), ("scope", scope), ("q", q)):
        if value is not None:
            params[key] = value
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/ports", params=params)


@router.post("/machines/{machine_id}/ports/refresh")
def refresh_machine_ports(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    # В аудит панели — только действие и машина: списков портов, процессов и служб там нет.
    _audit(store, session, req, "pcadmin_ports_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/ports/refresh")


@router.post("/ports/refresh", status_code=202)
def refresh_all_ports(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_ports_refresh_all")
    return _call(pc, session, "POST", "/v1/ports/refresh")


@router.get("/ports/search")
def search_ports(
    session: Session,
    pc: Pc,
    port: int,
    proto: Literal["tcp", "udp"] | None = None,
    limit: int = 100,
    cursor: str | None = None,
) -> Any:
    if not 1 <= port <= 65535:
        raise APIProblem(400, "validation_failed", "Неверный порт", "port: ожидается число от 1 до 65535")
    params = _page_params(limit, cursor)
    params["port"] = port
    if proto is not None:
        params["proto"] = proto
    return _call(pc, session, "GET", "/v1/ports/search", params=params)


@router.get("/machines/{machine_id}/firewall")
def machine_firewall(
    machine_id: str,
    session: Session,
    pc: Pc,
    direction: Literal["inbound", "outbound"] | None = None,
    action: Literal["allow", "block"] | None = None,
    enabled: bool | None = None,
    q: str | None = None,
    limit: int = 100,
    cursor: str | None = None,
) -> Any:
    params = _page_params(limit, cursor)
    for key, value in (("direction", direction), ("action", action), ("q", q)):
        if value is not None:
            params[key] = value
    if enabled is not None:
        params["enabled"] = "true" if enabled else "false"
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/firewall", params=params)


@router.post("/machines/{machine_id}/firewall/refresh")
def refresh_machine_firewall(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_firewall_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/firewall/refresh", timeout=SLOW_TIMEOUT)


@router.post("/machines/{machine_id}/ports/close")
def close_machine_port(
    machine_id: str, body: PortCloseBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    mid = _machine_id(machine_id)
    # Значения в аудит панели попадают только после проверки формы: протокол, порт, действие, имя службы.
    label = f"{body.protocol}/{body.port} {body.action}" + (f" {body.service_name}" if body.service_name else "")
    _audit(store, session, req, "pcadmin_port_close", mid, label)
    return _call(
        pc,
        session,
        "POST",
        f"/v1/machines/{mid}/ports/close",
        json=body.model_dump(exclude_none=True),
        idempotency_action="port-close",
        timeout=WRITE_TIMEOUT,
    )


@router.post("/machines/{machine_id}/services/start")
def start_machine_service(
    machine_id: str, body: ServiceStartBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    mid = _machine_id(machine_id)
    _audit(store, session, req, "pcadmin_service_start", mid, f"start {body.service_name}")
    return _call(
        pc,
        session,
        "POST",
        f"/v1/machines/{mid}/services/start",
        json=body.model_dump(),
        idempotency_action="service-start",
        timeout=WRITE_TIMEOUT,
    )


# --- базы 1С на машинах и каталог баз (шаг 10.17a: на машинах только чтение) ----------------------------
ONEC_BASE_KINDS = {"server", "file", "web", "other"}


class OnecBaseCreateBody(BaseModel):
    """Запись каталога вручную; строгую проверку значений делает pc-admin (значения попадут в строку подключения)."""

    model_config = ConfigDict(extra="forbid")

    name: str = Field(max_length=200)
    srvr: str = Field(max_length=300)
    ref: str = Field(max_length=200)
    folder: str | None = Field(default=None, max_length=200)
    order_in_list: int | None = Field(default=None, ge=0, le=100000)
    enabled: StrictBool | None = None


class OnecBasePatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    name: str | None = Field(default=None, max_length=200)
    srvr: str | None = Field(default=None, max_length=300)
    ref: str | None = Field(default=None, max_length=200)
    folder: str | None = Field(default=None, max_length=200)
    order_in_list: int | None = Field(default=None, ge=0, le=100000)
    enabled: StrictBool | None = None


class OnecBaseFromFoundBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    key: str = Field(min_length=1, max_length=600)
    name: str | None = Field(default=None, max_length=200)
    folder: str | None = Field(default=None, max_length=200)


@router.get("/machines/{machine_id}/onec/bases")
def machine_onec_bases(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/onec/bases")


@router.post("/machines/{machine_id}/onec/bases/refresh")
def refresh_machine_onec_bases(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    mid = _machine_id(machine_id)
    # Сбор — чтение по SSH; в аудит панели — только действие и машина, без названий баз и серверов.
    _audit(store, session, req, "pcadmin_onec_bases_refresh", mid)
    return _call(pc, session, "POST", f"/v1/machines/{mid}/onec/bases/refresh", timeout=SLOW_TIMEOUT)


@router.post("/onec/bases/refresh", status_code=202)
def refresh_all_onec_bases(req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    _audit(store, session, req, "pcadmin_onec_bases_refresh_all")
    return _call(pc, session, "POST", "/v1/onec/bases/refresh")


@router.get("/onec/bases/found")
def found_onec_bases(
    session: Session,
    pc: Pc,
    kind: str | None = None,
    q: str | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    if kind is not None and kind not in ONEC_BASE_KINDS:
        raise APIProblem(400, "validation_failed", "Неизвестный тип базы 1С")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if kind:
        params["kind"] = kind
    if q is not None:
        params["q"] = q
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/onec/bases/found", params=params)


@router.get("/onec/bases/found/machines")
def found_onec_base_machines(session: Session, pc: Pc, key: str) -> Any:
    # Ключ группы — query-параметр: значения с «/», «|», пробелами и кириллицей экранирует httpx.
    return _call(pc, session, "GET", "/v1/onec/bases/found/machines", params={"key": key})


@router.get("/onec/bases")
def onec_base_catalog(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/onec/bases")


@router.post("/onec/bases", status_code=201)
def create_onec_base(body: OnecBaseCreateBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Аудит панели — действие и имена заданных полей, без значений.
    fields = ",".join(sorted(body.model_dump(exclude_none=True)))
    _audit(store, session, req, "pcadmin_onec_base_create", details=f"fields={fields}")
    return _call(
        pc,
        session,
        "POST",
        "/v1/onec/bases",
        json=body.model_dump(exclude_none=True),
        idempotency_action="onec-base-create",
    )


@router.post("/onec/bases/from-found", status_code=201)
def create_onec_base_from_found(
    body: OnecBaseFromFoundBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    _audit(store, session, req, "pcadmin_onec_base_from_found")
    return _call(
        pc,
        session,
        "POST",
        "/v1/onec/bases/from-found",
        json=body.model_dump(exclude_none=True),
        idempotency_action="onec-base-from-found",
    )


@router.patch("/onec/bases/{base_id}")
def update_onec_base(
    base_id: str, body: OnecBasePatchBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    bid = _machine_id(base_id)
    data = body.model_dump(exclude_none=True)
    _audit(store, session, req, "pcadmin_onec_base_update", bid, f"fields={','.join(sorted(data))}")
    return _call(pc, session, "PATCH", f"/v1/onec/bases/{bid}", json=data, idempotency_action="onec-base-update")


@router.delete("/onec/bases/{base_id}")
def delete_onec_base(base_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> dict[str, bool]:
    bid = _machine_id(base_id)
    _audit(store, session, req, "pcadmin_onec_base_delete", bid)
    _call(pc, session, "DELETE", f"/v1/onec/bases/{bid}", idempotency_action="onec-base-delete")
    return {"ok": True}


# --- назначение баз машинам и прописывание общего списка на ПК (шаг 10.17b) ---------------------------
BASES_DEPLOY_STATES = {"never", "pending", "applied", "drift", "failed", "blocked"}
MAX_BASES_BULK = 50


def _uuid_list(values: list[str], what: str, *, min_items: int = 0) -> list[str]:
    if len(values) < min_items or len(values) > MAX_BASES_BULK:
        raise ValueError(f"{what}: допустимо от {min_items} до {MAX_BASES_BULK} значений")
    for v in values:
        if not _MACHINE_ID.match(v):
            raise ValueError(f"{what}: ожидаются идентификаторы")
    return list(dict.fromkeys(values))


class OnecBasesAssignedBody(BaseModel):
    """Набор баз машины целиком: только идентификаторы записей каталога (значения баз в запросах не бывают)."""

    model_config = ConfigDict(extra="forbid")

    base_ids: list[str]

    @field_validator("base_ids")
    @classmethod
    def _ids(cls, v: list[str]) -> list[str]:
        return _uuid_list(v, "base_ids")


class OnecBasesBulkAssignBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    machine_ids: list[str]
    add: list[str] = Field(default_factory=list)
    remove: list[str] = Field(default_factory=list)

    @field_validator("machine_ids")
    @classmethod
    def _machines(cls, v: list[str]) -> list[str]:
        return _uuid_list(v, "machine_ids", min_items=1)

    @field_validator("add", "remove")
    @classmethod
    def _bases(cls, v: list[str]) -> list[str]:
        return _uuid_list(v, "базы")

    @model_validator(mode="after")
    def _not_empty(self) -> OnecBasesBulkAssignBody:
        if not self.add and not self.remove:
            raise ValueError("нужны add или remove")
        return self


class OnecBasesBulkApplyBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    machine_ids: list[str]

    @field_validator("machine_ids")
    @classmethod
    def _machines(cls, v: list[str]) -> list[str]:
        return _uuid_list(v, "machine_ids", min_items=1)


@router.get("/onec/bases/machines")
def onec_bases_machines(
    session: Session,
    pc: Pc,
    group: str | None = None,
    q: str | None = None,
    state: str | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    if state is not None and state not in BASES_DEPLOY_STATES:
        raise APIProblem(400, "validation_failed", "Неизвестное состояние прописывания баз 1С")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if group is not None:
        params["group"] = group
    if q:
        params["q"] = q
    if state:
        params["state"] = state
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/onec/bases/machines", params=params)


@router.get("/machines/{machine_id}/onec/bases/assigned")
def machine_onec_bases_assigned(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/onec/bases/assigned")


@router.put("/machines/{machine_id}/onec/bases/assigned")
def put_machine_onec_bases_assigned(
    machine_id: str, body: OnecBasesAssignedBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    mid = _machine_id(machine_id)
    # В аудит панели — действие, машина и число баз; названий, серверов и путей там нет.
    _audit(store, session, req, "pcadmin_onec_bases_assign", mid, f"баз {len(body.base_ids)}")
    return _call(
        pc,
        session,
        "PUT",
        f"/v1/machines/{mid}/onec/bases/assigned",
        json={"base_ids": body.base_ids},
        idempotency_action="onec-bases-assign",
    )


@router.post("/onec/bases/assignments/bulk")
def bulk_assign_onec_bases(
    body: OnecBasesBulkAssignBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    _audit(
        store,
        session,
        req,
        "pcadmin_onec_bases_assign",
        details=f"машин {len(body.machine_ids)}, добавить {len(body.add)}, снять {len(body.remove)}",
    )
    return _call(
        pc,
        session,
        "POST",
        "/v1/onec/bases/assignments/bulk",
        json={"machine_ids": body.machine_ids, "add": body.add, "remove": body.remove},
        idempotency_action="onec-bases-bulk-assign",
    )


@router.get("/machines/{machine_id}/onec/bases/preview")
def machine_onec_bases_preview(machine_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/onec/bases/preview")


@router.get("/machines/{machine_id}/onec/bases/verify")
def machine_onec_bases_verify(machine_id: str, session: Session, pc: Pc) -> Any:
    # Проверка на ПК — чтение по SSH.
    return _call(pc, session, "GET", f"/v1/machines/{_machine_id(machine_id)}/onec/bases/verify", timeout=SLOW_TIMEOUT)


def _bases_write(
    action: str, path_suffix: str, machine_id: str, req: Request, session: UserSession, pc: PcAdminAdapter, store: Store
) -> Any:
    mid = _machine_id(machine_id)
    # Аудит панели пишется после ответа pc-admin: действие, машина, итог или код отказа; значений баз нет.
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/machines/{mid}/onec/bases/{path_suffix}",
            idempotency_action=f"onec-bases-{path_suffix}",
            timeout=WRITE_TIMEOUT,
        )
    except APIProblem as exc:
        _audit(store, session, req, action, mid, f"отказ {exc.code}")
        raise
    _audit(store, session, req, action, mid, "выполнено")
    return answer


@router.post("/machines/{machine_id}/onec/bases/apply")
def apply_machine_onec_bases(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    return _bases_write("pcadmin_onec_bases_apply", "apply", machine_id, req, session, pc, store)


@router.post("/machines/{machine_id}/onec/bases/remove")
def remove_machine_onec_bases(machine_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    return _bases_write("pcadmin_onec_bases_remove", "remove", machine_id, req, session, pc, store)


@router.post("/onec/bases/apply", status_code=202)
def apply_onec_bases_bulk(body: OnecBasesBulkApplyBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    try:
        answer = _call(
            pc,
            session,
            "POST",
            "/v1/onec/bases/apply",
            json={"machine_ids": body.machine_ids},
            idempotency_action="onec-bases-bulk-apply",
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_onec_bases_apply", details=f"массово, отказ {exc.code}")
        raise
    _audit(store, session, req, "pcadmin_onec_bases_apply", details=f"массово, машин {len(body.machine_ids)}")
    return answer


# --- журнал --------------------------------------------------------------------------------------
@router.get("/audit")
def audit(
    session: Session,
    pc: Pc,
    machine_id: str | None = None,
    actor: str | None = None,
    limit: int = 50,
    cursor: str | None = None,
) -> Any:
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if machine_id:
        params["machine_id"] = _machine_id(machine_id)
    if actor:
        params["actor"] = actor
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/audit", params=params)


# --- роутеры MikroTik (шаг 10.18a): реестр, учётные данные, проверка связи (только чтение на роутере) --------------
# Пароль роутера панель только пересылает: он не хранится, не пишется в аудит и журнал, не возвращается в ответах
# (SecretStr скрывает его в repr и в сообщениях об ошибках). В аудит панели — действие и id роутера, без адреса,
# названия, логина и пароля.
ROUTER_STATES = {"unchecked", "ok", "unreachable", "paused", "no_password"}
ROUTER_SECTIONS = {
    "interfaces",
    "addresses",
    "routes",
    "dhcp",
    "firewall_filter",
    "firewall_nat",
    "queues",
    "dns",
    "system",
    "users",
    "services",
}
MAX_LOG_LINES = 1000
MAX_ROUTER_BATCH = 50


def _router_id(router_id: str) -> str:
    if not _MACHINE_ID.match(router_id):
        raise APIProblem(400, "validation_failed", "Неверный идентификатор роутера")
    return router_id


class RouterCreateBody(BaseModel):
    """Новый роутер. Правила полей (IPv4, длины, пароль) проверяет pc-admin: источник истины — он."""

    model_config = ConfigDict(extra="forbid")

    name: str = Field(max_length=200)
    host: str = Field(max_length=100)
    port: int | None = None
    username: str | None = Field(default=None, max_length=100)
    password: SecretStr | None = None


class RouterPatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    name: str | None = Field(default=None, max_length=200)
    host: str | None = Field(default=None, max_length=100)
    port: int | None = None
    legacy_ssh: StrictBool | None = None
    read_only: StrictBool | None = None
    poll_enabled: StrictBool | None = None


class RouterCredentialsBody(BaseModel):
    """Учётные данные: пароль только на запись; пустая строка стирает пароль (роутер без пароля не опрашивается)."""

    model_config = ConfigDict(extra="forbid")

    username: str | None = Field(default=None, max_length=100)
    password: SecretStr | None = None


class RouterHostKeyBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    fingerprint: str = Field(max_length=100)


class RouterBatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    ids: list[str] = Field(min_length=1, max_length=MAX_ROUTER_BATCH)

    @field_validator("ids")
    @classmethod
    def _ids_valid(cls, ids: list[str]) -> list[str]:
        if any(not _MACHINE_ID.match(i) for i in ids) or len(set(ids)) != len(ids):
            raise ValueError("ids")
        return ids


def _router_audit_call(
    action: str,
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
    method: str,
    path: str,
    resource: str = "",
    **kwargs: Any,
) -> Any:
    """Вызов pc-admin с записью в аудит панели: отказ — «отказ <код>», успех — «выполнено»."""
    try:
        answer = _call(pc, session, method, path, **kwargs)
    except APIProblem as exc:
        _audit(store, session, req, action, resource, f"отказ {exc.code}")
        raise
    _audit(store, session, req, action, resource, "выполнено")
    return answer


@router.get("/routers")
def list_routers(
    session: Session,
    pc: Pc,
    state: str | None = None,
    q: str | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    if state is not None and state not in ROUTER_STATES:
        raise APIProblem(400, "validation_failed", "Неизвестное состояние роутера")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if state:
        params["state"] = state
    if q:
        params["q"] = q[:120]
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/routers", params=params)


@router.post("/routers", status_code=201)
def create_router(body: RouterCreateBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    payload: dict[str, Any] = {"name": body.name, "host": body.host}
    if body.port is not None:
        payload["port"] = body.port
    if body.username:
        payload["username"] = body.username
    if body.password is not None:
        payload["password"] = body.password.get_secret_value()
    try:
        answer = _call(pc, session, "POST", "/v1/routers", json=payload, idempotency_action="router-create")
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_create", details=f"отказ {exc.code}")
        raise
    _audit(store, session, req, "pcadmin_router_create", str(answer.get("id", "")), "выполнено")
    return answer


@router.post("/routers/import")
async def import_routers(
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
    dry_run: bool = True,
    update: bool = False,
) -> Any:
    # Тело (адреса, названия, пароли) не разбирается, не логируется и в аудит не попадает: уходит в pc-admin как есть.
    raw = await req.body()
    if len(raw) > MAX_CSV_BYTES:
        raise APIProblem(413, "payload_too_large", "Файл больше 256 КБ")
    kwargs: dict[str, Any] = {
        "params": {"dry_run": "true" if dry_run else "false", "update": "true" if update else "false"},
        "content": raw,
        "content_type": "text/csv; charset=utf-8",
        "idempotency_action": "routers-import",
    }
    if dry_run:
        return _call(pc, session, "POST", "/v1/routers/import", **kwargs)
    try:
        answer = _call(pc, session, "POST", "/v1/routers/import", **kwargs)
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_routers_import", details=f"отказ {exc.code}")
        raise
    created = answer.get("created", 0) if isinstance(answer, dict) else 0
    updated = answer.get("updated", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, "pcadmin_routers_import", details=f"создано {created}, обновлено {updated}")
    return answer


@router.get("/routers/check")
def routers_batch_status(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/check")


@router.post("/routers/check", status_code=202)
def check_routers_batch(body: RouterBatchBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    try:
        answer = _call(
            pc, session, "POST", "/v1/routers/check", json={"ids": body.ids}, idempotency_action="routers-check-bulk"
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_routers_check_bulk", details=f"отказ {exc.code}")
        raise
    accepted = answer.get("accepted", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, "pcadmin_routers_check_bulk", details=f"выбрано {len(body.ids)}, принято {accepted}")
    return answer


# --- устройства за роутерами (шаг 10.18b): сбор (только чтение на роутере) и просмотр снимков ---------------------
# В ответах списков — MAC, IP и имена хостов (данные о сети заказчика, возможные ПДн): только роли pc_admin и admin
# (зависимость раздела). В аудит панели — действие, id роутера и итог, без данных устройств; строка поиска в аудит и
# журнал не попадает.
MAX_CLIENT_QUERY = 64
CLIENT_SOURCES = {"dhcp", "arp", "bridge"}


def _bool_param(value: bool | None) -> str | None:
    return None if value is None else ("true" if value else "false")


def _client_params(
    q: str | None, source: str | None, active: bool | None, limit: int, cursor: str | None
) -> dict[str, Any]:
    if source is not None and source not in CLIENT_SOURCES:
        raise APIProblem(400, "validation_failed", "Неизвестный источник: ожидается dhcp, arp или bridge")
    params: dict[str, Any] = {"limit": max(1, min(limit, 500))}
    if q:
        params["q"] = q[:MAX_CLIENT_QUERY]
    if source:
        params["source"] = source
    if (flag := _bool_param(active)) is not None:
        params["active"] = flag
    if cursor:
        params["cursor"] = cursor
    return params


@router.get("/routers/collect")
def routers_collect_batch_status(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/collect")


@router.post("/routers/collect", status_code=202)
def collect_routers_batch(body: RouterBatchBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    try:
        answer = _call(
            pc,
            session,
            "POST",
            "/v1/routers/collect",
            json={"ids": body.ids},
            idempotency_action="routers-collect-bulk",
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_routers_collect_bulk", details=f"отказ {exc.code}")
        raise
    accepted = answer.get("accepted", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, "pcadmin_routers_collect_bulk", details=f"выбрано {len(body.ids)}, принято {accepted}")
    return answer


@router.get("/router-clients")
def search_router_clients(
    session: Session,
    pc: Pc,
    q: str,
    router_id: str | None = None,
    source: str | None = None,
    active: bool | None = None,
    present: str | None = None,
    limit: int = 100,
    cursor: str | None = None,
) -> Any:
    params = _client_params(q, source, active, limit, cursor)
    _add_present(params, present)
    params["q"] = q[:MAX_CLIENT_QUERY]
    if router_id:
        params["router_id"] = _router_id(router_id)
    return _call(pc, session, "GET", "/v1/router-clients", params=params)


@router.get("/routers/refresh")
def routers_refresh_batch_status(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/refresh")


@router.post("/routers/refresh", status_code=202)
def refresh_routers_batch(body: RouterBatchBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Каждый роутер в пачке — один SSH-сеанс только на чтение; пачка идёт в фоне и останавливается после двух
    # ошибок входа подряд. Ответ pc-admin — 202 с числами принятых и пропущенных.
    try:
        answer = _call(
            pc,
            session,
            "POST",
            "/v1/routers/refresh",
            json={"ids": body.ids},
            idempotency_action="routers-refresh-bulk",
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_routers_refresh_bulk", details=f"отказ {exc.code}")
        raise
    accepted = answer.get("accepted", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, "pcadmin_routers_refresh_bulk", details=f"выбрано {len(body.ids)}, принято {accepted}")
    return answer


# --- опрос роутеров по расписанию, события, выгрузки (шаг 10.18c) -----------------------------------------------------
# Планировщик только читает с роутеров (те же команды, что у ручного сбора). Управлять планировщиком (resume, enable,
# disable) может только роль admin; события, сводку, подтверждение событий, выгрузки и включение опроса у роутеров —
# pc_admin и admin. В аудит панели попадают
# действие, число роутеров или событий и итог — адресов, MAC, IP и названий роутеров там нет.
MAX_EVENT_ACK_BATCH = 200
EVENT_KINDS = {
    "device_appeared",
    "device_gone",
    "device_ip_changed",
    "device_port_changed",
    "router_unreachable",
    "router_recovered",
    "router_paused",
    "router_rebooted",
    "router_version_changed",
    "router_config_changed",
    "router_service_exposed",
    "scheduler_halted",
    "scheduler_resumed",
    "network_issue",
}
EVENT_SEVERITIES = {"info", "warn", "critical"}
CLIENT_PRESENT = {"true", "false", "any"}
_RFC3339 = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$")


def _add_present(params: dict[str, Any], present: str | None) -> None:
    """Фильтр присутствия устройства: пусто — как по умолчанию у pc-admin (только присутствующие)."""
    if present is None:
        return
    if present not in CLIENT_PRESENT:
        raise APIProblem(400, "validation_failed", "present: ожидается true, false или any")
    params["present"] = present


class RouterEventAckBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    ids: list[int] = Field(min_length=1, max_length=MAX_EVENT_ACK_BATCH)

    @field_validator("ids")
    @classmethod
    def _ids_valid(cls, ids: list[int]) -> list[int]:
        if any(i < 1 for i in ids):
            raise ValueError("ids")
        return ids


class RouterPollToggleBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    ids: list[str] = Field(min_length=1, max_length=MAX_ROUTER_BATCH)
    confirm: StrictBool = False

    @field_validator("ids")
    @classmethod
    def _ids_valid(cls, ids: list[str]) -> list[str]:
        if any(not _MACHINE_ID.match(i) for i in ids) or len(set(ids)) != len(ids):
            raise ValueError("ids")
        return ids


def _event_params(
    router_id: str | None,
    kind: str | None,
    severity: str | None,
    open_: bool | None,
    acked: bool | None,
    from_: str | None,
    to: str | None,
) -> dict[str, Any]:
    params: dict[str, Any] = {}
    if router_id:
        params["router_id"] = _router_id(router_id)
    if kind:
        if kind not in EVENT_KINDS:
            raise APIProblem(400, "validation_failed", "Неизвестный вид события")
        params["kind"] = kind
    if severity:
        if severity not in EVENT_SEVERITIES:
            raise APIProblem(400, "validation_failed", "Неизвестная важность события")
        params["severity"] = severity
    if (flag := _bool_param(open_)) is not None:
        params["open"] = flag
    if (flag := _bool_param(acked)) is not None:
        params["acked"] = flag
    for name, value in (("from", from_), ("to", to)):
        if value:
            if not _RFC3339.match(value):
                raise APIProblem(400, "validation_failed", "Время ожидается в формате RFC 3339")
            params[name] = value
    return params


@router.get("/routers/summary")
def routers_summary(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/summary")


@router.get("/routers/poller")
def routers_poller(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/poller")


@router.post("/routers/poller/resume")
def resume_routers_poller(req: Request, session: AdminSession, pc: Pc, store: StoreDep) -> Any:
    return _router_audit_call(
        "pcadmin_router_poller_resume",
        req,
        session,
        pc,
        store,
        "POST",
        "/v1/routers/poller/resume",
        idempotency_action="router-poller-resume",
    )


@router.post("/routers/poller/enable")
def enable_routers_poller(req: Request, session: AdminSession, pc: Pc, store: StoreDep) -> Any:
    return _router_audit_call(
        "pcadmin_router_poller_enable",
        req,
        session,
        pc,
        store,
        "POST",
        "/v1/routers/poller/enable",
        idempotency_action="router-poller-enable",
    )


@router.post("/routers/poller/disable")
def disable_routers_poller(req: Request, session: AdminSession, pc: Pc, store: StoreDep) -> Any:
    return _router_audit_call(
        "pcadmin_router_poller_disable",
        req,
        session,
        pc,
        store,
        "POST",
        "/v1/routers/poller/disable",
        idempotency_action="router-poller-disable",
    )


def _poll_toggle(
    action: str,
    path: str,
    body: RouterPollToggleBody,
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
) -> Any:
    payload: dict[str, Any] = {"ids": body.ids}
    if body.confirm:
        payload["confirm"] = True
    try:
        answer = _call(pc, session, "POST", path, json=payload, idempotency_action=action.replace("_", "-"))
    except APIProblem as exc:
        _audit(store, session, req, f"pcadmin_{action}", details=f"отказ {exc.code}")
        raise
    changed = answer.get("changed", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, f"pcadmin_{action}", details=f"выбрано {len(body.ids)}, изменено {changed}")
    return answer


@router.post("/routers/poll/enable")
def enable_routers_polling(body: RouterPollToggleBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Включение — подтверждение обязательно: роутеры начнут подключаться по SSH по расписанию.
    if not body.confirm:
        raise APIProblem(
            400, "validation_failed", "Нужно подтверждение: роутеры будут подключаться по SSH по расписанию"
        )
    return _poll_toggle("router_poll_enable", "/v1/routers/poll/enable", body, req, session, pc, store)


@router.post("/routers/poll/disable")
def disable_routers_polling(body: RouterPollToggleBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    return _poll_toggle("router_poll_disable", "/v1/routers/poll/disable", body, req, session, pc, store)


@router.get("/router-events")
def list_router_events(
    session: Session,
    pc: Pc,
    router_id: str | None = None,
    kind: str | None = None,
    severity: str | None = None,
    open_: bool | None = Query(default=None, alias="open"),
    acked: bool | None = None,
    from_: str | None = Query(default=None, alias="from"),
    to: str | None = None,
    limit: int = 100,
    cursor: str | None = None,
) -> Any:
    params = _event_params(router_id, kind, severity, open_, acked, from_, to)
    params["limit"] = max(1, min(limit, 500))
    if cursor:
        params["cursor"] = cursor
    return _call(pc, session, "GET", "/v1/router-events", params=params)


@router.post("/router-events/ack")
def ack_router_events(body: RouterEventAckBody, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    try:
        answer = _call(
            pc, session, "POST", "/v1/router-events/ack", json={"ids": body.ids}, idempotency_action="router-event-ack"
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_event_ack", details=f"отказ {exc.code}")
        raise
    acked = answer.get("acked", 0) if isinstance(answer, dict) else 0
    _audit(store, session, req, "pcadmin_router_event_ack", details=f"выбрано {len(body.ids)}, подтверждено {acked}")
    return answer


@router.post("/router-events/{event_id}/ack")
def ack_router_event(event_id: int, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    if event_id < 1:
        raise APIProblem(400, "validation_failed", "Неверный номер события")
    return _router_audit_call(
        "pcadmin_router_event_ack",
        req,
        session,
        pc,
        store,
        "POST",
        f"/v1/router-events/{event_id}/ack",
        str(event_id),
        idempotency_action="router-event-ack",
    )


_CSV_NAME = re.compile(r'^attachment; filename="[A-Za-z0-9._-]{1,80}\.csv"$')


def _csv_download(
    kind: str,
    path: str,
    params: dict[str, Any],
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
    details: str = "",
) -> StreamingResponse:
    """Выгрузка CSV через pc-admin потоком: тело не буферизуется целиком и не разбирается, содержимое не
    журналируется. Аудит — вид выгрузки (запись до первого байта: ошибка pc-admin приходит до тела)."""
    action = "pcadmin_router_export"
    try:
        stream = pc.open_stream(
            "GET",
            path,
            actor=session.user_login,
            params=params,
            request_id=get_current_request_id(),
            timeout=SLOW_TIMEOUT + 110.0,
        )
    except PcAdminError as exc:
        _audit(store, session, req, action, kind, f"отказ {exc.code}")
        headers = {"Retry-After": exc.retry_after} if exc.retry_after else None
        raise APIProblem(exc.status, exc.code, exc.title, exc.detail, headers) from None
    _audit(store, session, req, action, kind, details or "выполнено")
    disposition = stream.headers.get("content-disposition", "")
    if not _CSV_NAME.match(disposition):
        disposition = f'attachment; filename="{kind}-{datetime.now(UTC).strftime("%Y-%m-%d")}.csv"'
    return StreamingResponse(
        stream.iter_bytes(),
        media_type="text/csv; charset=utf-8",
        headers={"Content-Disposition": disposition, "Cache-Control": "no-store"},
    )


@router.get("/router-events/export.csv")
def export_router_events(
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
    router_id: str | None = None,
    kind: str | None = None,
    severity: str | None = None,
    open_: bool | None = Query(default=None, alias="open"),
    acked: bool | None = None,
    from_: str | None = Query(default=None, alias="from"),
    to: str | None = None,
) -> StreamingResponse:
    params = _event_params(router_id, kind, severity, open_, acked, from_, to)
    return _csv_download("router-events", "/v1/router-events/export.csv", params, req, session, pc, store)


@router.get("/routers/export.csv")
def export_routers(
    req: Request, session: Session, pc: Pc, store: StoreDep, state: str | None = None, q: str | None = None
) -> StreamingResponse:
    if state is not None and state not in ROUTER_STATES:
        raise APIProblem(400, "validation_failed", "Неизвестное состояние роутера")
    params: dict[str, Any] = {}
    if state:
        params["state"] = state
    if q:
        params["q"] = q[:120]
    return _csv_download("routers", "/v1/routers/export.csv", params, req, session, pc, store)


def _client_export_params(
    q: str | None,
    source: str | None,
    active: bool | None,
    present: str | None,
    include_hostname: bool,
    include_comment: bool,
) -> dict[str, Any]:
    params = _client_params(q, source, active, 1, None)
    # Для выгрузки лимит страницы не нужен: pc-admin сам ограничивает число строк.
    params.pop("limit", None)
    _add_present(params, present)
    # Имя хоста и комментарий — возможные персональные данные: колонки только по явному запросу.
    if include_hostname:
        params["include_hostname"] = "true"
    if include_comment:
        params["include_comment"] = "true"
    return params


def _client_export_details(include_hostname: bool, include_comment: bool) -> str:
    extra = [name for name, on in (("имя хоста", include_hostname), ("комментарий", include_comment)) if on]
    return "колонки: " + ", ".join(extra) if extra else "выполнено"


@router.get("/router-clients/export.csv")
def export_router_clients(
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
    q: str | None = None,
    router_id: str | None = None,
    source: str | None = None,
    active: bool | None = None,
    present: str | None = None,
    include_hostname: bool = False,
    include_comment: bool = False,
) -> StreamingResponse:
    params = _client_export_params(q, source, active, present, include_hostname, include_comment)
    if router_id:
        params["router_id"] = _router_id(router_id)
    return _csv_download(
        "router-clients",
        "/v1/router-clients/export.csv",
        params,
        req,
        session,
        pc,
        store,
        _client_export_details(include_hostname, include_comment),
    )


@router.get("/routers/{router_id}/clients/export.csv")
def export_router_clients_of_router(
    router_id: str,
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
    q: str | None = None,
    source: str | None = None,
    active: bool | None = None,
    present: str | None = None,
    interface: str | None = None,
    include_router_interfaces: bool = False,
    include_hostname: bool = False,
    include_comment: bool = False,
) -> StreamingResponse:
    rid = _router_id(router_id)
    params = _client_export_params(q, source, active, present, include_hostname, include_comment)
    if interface:
        params["interface"] = interface[:120]
    if include_router_interfaces:
        params["include_router_interfaces"] = "true"
    return _csv_download(
        "router-clients",
        f"/v1/routers/{rid}/clients/export.csv",
        params,
        req,
        session,
        pc,
        store,
        _client_export_details(include_hostname, include_comment),
    )


@router.get("/routers/{router_id}")
def get_router(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}")


@router.patch("/routers/{router_id}")
def update_router(
    router_id: str, body: RouterPatchBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    payload = body.model_dump(exclude_none=True)
    # Правка одного переключателя опроса — отдельное действие журнала (как в pc-admin).
    action = "pcadmin_router_update"
    if set(payload) == {"poll_enabled"}:
        action = "pcadmin_router_poll_enable" if payload["poll_enabled"] else "pcadmin_router_poll_disable"
    try:
        answer = _call(pc, session, "PATCH", f"/v1/routers/{rid}", json=payload, idempotency_action="router-update")
    except APIProblem as exc:
        _audit(store, session, req, action, rid, f"отказ {exc.code}")
        raise
    # Смена защиты записи — в журнале вместе со значением (это признак, а не данные роутера).
    detail = "выполнено"
    if "read_only" in payload:
        detail += f"; read_only={'да' if payload['read_only'] else 'нет'}"
    _audit(store, session, req, action, rid, detail)
    return answer


@router.delete("/routers/{router_id}")
def delete_router(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> dict[str, bool]:
    rid = _router_id(router_id)
    _router_audit_call(
        "pcadmin_router_delete",
        req,
        session,
        pc,
        store,
        "DELETE",
        f"/v1/routers/{rid}",
        rid,
        idempotency_action="router-delete",
    )
    return {"ok": True}


@router.put("/routers/{router_id}/credentials")
def put_router_credentials(
    router_id: str, body: RouterCredentialsBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    payload: dict[str, Any] = {}
    if body.username is not None:
        payload["username"] = body.username
    if body.password is not None:
        payload["password"] = body.password.get_secret_value()
    return _router_audit_call(
        "pcadmin_router_credentials",
        req,
        session,
        pc,
        store,
        "PUT",
        f"/v1/routers/{rid}/credentials",
        rid,
        json=payload,
        idempotency_action="router-credentials",
    )


@router.post("/routers/{router_id}/host-key/accept")
def accept_router_host_key(
    router_id: str, body: RouterHostKeyBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_audit_call(
        "pcadmin_router_host_key_accept",
        req,
        session,
        pc,
        store,
        "POST",
        f"/v1/routers/{rid}/host-key/accept",
        rid,
        json={"fingerprint": body.fingerprint},
        idempotency_action="router-host-key-accept",
    )


@router.post("/routers/{router_id}/check")
def check_router(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Один SSH-вход и три команды чтения; роутер мог не ответить до 30 с. Итог проверки (в том числе неудачной) — 200.
    rid = _router_id(router_id)
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/routers/{rid}/check",
            idempotency_action="router-check",
            timeout=SLOW_TIMEOUT,
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_check", rid, f"отказ {exc.code}")
        raise
    outcome = (answer.get("error_code") if isinstance(answer, dict) else None) or "ok"
    _audit(store, session, req, "pcadmin_router_check", rid, f"итог {outcome}")
    return answer


@router.post("/routers/{router_id}/collect")
def collect_router(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Один SSH-вход и семь команд чтения; сбор мог занять до минуты. Итог (в том числе неудачный) — 200.
    rid = _router_id(router_id)
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/routers/{rid}/collect",
            idempotency_action="router-collect",
            timeout=SLOW_TIMEOUT + 60.0,
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_collect", rid, f"отказ {exc.code}")
        raise
    result = answer.get("result", "") if isinstance(answer, dict) else ""
    detail = f"итог {result}"
    if isinstance(answer, dict) and answer.get("error_code"):
        detail += f" ({answer['error_code']})"
    _audit(store, session, req, "pcadmin_router_collect", rid, detail)
    return answer


@router.get("/routers/{router_id}/collect-status")
def router_collect_status(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/collect-status")


@router.get("/routers/{router_id}/clients")
def list_router_clients(
    router_id: str,
    session: Session,
    pc: Pc,
    q: str | None = None,
    source: str | None = None,
    active: bool | None = None,
    interface: str | None = None,
    include_router_interfaces: bool = False,
    present: str | None = None,
    limit: int = 500,
    cursor: str | None = None,
) -> Any:
    params = _client_params(q, source, active, limit, cursor)
    _add_present(params, present)
    if interface:
        params["interface"] = interface[:120]
    if include_router_interfaces:
        params["include_router_interfaces"] = "true"
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/clients", params=params)


@router.get("/routers/{router_id}/neighbors")
def list_router_neighbors(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/neighbors")


# --- данные роутера «как в Winbox» (шаг 10.19a): разделы, журнал, конфигурация (только чтение на роутере) ----------
# Данные разделов, журнал и конфигурация — сведения о сети заказчика: только роли pc_admin и admin (зависимость
# раздела). В аудит панели — действие, id роутера и итог (числа и коды), без данных, журнала и текста конфигурации.
def _section_name(section: str) -> str:
    if section not in ROUTER_SECTIONS:
        raise APIProblem(400, "validation_failed", "Неизвестный раздел роутера")
    return section


@router.post("/routers/{router_id}/refresh")
def refresh_router(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Один SSH-вход, сведения, устройства и разделы данных (только чтение); сеанс мог занять до двух минут.
    rid = _router_id(router_id)
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/routers/{rid}/refresh",
            idempotency_action="router-refresh",
            timeout=SLOW_TIMEOUT + 120.0,
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_refresh", rid, f"отказ {exc.code}")
        raise
    detail = "итог ?"
    if isinstance(answer, dict):
        detail = f"итог {answer.get('result', '')}"
        if answer.get("error_code"):
            detail += f" ({answer['error_code']})"
        sections = answer.get("sections")
        if isinstance(sections, list):
            failed = sum(1 for s in sections if isinstance(s, dict) and s.get("state") != "ok")
            detail += f"; разделов {len(sections)}, с ошибкой {failed}"
    _audit(store, session, req, "pcadmin_router_refresh", rid, detail)
    return answer


@router.get("/routers/{router_id}/sections")
def list_router_sections(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/sections")


@router.get("/routers/{router_id}/sections/{section}")
def get_router_section(router_id: str, section: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/sections/{_section_name(section)}")


@router.get("/routers/{router_id}/log")
def get_router_log(
    router_id: str,
    req: Request,
    session: Session,
    pc: Pc,
    store: StoreDep,
    lines: int = 200,
    topic: str | None = None,
) -> Any:
    # Журнал читается с роутера при каждом запросе и нигде не хранится; в аудит панели — только число строк.
    rid = _router_id(router_id)
    params: dict[str, Any] = {"lines": max(1, min(lines, MAX_LOG_LINES))}
    if topic:
        params["topic"] = topic[:20]
    try:
        answer = _call(pc, session, "GET", f"/v1/routers/{rid}/log", params=params, timeout=SLOW_TIMEOUT + 30.0)
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_log", rid, f"отказ {exc.code}")
        raise
    count = len(answer.get("lines", [])) if isinstance(answer, dict) else 0
    code = answer.get("error_code") if isinstance(answer, dict) else None
    _audit(store, session, req, "pcadmin_router_log", rid, f"строк {count}" + (f" ({code})" if code else ""))
    return answer


@router.post("/routers/{router_id}/config/snapshot")
def snapshot_router_config(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    rid = _router_id(router_id)
    try:
        answer = _call(
            pc,
            session,
            "POST",
            f"/v1/routers/{rid}/config/snapshot",
            idempotency_action="router-config-snapshot",
            timeout=SLOW_TIMEOUT + 90.0,
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_config_snapshot", rid, f"отказ {exc.code}")
        raise
    detail = "итог ?"
    if isinstance(answer, dict):
        detail = "новая версия" if answer.get("changed") else "без изменений"
        if answer.get("error_code"):
            detail = f"отказ {answer['error_code']}"
    _audit(store, session, req, "pcadmin_router_config_snapshot", rid, detail)
    return answer


@router.get("/routers/{router_id}/config/snapshots")
def list_router_config_snapshots(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/config/snapshots")


@router.get("/routers/{router_id}/config/diff")
def diff_router_config(router_id: str, session: Session, pc: Pc, from_: int = Query(alias="from"), to: int = 0) -> Any:
    params = {"from": max(from_, 0), "to": max(to, 0)}
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/config/diff", params=params)


@router.get("/routers/{router_id}/config/snapshots/{snapshot_id}")
def get_router_config_snapshot(router_id: str, snapshot_id: int, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/config/snapshots/{max(snapshot_id, 0)}")


@router.get("/routers/{router_id}/config/snapshots/{snapshot_id}/download")
def download_router_config_snapshot(
    router_id: str, snapshot_id: int, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Response:
    rid = _router_id(router_id)
    sid = max(snapshot_id, 0)
    try:
        body = _call(pc, session, "GET", f"/v1/routers/{rid}/config/snapshots/{sid}/download", text=True)
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_config_download", rid, f"отказ {exc.code}")
        raise
    _audit(store, session, req, "pcadmin_router_config_download", rid, f"версия {sid}")
    return Response(
        content=body,
        media_type="text/plain; charset=utf-8",
        headers={
            "Content-Disposition": f'attachment; filename="router-config-{sid}.rsc"',
            "Cache-Control": "no-store",
        },
    )


# --- запись на роутеры (шаг 10.19b/c) -------------------------------------------------------------------------------
# Запись разрешена, только когда в pc-admin включён режим PC_ADMIN_ROUTER_WRITE_MODE=all (эталон и боевой сервер) и у
# роутера снят флаг read_only; иначе pc-admin отвечает 403 forbidden_by_guard. Каждое действие — отдельная операция
# (ключ идемпотентности уникален). Значения запроса (адреса, MAC, порты, имена) в аудит панели не попадают: только
# действие, id роутера и итог. Ограничение SSH — только роль admin. Массовой записи нет, кроме установки доступа
# по ключу (до 10 роутеров, остановка на первом сбое).
WRITE_TIMEOUT = SLOW_TIMEOUT + 190.0
INSTALL_TIMEOUT = SLOW_TIMEOUT + 220.0
MAX_INSTALL_BATCH = 10
RESTRICT_WORD = "restrict-ssh"


class RouterLeaseBody(BaseModel):
    """Действие над арендой DHCP. Правила полей проверяет pc-admin: источник истины — он."""

    model_config = ConfigDict(extra="forbid")

    action: Literal["make_static", "add", "disable", "enable", "delete"]
    address: str | None = Field(default=None, max_length=15)
    mac_address: str | None = Field(default=None, max_length=17)
    server: str | None = Field(default=None, max_length=32)
    dry_run: StrictBool = False


class RouterClientCommentBody(BaseModel):
    """Название устройства (comment аренды DHCP). Правила полей проверяет pc-admin: источник истины — он."""

    model_config = ConfigDict(extra="forbid")

    mac: str = Field(max_length=17)
    comment: str = Field(max_length=400)
    dry_run: StrictBool = False


class RouterNatBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    action: Literal["add", "disable", "enable", "delete"]
    label: str | None = Field(default=None, max_length=20)
    protocol: Literal["tcp", "udp"] | None = None
    dst_port: str | None = Field(default=None, max_length=11)
    to_address: str | None = Field(default=None, max_length=15)
    to_port: int | None = Field(default=None, ge=0, le=65535)
    in_interface: str | None = Field(default=None, max_length=32)
    dry_run: StrictBool = False


class RouterFilterRuleBody(BaseModel):
    """Правило firewall filter (шаг 10.20). Правила полей проверяет pc-admin: источник истины — он."""

    model_config = ConfigDict(extra="forbid")

    action: Literal["add", "enable", "disable", "delete"]
    label: str | None = Field(default=None, max_length=20)
    chain: Literal["input", "forward", "output"] | None = None
    rule_action: Literal["accept", "drop", "reject"] | None = None
    protocol: Literal["tcp", "udp", "icmp"] | None = None
    src_address: str | None = Field(default=None, max_length=18)
    dst_address: str | None = Field(default=None, max_length=18)
    src_port: str | None = Field(default=None, max_length=11)
    dst_port: str | None = Field(default=None, max_length=11)
    in_interface: str | None = Field(default=None, max_length=32)
    out_interface: str | None = Field(default=None, max_length=32)
    place: Literal["top", "bottom"] | None = None
    dry_run: StrictBool = False


class RouterAddressBody(BaseModel):
    """Запись адресного списка (шаг 10.20): add или delete по паре «список + адрес»."""

    model_config = ConfigDict(extra="forbid")

    action: Literal["add", "delete"]
    list: str = Field(max_length=32)
    address: str = Field(max_length=18)
    dry_run: StrictBool = False


class RouterServicesBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    services: list[Literal["telnet", "ftp", "www", "api", "api-ssl"]] = Field(min_length=1, max_length=5)
    dry_run: StrictBool = False


class RouterRestrictBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    confirm: str = Field(max_length=40)
    dry_run: StrictBool = False


class RouterInstallBatchBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    ids: list[str] = Field(min_length=1, max_length=MAX_INSTALL_BATCH)

    @field_validator("ids")
    @classmethod
    def _ids_valid(cls, ids: list[str]) -> list[str]:
        if any(not _MACHINE_ID.match(i) for i in ids) or len(set(ids)) != len(ids):
            raise ValueError("ids")
        return ids


def _router_write(
    action: str,
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
    rid: str,
    path: str,
    *,
    idempotency_action: str,
    payload: dict[str, Any] | None = None,
    verb: str = "",
    timeout: float = WRITE_TIMEOUT,
) -> Any:
    """Запись на роутер через pc-admin. В аудит панели: действие (verb), итог и код отказа — без значений запроса."""
    kwargs: dict[str, Any] = {"idempotency_action": idempotency_action, "timeout": timeout}
    if payload is not None:
        kwargs["json"] = payload
    prefix = f"{verb}; " if verb else ""
    try:
        answer = _call(pc, session, "POST", path, **kwargs)
    except APIProblem as exc:
        _audit(store, session, req, action, rid, f"{prefix}отказ {exc.code}")
        raise
    status = answer.get("status", "") if isinstance(answer, dict) else ""
    _audit(store, session, req, action, rid, f"{prefix}итог {status}")
    return answer


def _dry(flag: bool) -> str:
    return "; пробный прогон" if flag else ""


@router.post("/routers/{router_id}/dhcp/lease-action")
def router_dhcp_lease(
    router_id: str, body: RouterLeaseBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_dhcp_lease",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/dhcp/lease-action",
        idempotency_action="router-dhcp-lease",
        payload=body.model_dump(exclude_none=True),
        verb=body.action + _dry(body.dry_run),
    )


@router.post("/routers/{router_id}/clients/comment")
def router_client_comment(
    router_id: str, body: RouterClientCommentBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    """Смена названия устройства прямо на роутере (защита записи на это действие не распространяется)."""
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_client_comment",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/clients/comment",
        idempotency_action="router-client-comment",
        payload=body.model_dump(),
        verb="название" + _dry(body.dry_run),
    )


@router.post("/routers/{router_id}/nat/forward")
def router_nat_forward(
    router_id: str, body: RouterNatBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_nat_forward",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/nat/forward",
        idempotency_action="router-nat-forward",
        payload=body.model_dump(exclude_none=True),
        verb=body.action + _dry(body.dry_run),
    )


@router.get("/routers/{router_id}/nat/owned")
def get_router_owned_nat(router_id: str, session: Session, pc: Pc) -> Any:
    """Свои правила проброса (метка pcadmin:) — выбор действия без номеров объектов. Ничего не пишет и не аудируется."""
    rid = _router_id(router_id)
    return _call(pc, session, "GET", f"/v1/routers/{rid}/nat/owned", timeout=SLOW_TIMEOUT + 30.0)


@router.post("/routers/{router_id}/firewall/filter")
def router_filter_rule(
    router_id: str, body: RouterFilterRuleBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_filter_rule",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/firewall/filter",
        idempotency_action="router-filter-rule",
        payload=body.model_dump(exclude_none=True),
        verb=body.action + _dry(body.dry_run),
    )


@router.get("/routers/{router_id}/firewall/rules")
def get_router_filter_rules(router_id: str, session: Session, pc: Pc) -> Any:
    """Свои правила filter (метка pcadmin:) — выбор действия без номеров объектов. Ничего не хранится."""
    rid = _router_id(router_id)
    return _call(pc, session, "GET", f"/v1/routers/{rid}/firewall/rules", timeout=SLOW_TIMEOUT + 30.0)


@router.post("/routers/{router_id}/firewall/address-list")
def router_address_entry(
    router_id: str, body: RouterAddressBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_address_list",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/firewall/address-list",
        idempotency_action="router-address-list",
        payload=body.model_dump(exclude_none=True),
        verb=body.action + _dry(body.dry_run),
    )


@router.get("/routers/{router_id}/firewall/address-list")
def get_router_address_list(
    router_id: str, session: Session, pc: Pc, list_name: Annotated[str, Query(alias="list", max_length=32)] = ""
) -> Any:
    """Записи адресного списка по имени (только чтение)."""
    rid = _router_id(router_id)
    params = {"list": list_name[:32]}
    return _call(
        pc, session, "GET", f"/v1/routers/{rid}/firewall/address-list", params=params, timeout=SLOW_TIMEOUT + 30.0
    )


@router.post("/routers/{router_id}/services/disable")
def router_disable_services(
    router_id: str, body: RouterServicesBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_services_disable",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/services/disable",
        idempotency_action="router-services-disable",
        payload=body.model_dump(exclude_none=True),
        verb=f"сервисов {len(body.services)}" + _dry(body.dry_run),
    )


@router.post("/routers/{router_id}/access/install")
def router_install_access(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    # Ключ создаётся в pc-admin; панель его не видит. В ответе — тип и отпечаток открытого ключа.
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_install_access",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/access/install",
        idempotency_action="router-install-access",
        timeout=INSTALL_TIMEOUT,
    )


@router.get("/routers/access/install")
def routers_install_batch_status(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/access/install")


@router.post("/routers/access/install", status_code=202)
def install_routers_access_batch(
    body: RouterInstallBatchBody, req: Request, session: Session, pc: Pc, store: StoreDep
) -> Any:
    try:
        answer = _call(
            pc,
            session,
            "POST",
            "/v1/routers/access/install",
            json={"ids": body.ids},
            idempotency_action="routers-install-access-bulk",
        )
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_routers_install_access_bulk", details=f"отказ {exc.code}")
        raise
    accepted = answer.get("accepted", 0) if isinstance(answer, dict) else 0
    _audit(
        store,
        session,
        req,
        "pcadmin_routers_install_access_bulk",
        details=f"выбрано {len(body.ids)}, принято {accepted}",
    )
    return answer


@router.post("/routers/{router_id}/access/restrict-ssh")
def router_restrict_ssh(
    router_id: str, body: RouterRestrictBody, req: Request, session: AdminSession, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    if body.confirm != RESTRICT_WORD:
        raise APIProblem(400, "validation_failed", "Неверный запрос", f"confirm: ожидается слово {RESTRICT_WORD}")
    return _router_write(
        "pcadmin_router_restrict_ssh",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/access/restrict-ssh",
        idempotency_action="router-restrict-ssh",
        payload=body.model_dump(),
        verb=_dry(body.dry_run).lstrip("; "),
    )


@router.post("/routers/{router_id}/access/restrict-ssh/confirm")
def router_confirm_ssh(router_id: str, req: Request, session: AdminSession, pc: Pc, store: StoreDep) -> Any:
    rid = _router_id(router_id)
    return _router_write(
        "pcadmin_router_restrict_confirm",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/access/restrict-ssh/confirm",
        idempotency_action="router-restrict-confirm",
    )


# --- обслуживание роутеров (шаг 10.22): бэкапы, перезагрузка, обновление RouterOS и прошивки -------------------------
# Права: проверка обновлений, создание бэкапа, список бэкапов, сводка и состояние — pc_admin и admin; всё остальное
# (права обслуживания, перезагрузка, обновление RouterOS и прошивки, утверждение версии, скачивание и удаление бэкапа) —
# только admin. Слово подтверждения (название объекта) панель не проверяет и не пишет в аудит: сверку делает pc-admin,
# в аудит панели идут действие, id роутера и итог. Тело бинарного бэкапа отдаётся потоком и нигде не журналируется.
MAINT_TIMEOUT = SLOW_TIMEOUT + 450.0
MAINT_ACCESS_WORD = "maintenance"
_BACKUP_NAME = re.compile(r'^attachment; filename="pcadmin-\d{8}-\d{6}-\d{1,12}\.backup"$')


class RouterMaintenanceBody(BaseModel):
    """Тяжёлая операция: слово подтверждения — название объекта (вводится вручную) и подтверждение запасного доступа.
    Сверку названия делает pc-admin: источник истины — он."""

    model_config = ConfigDict(extra="forbid")

    confirm: str = Field(max_length=300)
    fallback_access: StrictBool


class RouterMaintenanceAccessBody(BaseModel):
    model_config = ConfigDict(extra="forbid")

    enable: StrictBool
    confirm: str = Field(max_length=40)
    dry_run: StrictBool = False


class ApprovedVersionBody(BaseModel):
    """Разрешённая версия линейки. Шаблон версии и совпадение линейки проверяет pc-admin."""

    model_config = ConfigDict(extra="forbid")

    version: str = Field(max_length=16)


def _maint_write(
    action: str,
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
    rid: str,
    path: str,
    *,
    idempotency_action: str,
    payload: dict[str, Any] | None = None,
    params: dict[str, Any] | None = None,
    verb: str = "",
    method: str = "POST",
) -> Any:
    """Действие обслуживания через pc-admin. В аудит панели: действие, итог и код отказа — без значений запроса."""
    kwargs: dict[str, Any] = {"idempotency_action": idempotency_action, "timeout": MAINT_TIMEOUT}
    if payload is not None:
        kwargs["json"] = payload
    if params is not None:
        kwargs["params"] = params
    prefix = f"{verb}; " if verb else ""
    try:
        answer = _call(pc, session, method, path, **kwargs)
    except APIProblem as exc:
        _audit(store, session, req, action, rid, f"{prefix}отказ {exc.code}")
        raise
    status = answer.get("status", "") if isinstance(answer, dict) else ""
    if isinstance(answer, dict) and isinstance(answer.get("operation"), dict):
        status = f"{status}; операция {answer['operation'].get('id', '')}"
    _audit(store, session, req, action, rid, f"{prefix}итог {status}".rstrip())
    return answer


@router.get("/routers/updates/status")
def routers_updates_status(session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", "/v1/routers/updates/status")


@router.put("/routers/updates/approved/{major}")
def set_router_approved_version(
    major: int, body: ApprovedVersionBody, req: Request, session: AdminSession, pc: Pc, store: StoreDep
) -> Any:
    if major not in (6, 7):
        raise APIProblem(400, "validation_failed", "Неверный запрос", "major: ожидается линейка 6 или 7")
    return _maint_write(
        "pcadmin_router_update_approve",
        req,
        session,
        pc,
        store,
        f"major-{major}",
        f"/v1/routers/updates/approved/{major}",
        idempotency_action="router-update-approve",
        payload=body.model_dump(),
        method="PUT",
    )


@router.get("/routers/{router_id}/maintenance")
def get_router_maintenance(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/maintenance")


@router.post("/routers/{router_id}/updates/check")
def check_router_updates(router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep) -> Any:
    rid = _router_id(router_id)
    return _maint_write(
        "pcadmin_router_update_check",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/updates/check",
        idempotency_action="router-update-check",
    )


@router.post("/routers/{router_id}/access/maintenance")
def router_maintenance_access(
    router_id: str, body: RouterMaintenanceAccessBody, req: Request, session: AdminSession, pc: Pc, store: StoreDep
) -> Any:
    rid = _router_id(router_id)
    if body.confirm != MAINT_ACCESS_WORD:
        raise APIProblem(400, "validation_failed", "Неверный запрос", f"confirm: ожидается слово {MAINT_ACCESS_WORD}")
    return _maint_write(
        "pcadmin_router_maintenance_access",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/access/maintenance",
        idempotency_action="router-maintenance-access",
        payload=body.model_dump(),
        verb=("включить" if body.enable else "выключить") + _dry(body.dry_run),
    )


@router.get("/routers/{router_id}/backups")
def list_router_backups(router_id: str, session: Session, pc: Pc) -> Any:
    return _call(pc, session, "GET", f"/v1/routers/{_router_id(router_id)}/backups")


@router.post("/routers/{router_id}/backups")
def create_router_backup(
    router_id: str, req: Request, session: Session, pc: Pc, store: StoreDep, dry_run: bool = False
) -> Any:
    rid = _router_id(router_id)
    return _maint_write(
        "pcadmin_router_backup_create",
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}/backups",
        idempotency_action="router-backup-create",
        params={"dry_run": "true"} if dry_run else None,
        verb=_dry(dry_run).lstrip("; "),
    )


@router.delete("/routers/{router_id}/backups/{backup_id}", status_code=204)
def delete_router_backup(
    router_id: str, backup_id: int, req: Request, session: AdminSession, pc: Pc, store: StoreDep
) -> Response:
    rid = _router_id(router_id)
    bid = max(backup_id, 0)
    try:
        _call(pc, session, "DELETE", f"/v1/routers/{rid}/backups/{bid}")
    except APIProblem as exc:
        _audit(store, session, req, "pcadmin_router_backup_delete", rid, f"отказ {exc.code}")
        raise
    _audit(store, session, req, "pcadmin_router_backup_delete", rid, f"бэкап {bid}")
    return Response(status_code=204)


@router.get("/routers/{router_id}/backups/{backup_id}/download")
def download_router_backup(
    router_id: str, backup_id: int, req: Request, session: AdminSession, pc: Pc, store: StoreDep
) -> StreamingResponse:
    """Бинарный бэкап потоком: тело не буферизуется и не журналируется (в нём пароли и ключи роутера). Аудит — до
    первого байта (ошибка pc-admin приходит до тела)."""
    rid = _router_id(router_id)
    bid = max(backup_id, 0)
    try:
        stream = pc.open_stream(
            "GET",
            f"/v1/routers/{rid}/backups/{bid}/download",
            actor=session.user_login,
            request_id=get_current_request_id(),
            timeout=SLOW_TIMEOUT + 110.0,
        )
    except PcAdminError as exc:
        _audit(store, session, req, "pcadmin_router_backup_download", rid, f"отказ {exc.code}")
        headers = {"Retry-After": exc.retry_after} if exc.retry_after else None
        raise APIProblem(exc.status, exc.code, exc.title, exc.detail, headers) from None
    _audit(store, session, req, "pcadmin_router_backup_download", rid, f"бэкап {bid}")
    disposition = stream.headers.get("content-disposition", "")
    if not _BACKUP_NAME.match(disposition):
        disposition = 'attachment; filename="pcadmin-backup.backup"'
    return StreamingResponse(
        stream.iter_bytes(),
        media_type="application/octet-stream",
        headers={"Content-Disposition": disposition, "Cache-Control": "no-store"},
    )


def _heavy(
    action: str,
    path: str,
    idempotency_action: str,
    router_id: str,
    body: RouterMaintenanceBody,
    req: Request,
    session: UserSession,
    pc: PcAdminAdapter,
    store: Store,
    dry_run: bool,
) -> Any:
    rid = _router_id(router_id)
    return _maint_write(
        action,
        req,
        session,
        pc,
        store,
        rid,
        f"/v1/routers/{rid}{path}",
        idempotency_action=idempotency_action,
        payload=body.model_dump(),
        params={"dry_run": "true"} if dry_run else None,
        verb=_dry(dry_run).lstrip("; "),
    )


@router.post("/routers/{router_id}/reboot", status_code=202)
def reboot_router(
    router_id: str,
    body: RouterMaintenanceBody,
    req: Request,
    session: AdminSession,
    pc: Pc,
    store: StoreDep,
    dry_run: bool = False,
) -> Any:
    return _heavy(
        "pcadmin_router_reboot", "/reboot", "router-reboot", router_id, body, req, session, pc, store, dry_run
    )


@router.post("/routers/{router_id}/updates/install", status_code=202)
def install_router_update(
    router_id: str,
    body: RouterMaintenanceBody,
    req: Request,
    session: AdminSession,
    pc: Pc,
    store: StoreDep,
    dry_run: bool = False,
) -> Any:
    return _heavy(
        "pcadmin_router_update_install",
        "/updates/install",
        "router-update-install",
        router_id,
        body,
        req,
        session,
        pc,
        store,
        dry_run,
    )


@router.post("/routers/{router_id}/updates/firmware", status_code=202)
def upgrade_router_firmware(
    router_id: str,
    body: RouterMaintenanceBody,
    req: Request,
    session: AdminSession,
    pc: Pc,
    store: StoreDep,
    dry_run: bool = False,
) -> Any:
    return _heavy(
        "pcadmin_router_update_firmware",
        "/updates/firmware",
        "router-update-firmware",
        router_id,
        body,
        req,
        session,
        pc,
        store,
        dry_run,
    )
