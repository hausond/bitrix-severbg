"""Маршруты REST API шлюза к камерам Redline."""

from __future__ import annotations

import asyncio
import hashlib
import logging
from typing import Annotated

from fastapi import APIRouter, Depends, Header, Request, Response
from fastapi.responses import PlainTextResponse
from prometheus_client import generate_latest

from redline_gateway.adapters.camera_pool import (
    CameraCooldownError,
    CameraPool,
    CameraUpstreamError,
)
from redline_gateway.adapters.redline_client import HttpResult, RedlineClient
from redline_gateway.api.errors import APIProblem
from redline_gateway.api.schemas import (
    CameraItem,
    CameraList,
    Health,
    PlateChangeRequest,
    PlateCreateRequest,
    PlateDetailsRequest,
    PlateDetailsResponse,
    PlateInfo,
    PlateList,
    PlateOperationResult,
    Readiness,
    ReadinessCheck,
)
from redline_gateway.api.security import get_request_id, require_caller
from redline_gateway.domain.guards import check_write_allowed, normalize_plate
from redline_gateway.domain.pii import mask_plate
from redline_gateway.store.idempotency import IdempotencyStore

logger = logging.getLogger(__name__)
router = APIRouter()

COLOR_NAMES = {0: "Синий", 1: "Зелёный", 2: "Жёлтый", 3: "Чёрный", 4: "Белый", 5: "Прочее"}


def _owner(place: str, owner: str) -> str:
    p = (place or "").strip()
    o = (owner or "").strip()
    return f"{p} {o}".strip()


# ---------- Служебные эндпоинты ----------


