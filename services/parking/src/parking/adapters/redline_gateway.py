"""Адаптер для взаимодействия с камерами Redline через шлюз redline-gateway."""

from __future__ import annotations

import json
import logging
import os
import sys
import uuid
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener

logger = logging.getLogger(__name__)

# Сгенерированный клиент clients/python/redline_gateway — зависимость пакета (pyproject.toml).
try:
    from redline_gateway import AuthenticatedClient
    from redline_gateway.api.plates import (
        add_plate,
        change_plate,
        get_plates_details,
        list_plates,
        remove_plate,
    )
    from redline_gateway.models.plate_change_request import PlateChangeRequest
    from redline_gateway.models.plate_create_request import PlateCreateRequest
    from redline_gateway.models.plate_details_request import PlateDetailsRequest

    _HAS_GENERATED_CLIENT = True
except Exception:  # noqa: BLE001
    _HAS_GENERATED_CLIENT = False


COLOR_NAMES = {0: "Синий", 1: "Зелёный", 2: "Жёлтый", 3: "Чёрный", 4: "Белый", 5: "Прочее"}


def is_gateway_mode() -> bool:
    """Проверяет, включен ли режим взаимодействия через redline-gateway."""
    return os.environ.get("REDLINE_TRANSPORT", "direct").strip().lower() == "gateway"


def get_gateway_url() -> str:
    """Возвращает URL шлюза redline-gateway."""
    return os.environ.get("PARKING_REDLINE_GW_URL", "http://127.0.0.1:8086").rstrip("/")


def get_gateway_token() -> str:
    """Возвращает Bearer-токен для обращения к шлюзу."""
    return (
        os.environ.get("PARKING_REDLINE_GW_TOKEN", "")
        or os.environ.get("REDLINE_GW_TOKEN_PARKING", "")
    ).strip()


