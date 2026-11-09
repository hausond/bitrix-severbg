"""HTTP API панели: все эндпоинты публикуются под /api/v1/... (служебные — /, /healthz, /readyz, /metrics).

Маршруты разнесены по модулям областей; порядок подключения сохраняет порядок прежнего единого файла.
"""

from __future__ import annotations

from fastapi import APIRouter

from panel.api.routes import auth, intercom, parking, parking_backups, service, system, video

router = APIRouter()
for _module in (service, auth, system, video, parking, parking_backups, intercom):
    router.include_router(_module.router)

__all__ = ["router"]