@router.get("/healthz", response_model=Health, tags=["service"])
async def get_healthz(request_id: Annotated[str, Depends(get_request_id)]) -> Response:
    """Проверка живости процесса."""
    return Response(
        content=Health(status="pass").model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.get("/readyz", response_model=Readiness, tags=["service"])
async def get_readyz(
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
) -> Response:
    """Проверка готовности к обработке трафика."""
    store: IdempotencyStore | None = getattr(request.app.state, "idempotency_store", None)
    pool: CameraPool | None = getattr(request.app.state, "camera_pool", None)

    checks = []
    status = "pass"

    if store is not None:
        try:
            store.cleanup_old_keys(3600)
            checks.append(ReadinessCheck(name="sqlite", status="pass", message="БД доступна"))
        except Exception as exc:
            status = "fail"
            checks.append(ReadinessCheck(name="sqlite", status="fail", message=str(exc)))
    else:
        status = "fail"
        checks.append(
            ReadinessCheck(name="sqlite", status="fail", message="БД не инициализирована")
        )

    if pool is not None:
        cams = pool.list_cameras_config()
        checks.append(
            ReadinessCheck(
                name="cameras_config",
                status="pass",
                message=f"Загружено камер: {len(cams)}",
            )
        )
    else:
        status = "fail"
        checks.append(
            ReadinessCheck(name="cameras_config", status="fail", message="Пул камер не готов")
        )

    code = 200 if status == "pass" else 503
    return Response(
        content=Readiness(status=status, checks=checks).model_dump_json(),  # type: ignore[arg-type]
        status_code=code,
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.get("/metrics", tags=["service"])
async def get_metrics() -> PlainTextResponse:
    """Метрики Prometheus."""
    return PlainTextResponse(generate_latest())


# ---------- Камеры ----------


@router.get("/v1/cameras", response_model=CameraList, tags=["cameras"])
async def list_cameras(
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
) -> Response:
    """Список настроенных камер и их текущее состояние."""
    pool: CameraPool = request.app.state.camera_pool
    cams = pool.list_cameras_config()
    items = [CameraItem(**pool.get_camera_status(c.id)) for c in cams]
    res = CameraList(items=items, total=len(items))
    return Response(
        content=res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.get("/v1/cameras/{camera_id}", response_model=CameraItem, tags=["cameras"])
async def get_camera(
    camera_id: str,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
) -> Response:
    """Состояние конкретной камеры."""
    pool: CameraPool = request.app.state.camera_pool
    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' отсутствует в списке настроенных камер",
        )
    res = CameraItem(**pool.get_camera_status(camera_id))
    return Response(
        content=res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


# ---------- Номера (Чтение) ----------


@router.get("/v1/cameras/{camera_id}/plates", response_model=PlateList, tags=["plates"])
async def list_plates(
    camera_id: str,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
    group: int = 1,
) -> Response:
    """Полный список номеров группы на камере."""
    pool: CameraPool = request.app.state.camera_pool
    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' не найдена",
        )

    try:
        http_res = await asyncio.to_thread(
            pool.execute,
            camera_id,
            "AddedPlates/GetId",
            lambda cli: cli.plates_get_id([group]),
        )
    except CameraCooldownError as exc:
        raise APIProblem(
            status_code=503,
            code="upstream_unavailable",
            title="Камера в защитном кулдауне",
            detail=str(exc),
            headers={"Retry-After": str(int(exc.remaining_seconds))},
        ) from exc
    except CameraUpstreamError as exc:
        raise APIProblem(
            status_code=502,
            code="upstream_unavailable",
            title="Камера недоступна",
            detail=str(exc),
        ) from exc

    if http_res.status != 200:
        err_body = http_res.body.decode("utf-8", errors="replace")[:100]
        raise APIProblem(
            status_code=502,
            code="upstream_unavailable",
            title="Камера вернула ошибку",
            detail=f"HTTP {http_res.status}: {err_body}",
        )

    data = http_res.json().get("data", {})
    plates_raw = data.get("PlatesId", [])
    plates = [str(p).strip() for p in plates_raw if str(p).strip()]

    res = PlateList(camera_id=camera_id, group=group, items=plates, total=len(plates))
    return Response(
        content=res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.post(
    "/v1/cameras/{camera_id}/plates/details",
    response_model=PlateDetailsResponse,
    tags=["plates"],
)
async def get_plates_details(
    camera_id: str,
    body: PlateDetailsRequest,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
) -> Response:
    """Детали номеров по их идентификаторам (AddedPlates/GetById)."""
    pool: CameraPool = request.app.state.camera_pool
    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' не найдена",
        )

    if not body.plate_ids:
        res = PlateDetailsResponse(camera_id=camera_id, group=body.group, items=[], total=0)
        return Response(
            content=res.model_dump_json(),
            media_type="application/json",
            headers={"X-Request-ID": request_id},
        )

    # Запрашиваем детали пачками по 100 номеров
    chunk_size = 100
    all_infos: list[PlateInfo] = []

    try:
        for i in range(0, len(body.plate_ids), chunk_size):
            chunk = body.plate_ids[i : i + chunk_size]

            def _fetch_chunk(cli: RedlineClient, c: list[str] = chunk) -> HttpResult:
                return cli.plates_get_by_id(c)

            http_res = await asyncio.to_thread(
                pool.execute,
                camera_id,
                "AddedPlates/GetById",
                _fetch_chunk,
            )
            if http_res.status != 200:
                raise CameraUpstreamError(camera_id, f"HTTP {http_res.status} при чтении деталей")

            data = http_res.json().get("data", {})
            for p in data.get("PlateInfo", []):
                color_code = int(p.get("PlateColor", 0) or 0)
                all_infos.append(
                    PlateInfo(
                        plate=str(p.get("Id", "")),
                        group=int(p.get("GrpId", body.group) or body.group),
                        plate_color=color_code,
                        color_name=COLOR_NAMES.get(color_code, "—"),
                        owner=str(p.get("Owner", "")),
                        phone=str(p.get("Phone", "")),
                        car_brand=str(p.get("CarBrand", "")),
                        car_type=str(p.get("CarType", "")),
                        remark=str(p.get("Remark", "")),
                    )
                )
    except CameraCooldownError as exc:
        raise APIProblem(
            status_code=503,
            code="upstream_unavailable",
            title="Камера в защитном кулдауне",
            detail=str(exc),
            headers={"Retry-After": str(int(exc.remaining_seconds))},
        ) from exc
    except CameraUpstreamError as exc:
        raise APIProblem(
            status_code=502,
            code="upstream_unavailable",
            title="Камера недоступна",
            detail=str(exc),
        ) from exc

    res = PlateDetailsResponse(
        camera_id=camera_id,
        group=body.group,
        items=all_infos,
        total=len(all_infos),
    )
    return Response(
        content=res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


# ---------- Номера (Запись: Add, Remove, Change) ----------


@router.post("/v1/cameras/{camera_id}/plates", response_model=PlateOperationResult, tags=["plates"])
async def add_plate(
    camera_id: str,
    body: PlateCreateRequest,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
    idempotency_key: Annotated[str | None, Header(alias="Idempotency-Key")] = None,
) -> Response:
    """Добавить госномер в белый список камеры."""
    if not idempotency_key or not idempotency_key.strip():
        raise APIProblem(
            status_code=400,
            code="validation_failed",
            title="Отсутствует заголовок Idempotency-Key",
            detail="Все мутирующие операции требуют обязательный заголовок Idempotency-Key",
        )

    store: IdempotencyStore = request.app.state.idempotency_store
    pool: CameraPool = request.app.state.camera_pool
    settings = request.app.state.settings

    # 1. Проверяем повтор по ключу идемпотентности
    params_hash = hashlib.sha256(body.model_dump_json().encode("utf-8")).hexdigest()
    cached = store.get_key(idempotency_key)
    if cached is not None:
        logger.info(
            "Повтор операции по сохраненному ключу идемпотентности",
            extra={"camera_id": camera_id, "operation": "add", "plate": body.plate},
        )
        return Response(
            content=cached.response_body,
            status_code=cached.response_status,
            media_type="application/json",
            headers={"X-Request-ID": request_id, "Idempotency-Replay": "true"},
        )

    # 2. Проверяем существование камеры
    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' не найдена",
        )

    plate = normalize_plate(body.plate)
    if not plate:
        raise APIProblem(
            status_code=400,
            code="validation_failed",
            title="Некорректный госномер",
            detail="Номер не может быть пустым",
        )

    # 3. Защита от записи в шлюзе (§7)
    allowed, reason = check_write_allowed(settings.write_mode, plate, set(settings.test_plates))
    if not allowed:
        logger.warning(
            "Запись отклонена защитой шлюза",
            extra={"camera_id": camera_id, "operation": "add", "plate": plate},
        )
        raise APIProblem(
            status_code=403,
            code="forbidden_by_guard",
            title="Запись отклонена защитой",
            detail=reason,
        )

    # 4. Выполнение операции Plates/Add
    owner_str = _owner(body.place, body.owner)
    info = {
        "Id": plate,
        "GrpId": body.group,
        "PlateColor": body.plate_color,
        "Sex": 0,
        "CarBrand": body.car_brand,
        "CarType": body.car_type,
        "Owner": owner_str,
        "IdCode": "",
        "Job": "",
        "Phone": body.phone,
        "Domicile": "",
        "Remark": body.remark,
    }

    try:
        http_res = await asyncio.to_thread(
            pool.execute,
            camera_id,
            "Plates/Add",
            lambda cli: cli.plates_add([info]),
            timeout=30.0,
        )
    except CameraCooldownError as exc:
        raise APIProblem(
            status_code=503,
            code="upstream_unavailable",
            title="Камера в защитном кулдауне",
            detail=str(exc),
            headers={"Retry-After": str(int(exc.remaining_seconds))},
        ) from exc
    except CameraUpstreamError as exc:
        # Неоднозначный исход — проверяем факт через GetById
        logger.warning(
            "Неоднозначный исход операции add, проверяем фактическое состояние",
            extra={"camera_id": camera_id, "operation": "add", "plate": plate},
        )
        recovered = await _verify_plate_exists(pool, camera_id, plate)
        if recovered:
            op_res = PlateOperationResult(
                camera_id=camera_id,
                operation="add",
                plate=plate,
                group=body.group,
                result="ok",
                message=f"добавлен {plate} (подтверждено после таймаута)",
            )
            store.save_key(
                idempotency_key,
                caller,
                "POST",
                request.url.path,
                params_hash,
                200,
                op_res.model_dump_json(),
            )
            return Response(
                content=op_res.model_dump_json(),
                media_type="application/json",
                headers={"X-Request-ID": request_id},
            )
        raise APIProblem(
            status_code=504,
            code="outcome_unknown",
            title="Исход операции неизвестен",
            detail=(
                f"Таймаут сокета при добавлении {mask_plate(plate)}; "
                "состояние в камере не подтверждено"
            ),
        ) from exc

    # Анализ ответа камеры
    data = http_res.json().get("data", {})
    codes = data.get("Result", [])
    if isinstance(codes, int):
        codes = [codes]

    # Код -2: номер уже есть в базе
    if codes == [-2]:
        if body.owner or body.phone:
            # Обновляем данные владельца
            await asyncio.to_thread(
                pool.execute,
                camera_id,
                "Plates/Modify",
                lambda cli: cli.plates_modify([info]),
                timeout=30.0,
            )
            msg = f"номер {plate} уже есть — данные обновлены"
        else:
            msg = "номер уже есть (пропуск)"
        op_res = PlateOperationResult(
            camera_id=camera_id,
            operation="add",
            plate=plate,
            group=body.group,
            result="ok",
            message=msg,
        )
    elif codes == [0]:
        op_res = PlateOperationResult(
            camera_id=camera_id,
            operation="add",
            plate=plate,
            group=body.group,
            result="ok",
            message=f"добавлен {plate}",
        )
    else:
        raise APIProblem(
            status_code=502,
            code="upstream_unavailable",
            title="Ошибка камеры при добавлении номера",
            detail=f"Камера вернула Result: {codes}",
        )

    # 5. Сохраняем результат в хранилище идемпотентности
    store.save_key(
        idempotency_key,
        caller,
        "POST",
        request.url.path,
        params_hash,
        200,
        op_res.model_dump_json(),
    )
    return Response(
        content=op_res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.delete(
    "/v1/cameras/{camera_id}/plates/{plate}",
    response_model=PlateOperationResult,
    tags=["plates"],
)
async def remove_plate(
    camera_id: str,
    plate: str,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
    group: int = 1,
    idempotency_key: Annotated[str | None, Header(alias="Idempotency-Key")] = None,
) -> Response:
    """Удалить госномер из белого списка камеры."""
    if not idempotency_key or not idempotency_key.strip():
        raise APIProblem(
            status_code=400,
            code="validation_failed",
            title="Отсутствует заголовок Idempotency-Key",
            detail="Все мутирующие операции требуют обязательный заголовок Idempotency-Key",
        )

    store: IdempotencyStore = request.app.state.idempotency_store
    pool: CameraPool = request.app.state.camera_pool
    settings = request.app.state.settings

    # 1. Проверяем повтор по ключу идемпотентности
    params_hash = hashlib.sha256(f"{plate}:{group}".encode()).hexdigest()
    cached = store.get_key(idempotency_key)
    if cached is not None:
        return Response(
            content=cached.response_body,
            status_code=cached.response_status,
            media_type="application/json",
            headers={"X-Request-ID": request_id, "Idempotency-Replay": "true"},
        )

    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' не найдена",
        )

    norm_plate = normalize_plate(plate)

    # 2. Защита от записи в шлюзе (§7)
    allowed, reason = check_write_allowed(
        settings.write_mode, norm_plate, set(settings.test_plates)
    )
    if not allowed:
        raise APIProblem(
            status_code=403,
            code="forbidden_by_guard",
            title="Запись отклонена защитой",
            detail=reason,
        )

    # 3. Выполнение операции Plates/Remove
    info = {"Id": norm_plate, "GrpId": group}
    try:
        await asyncio.to_thread(
            pool.execute,
            camera_id,
            "Plates/Remove",
            lambda cli: cli.plates_remove([info]),
            timeout=30.0,
        )
    except CameraCooldownError as exc:
        raise APIProblem(
            status_code=503,
            code="upstream_unavailable",
            title="Камера в защитном кулдауне",
            detail=str(exc),
            headers={"Retry-After": str(int(exc.remaining_seconds))},
        ) from exc
    except CameraUpstreamError as exc:
        # Неоднозначный исход — проверяем факт удаления
        still_exists = await _verify_plate_exists(pool, camera_id, norm_plate)
        if not still_exists:
            op_res = PlateOperationResult(
                camera_id=camera_id,
                operation="remove",
                plate=norm_plate,
                group=group,
                result="ok",
                message=f"удалён {norm_plate} (подтверждено после таймаута)",
            )
            store.save_key(
                idempotency_key,
                caller,
                "DELETE",
                request.url.path,
                params_hash,
                200,
                op_res.model_dump_json(),
            )
            return Response(
                content=op_res.model_dump_json(),
                media_type="application/json",
                headers={"X-Request-ID": request_id},
            )
        raise APIProblem(
            status_code=504,
            code="outcome_unknown",
            title="Исход операции неизвестен",
            detail=(
                f"Таймаут сокета при удалении {mask_plate(norm_plate)}; состояние не подтверждено"
            ),
        ) from exc

    op_res = PlateOperationResult(
        camera_id=camera_id,
        operation="remove",
        plate=norm_plate,
        group=group,
        result="ok",
        message=f"удалён {norm_plate}",
    )
    store.save_key(
        idempotency_key,
        caller,
        "DELETE",
        request.url.path,
        params_hash,
        200,
        op_res.model_dump_json(),
    )
    return Response(
        content=op_res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


@router.post(
    "/v1/cameras/{camera_id}/plates/{plate}/change",
    response_model=PlateOperationResult,
    tags=["plates"],
)
async def change_plate(
    camera_id: str,
    plate: str,
    body: PlateChangeRequest,
    request: Request,
    request_id: Annotated[str, Depends(get_request_id)],
    caller: Annotated[str, Depends(require_caller)],
    idempotency_key: Annotated[str | None, Header(alias="Idempotency-Key")] = None,
) -> Response:
    """Заменить старый госномер на новый (remove + add)."""
    if not idempotency_key or not idempotency_key.strip():
        raise APIProblem(
            status_code=400,
            code="validation_failed",
            title="Отсутствует заголовок Idempotency-Key",
            detail="Все мутирующие операции требуют обязательный заголовок Idempotency-Key",
        )

    store: IdempotencyStore = request.app.state.idempotency_store
    pool: CameraPool = request.app.state.camera_pool
    settings = request.app.state.settings

    params_hash = hashlib.sha256(f"{plate}:{body.model_dump_json()}".encode()).hexdigest()
    cached = store.get_key(idempotency_key)
    if cached is not None:
        return Response(
            content=cached.response_body,
            status_code=cached.response_status,
            media_type="application/json",
            headers={"X-Request-ID": request_id, "Idempotency-Replay": "true"},
        )

    cam = pool.get_camera_config(camera_id)
    if not cam:
        raise APIProblem(
            status_code=404,
            code="camera_not_found",
            title="Камера не найдена",
            detail=f"Камера '{camera_id}' не найдена",
        )

    old_p = normalize_plate(plate)
    new_p = normalize_plate(body.new_plate)
    if not new_p:
        raise APIProblem(
            status_code=400,
            code="validation_failed",
            title="Некорректный новый госномер",
            detail="Новый номер не может быть пустым",
        )

    # Проверка защит записи для обоих номеров
    test_set = set(settings.test_plates)
    allowed, reason = check_write_allowed(settings.write_mode, old_p, test_set)
    if not allowed:
        raise APIProblem(
            status_code=403, code="forbidden_by_guard", title="Запись отклонена", detail=reason
        )
    allowed, reason = check_write_allowed(settings.write_mode, new_p, test_set)
    if not allowed:
        raise APIProblem(
            status_code=403, code="forbidden_by_guard", title="Запись отклонена", detail=reason
        )

    # Выполняем remove old plate
    try:
        await asyncio.to_thread(
            pool.execute,
            camera_id,
            "Plates/Remove",
            lambda cli: cli.plates_remove([{"Id": old_p, "GrpId": body.group}]),
            timeout=30.0,
        )
    except Exception as exc:
        raise APIProblem(
            status_code=502,
            code="upstream_unavailable",
            title="Ошибка при удалении старого номера",
            detail=str(exc),
        ) from exc

    # Выполняем add new plate
    owner_str = _owner(body.place, body.owner)
    new_info = {
        "Id": new_p,
        "GrpId": body.group,
        "PlateColor": body.plate_color,
        "Sex": 0,
        "CarBrand": body.car_brand,
        "CarType": body.car_type,
        "Owner": owner_str,
        "IdCode": "",
        "Job": "",
        "Phone": body.phone,
        "Domicile": "",
        "Remark": body.remark,
    }
    try:
        await asyncio.to_thread(
            pool.execute,
            camera_id,
            "Plates/Add",
            lambda cli: cli.plates_add([new_info]),
            timeout=30.0,
        )
    except Exception as exc:
        # Проверяем факт появления нового номера
        recovered = await _verify_plate_exists(pool, camera_id, new_p)
        if not recovered:
            raise APIProblem(
                status_code=504,
                code="outcome_unknown",
                title="Исход операции неизвестен",
                detail=f"Таймаут сокета при добавлении {mask_plate(new_p)} в ходе замены номера",
            ) from exc

    op_res = PlateOperationResult(
        camera_id=camera_id,
        operation="change",
        plate=old_p,
        new_plate=new_p,
        group=body.group,
        result="ok",
        message=f"заменён {old_p} → {new_p}",
    )
    store.save_key(
        idempotency_key,
        caller,
        "POST",
        request.url.path,
        params_hash,
        200,
        op_res.model_dump_json(),
    )
    return Response(
        content=op_res.model_dump_json(),
        media_type="application/json",
        headers={"X-Request-ID": request_id},
    )


async def _verify_plate_exists(pool: CameraPool, camera_id: str, plate: str) -> bool:
    """Проверяет фактическое присутствие номера через GetById (идемпотентное восстановление)."""
    try:
        res = await asyncio.to_thread(
            pool.execute,
            camera_id,
            "AddedPlates/GetById",
            lambda cli: cli.plates_get_by_id([plate]),
            timeout=10.0,
        )
        if res.status != 200:
            return False
        data = res.json().get("data", {})
        infos = data.get("PlateInfo", [])
        return any(normalize_plate(str(p.get("Id", ""))) == normalize_plate(plate) for p in infos)
    except Exception:
        return False