def _make_headers(idempotency_key: str | None = None) -> dict[str, str]:
    token = get_gateway_token()
    headers = {
        "Accept": "application/json",
        "X-Request-ID": str(uuid.uuid4()),
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"
    if idempotency_key:
        headers["Idempotency-Key"] = idempotency_key
    return headers


def gateway_list_cameras() -> list[dict[str, Any]]:
    """Получает полный список настроенных камер и их телеметрию через redline-gateway."""
    base_url = get_gateway_url()
    url = f"{base_url}/v1/cameras"
    headers = _make_headers()
    req = Request(url, headers=headers, method="GET")
    try:
        with build_opener().open(req, timeout=10.0) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            return list(data.get("items", []))
    except Exception as exc:
        logger.warning("сбой запроса /v1/cameras к redline-gateway: %s", exc)
        return []


def gateway_get_camera_status(camera_id: str) -> dict[str, Any]:
    """Получает статус конкретной камеры через redline-gateway."""
    base_url = get_gateway_url()
    url = f"{base_url}/v1/cameras/{camera_id}"
    headers = _make_headers()
    req = Request(url, headers=headers, method="GET")
    try:
        with build_opener().open(req, timeout=10.0) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            return dict(data) if isinstance(data, dict) else {}
    except Exception as exc:
        logger.warning("сбой запроса /v1/cameras/%s к redline-gateway: %s", camera_id, exc)
        return {}


def gateway_camera_sessions() -> dict[str, dict[str, Any]]:
    """Состояние сессий камер в redline-gateway (listCameras): camera_id → сессия без учётных данных.

    Шлюз недоступен или не ответил — пустой словарь (состояние камер в панели тогда без сессий).
    """
    if not _HAS_GENERATED_CLIENT:
        return {}
    from redline_gateway.api.cameras import list_cameras
    from redline_gateway.models.camera_list import CameraList

    try:
        client = AuthenticatedClient(base_url=get_gateway_url(), token=get_gateway_token(), timeout=10.0)
        res = list_cameras.sync_detailed(client=client)
    except Exception as exc:  # noqa: BLE001
        logger.warning("состояние камер redline-gateway не прочитано: %s", type(exc).__name__)
        return {}
    if not isinstance(res.parsed, CameraList):
        return {}
    return {
        c.id: {
            "has_session": bool(c.has_session),
            "in_cooldown": bool(c.in_cooldown),
            "cooldown_remaining_seconds": float(c.cooldown_remaining_seconds or 0),
            "failed_login_attempts": int(c.failed_login_attempts or 0),
        }
        for c in res.parsed.items
    }


def gateway_api_plates(camera_id: str, group: int = 1) -> tuple[list[str] | None, str]:
    """Запрашивает список госномеров камеры через шлюз redline-gateway."""
    base_url = get_gateway_url()
    token = get_gateway_token()

    if _HAS_GENERATED_CLIENT:
        try:
            client = AuthenticatedClient(base_url=base_url, token=token, timeout=30.0)
            res = list_plates.sync_detailed(camera_id=camera_id, group=group, client=client)
            if res.status_code == 200 and res.parsed is not None:
                items = getattr(res.parsed, "items", None) or getattr(res.parsed, "plates", None)
                if items is not None:
                    return list(items), ""
            detail = ""
            if hasattr(res.parsed, "detail") and res.parsed.detail:
                detail = str(res.parsed.detail)
            return None, f"шлюз вернул HTTP {res.status_code}: {detail or res.content.decode('utf-8', errors='replace')}"
        except Exception as exc:  # noqa: BLE001
            return None, f"сбой клиента redline-gateway: {exc}"

    # Fallback на urllib (для окружений без httpx/attrs)
    url = f"{base_url}/v1/cameras/{camera_id}/plates?group={group}"
    headers = _make_headers()
    req = Request(url, headers=headers, method="GET")
    try:
        with build_opener().open(req, timeout=30.0) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            return data.get("items", data.get("plates", [])), ""
    except HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        return None, f"шлюз вернул HTTP {exc.code}: {body}"
    except (URLError, OSError, TimeoutError) as exc:
        return None, f"шлюз недоступен: {exc}"


def gateway_api_plates_details(
    camera_id: str, group: int = 1, ids: list[str] | None = None
) -> tuple[list[dict[str, Any]] | None, str]:
    """Запрашивает детальную информацию по номерам через шлюз redline-gateway."""
    base_url = get_gateway_url()
    token = get_gateway_token()
    plate_ids = ids or []

    if _HAS_GENERATED_CLIENT:
        try:
            client = AuthenticatedClient(base_url=base_url, token=token, timeout=60.0)
            req_body = PlateDetailsRequest(plate_ids=plate_ids, group=group)
            res = get_plates_details.sync_detailed(
                camera_id=camera_id, body=req_body, client=client
            )
            if res.status_code == 200 and res.parsed is not None:
                items = getattr(res.parsed, "items", None) or getattr(res.parsed, "plates", None)
                if items is not None:
                    out = []
                    for p in items:
                        color_code = int(getattr(p, "plate_color", 0) or 0)
                        color_label = getattr(p, "color_name", "") or getattr(p, "color", "") or COLOR_NAMES.get(color_code, "—")
                        out.append({
                            "Id": getattr(p, "plate", ""),
                            "Owner": getattr(p, "owner", "") or "",
                            "Phone": getattr(p, "phone", "") or "",
                            "PlateColor": color_code,
                            "Color": color_label,
                            "GrpId": getattr(p, "group", group) or group,
                            "CarType": getattr(p, "car_type", "") or "",
                            "CarBrand": getattr(p, "car_brand", "") or "",
                            "Remark": getattr(p, "remark", "") or "",
                        })
                    return out, ""
            detail = ""
            if hasattr(res.parsed, "detail") and res.parsed.detail:
                detail = str(res.parsed.detail)
            return None, f"шлюз вернул HTTP {res.status_code}: {detail or res.content.decode('utf-8', errors='replace')}"
        except Exception as exc:  # noqa: BLE001
            return None, f"сбой клиента redline-gateway: {exc}"

    # Fallback на urllib
    url = f"{base_url}/v1/cameras/{camera_id}/plates/details"
    payload = json.dumps({"plate_ids": plate_ids, "group": group}).encode("utf-8")
    headers = _make_headers()
    headers["Content-Type"] = "application/json"
    req = Request(url, data=payload, headers=headers, method="POST")
    try:
        with build_opener().open(req, timeout=60.0) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            out = []
            items = data.get("items", data.get("plates", []))
            for p in items:
                color_code = int(p.get("plate_color", 0) or 0)
                color_label = p.get("color_name") or p.get("color") or COLOR_NAMES.get(color_code, "—")
                out.append({
                    "Id": p.get("plate", ""),
                    "Owner": p.get("owner", ""),
                    "Phone": p.get("phone", ""),
                    "PlateColor": color_code,
                    "Color": color_label,
                    "GrpId": p.get("group", group),
                    "CarType": p.get("car_type", ""),
                    "CarBrand": p.get("car_brand", ""),
                    "Remark": p.get("remark", ""),
                })
            return out, ""
    except HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        return None, f"шлюз вернул HTTP {exc.code}: {body}"
    except (URLError, OSError, TimeoutError) as exc:
        return None, f"шлюз недоступен: {exc}"


def gateway_apply_op(
    cam_id: str,
    op: str,
    plate: str,
    new_plate: str = "",
    place: str = "",
    owner: str = "",
    phone: str = "",
    group: int = 1,
    deal_id: str = "",
) -> dict[str, Any]:
    """Выполняет операцию add/remove/change через шлюз redline-gateway."""
    base_url = get_gateway_url()
    token = get_gateway_token()

    # Генерация стабильного Idempotency-Key
    if deal_id:
        idempotency_key = f"parking-deal-{deal_id}-{op}-{plate}"
    else:
        idempotency_key = f"parking-op-{op}-{plate}-{uuid.uuid4().hex[:12]}"

    if _HAS_GENERATED_CLIENT:
        try:
            client = AuthenticatedClient(base_url=base_url, token=token, timeout=30.0)
            if op == "add":
                body_add = PlateCreateRequest(
                    plate=plate,
                    group=group,
                    plate_color=5,
                    owner=owner,
                    phone=phone,
                    place=place,
                )
                res = add_plate.sync_detailed(
                    camera_id=cam_id,
                    idempotency_key=idempotency_key,
                    body=body_add,
                    client=client,
                )
            elif op == "remove":
                res = remove_plate.sync_detailed(
                    camera_id=cam_id,
                    plate=plate,
                    group=group,
                    idempotency_key=idempotency_key,
                    client=client,
                )
            elif op == "change":
                body_change = PlateChangeRequest(
                    new_plate=new_plate,
                    group=group,
                    plate_color=5,
                    owner=owner,
                    phone=phone,
                    place=place,
                )
                res = change_plate.sync_detailed(
                    camera_id=cam_id,
                    plate=plate,
                    idempotency_key=idempotency_key,
                    body=body_change,
                    client=client,
                )
            else:
                return {
                    "ok": False,
                    "result": "error",
                    "message": f"неизвестная операция: {op}",
                    "plate": plate,
                    "new_plate": new_plate,
                    "camera_id": cam_id,
                }

            if res.status_code == 200:
                msg = getattr(res.parsed, "message", "ok") if res.parsed else "ok"
                return {
                    "ok": True,
                    "result": "ok",
                    "message": msg,
                    "plate": plate,
                    "new_plate": new_plate,
                    "camera_id": cam_id,
                }

            detail = ""
            if hasattr(res.parsed, "detail") and res.parsed.detail:
                detail = str(res.parsed.detail)
            return {
                "ok": False,
                "result": "error",
                "message": f"шлюз: {detail or f'HTTP {res.status_code}'}",
                "plate": plate,
                "new_plate": new_plate,
                "camera_id": cam_id,
            }
        except Exception as exc:  # noqa: BLE001
            return {
                "ok": False,
                "result": "error",
                "message": f"сбой клиента redline-gateway: {exc}",
                "plate": plate,
                "new_plate": new_plate,
                "camera_id": cam_id,
            }

    # Fallback на urllib
    headers = _make_headers(idempotency_key=idempotency_key)
    headers["Content-Type"] = "application/json"

    try:
        if op == "add":
            url = f"{base_url}/v1/cameras/{cam_id}/plates"
            payload = json.dumps({
                "plate": plate,
                "group": group,
                "plate_color": 5,
                "owner": owner,
                "phone": phone,
                "place": place,
            }).encode("utf-8")
            req = Request(url, data=payload, headers=headers, method="POST")
        elif op == "remove":
            url = f"{base_url}/v1/cameras/{cam_id}/plates/{plate}?group={group}"
            req = Request(url, headers=headers, method="DELETE")
        elif op == "change":
            url = f"{base_url}/v1/cameras/{cam_id}/plates/{plate}/change"
            payload = json.dumps({
                "new_plate": new_plate,
                "group": group,
                "plate_color": 5,
                "owner": owner,
                "phone": phone,
                "place": place,
            }).encode("utf-8")
            req = Request(url, data=payload, headers=headers, method="POST")
        else:
            return {
                "ok": False,
                "result": "error",
                "message": f"неизвестная операция: {op}",
                "plate": plate,
                "new_plate": new_plate,
                "camera_id": cam_id,
            }

        with build_opener().open(req, timeout=30.0) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            return {
                "ok": True,
                "result": "ok",
                "message": data.get("message", "ok"),
                "plate": plate,
                "new_plate": new_plate,
                "camera_id": cam_id,
            }
    except HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        try:
            pdata = json.loads(body)
            detail = pdata.get("detail", body)
        except Exception:  # noqa: BLE001
            detail = body
        return {
            "ok": False,
            "result": "error",
            "message": f"шлюз: {detail or f'HTTP {exc.code}'}",
            "plate": plate,
            "new_plate": new_plate,
            "camera_id": cam_id,
        }
    except (URLError, OSError, TimeoutError) as exc:
        return {
            "ok": False,
            "result": "error",
            "message": f"шлюз недоступен: {exc}",
            "plate": plate,
            "new_plate": new_plate,
            "camera_id": cam_id,
        }
