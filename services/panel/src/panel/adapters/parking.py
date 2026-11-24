"""parking.py — клиент сервиса parking для панели (api/parking.v1.yaml).

Вызовы с Bearer-авторизацией (PARKING_TOKEN_PANEL) и сквозным X-Request-ID (UUIDv7).
Ошибки возвращаются как ParkingAPIError с кодами стандарта §6.4.
"""

from __future__ import annotations

import uuid
from typing import Any

import httpx

from panel.jsonlog import get_current_request_id, log_event


class ParkingAPIError(Exception):
    """Ошибка вызова API парковок (RFC 9457)."""

    def __init__(self, status: int, code: str, title: str, detail: str = "") -> None:
        super().__init__(detail or title)
        self.status = status
        self.code = code
        self.title = title
        self.detail = detail or title


class ParkingAdapter:
    """Адаптер к сервису parking."""

    def __init__(self, base_url: str, token: str, timeout: float = 30.0, client: httpx.Client | None = None) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout
        self._client = client

    def _get_client(self) -> httpx.Client:
        if self._client is not None:
            return self._client
        headers = {
            "Authorization": f"Bearer {self.token}",
            "User-Agent": "panel/1.0",
        }
        return httpx.Client(base_url=self.base_url, headers=headers, timeout=self.timeout)

    def _headers(self, idempotency_key: str | None = None) -> dict[str, str]:
        hdrs: dict[str, str] = {}
        if rid := get_current_request_id():
            hdrs["X-Request-ID"] = rid
        if idempotency_key:
            hdrs["Idempotency-Key"] = idempotency_key
        return hdrs

    def _handle_response(self, resp: httpx.Response, op: str) -> Any:
        if resp.is_success:
            if resp.headers.get("content-type", "").startswith("application/json"):
                return resp.json()
            return resp.content
        # Разбор ошибки RFC 9457
        status = resp.status_code
        code = f"http_{status}"
        title = f"Ошибка сервиса parking при {op}"
        detail = ""
        try:
            data = resp.json()
            if isinstance(data, dict):
                code = str(data.get("code") or code)
                title = str(data.get("title") or title)
                detail = str(data.get("detail") or "")
        except Exception:
            detail = resp.text[:200]
        raise ParkingAPIError(status=status, code=code, title=title, detail=detail)

    def _request(
        self,
        method: str,
        path: str,
        op: str,
        params: dict[str, Any] | None = None,
        json_body: Any = None,
        idempotency_key: str | None = None,
        timeout: float | None = None,
        content: bytes | None = None,
        headers_extra: dict[str, str] | None = None,
    ) -> Any:
        client = self._get_client()
        headers = self._headers(idempotency_key)
        if headers_extra:
            headers.update(headers_extra)
        req_timeout = timeout if timeout is not None else self.timeout
        try:
            resp = client.request(
                method,
                path,
                params=params,
                json=json_body,
                content=content,
                headers=headers,
                timeout=req_timeout,
            )
        except httpx.HTTPError as exc:
            log_event("WARN", f"parking {op} недоступен: {exc}", subsystem="parking")
            raise ParkingAPIError(
                status=502,
                code="upstream_unavailable",
                title="Сервис парковок недоступен",
                detail=f"Не удалось соединиться с parking: {type(exc).__name__}",
            ) from None
        return self._handle_response(resp, op)

    # ---------- Камеры ----------
    def get_cameras(self) -> list[dict[str, Any]]:
        res = self._request("GET", "/v1/cameras", "get_cameras")
        return list(res.get("items", [])) if isinstance(res, dict) else []

    def check_cameras(self) -> list[dict[str, Any]]:
        res = self._request("POST", "/v1/cameras/checks", "check_cameras")
        return list(res.get("items", [])) if isinstance(res, dict) else []

    def get_plates(self, camera_id: str) -> dict[str, Any]:
        return dict(self._request("GET", f"/v1/cameras/{camera_id}/plates", "get_plates"))

    def get_plate_details(self, camera_id: str) -> dict[str, Any]:
        return dict(self._request("GET", f"/v1/cameras/{camera_id}/plate-details", "get_plate_details"))

    def refresh_plate_details(self, camera_id: str) -> dict[str, Any]:
        return dict(self._request("POST", f"/v1/cameras/{camera_id}/plate-details/refresh", "refresh_plate_details"))

    # ---------- Заявки и операции ----------
    def get_deals(self, limit: int = 300, status: str | None = None) -> list[dict[str, Any]]:
        params: dict[str, Any] = {"limit": limit}
        if status:
            params["status"] = status
        res = self._request("GET", "/v1/deals", "get_deals", params=params)
        return list(res.get("items", [])) if isinstance(res, dict) else []

    def get_operations(self, limit: int = 200) -> list[dict[str, Any]]:
        res = self._request("GET", "/v1/operations", "get_operations", params={"limit": limit})
        return list(res.get("items", [])) if isinstance(res, dict) else []

    def get_operations_stats(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/operations/stats", "get_operations_stats"))

    def get_log(self, limit: int = 200) -> list[dict[str, Any]]:
        res = self._request("GET", "/v1/log", "get_log", params={"limit": limit})
        return list(res.get("items", [])) if isinstance(res, dict) else []

    # ---------- Автодобавление (Autosync) ----------
    def get_autosync(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/autosync", "get_autosync"))

    def update_autosync(self, dry_run: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        """Меняет настройки автодобавления (режим/интервал) без запуска движка.

        parking меняет dry_run только через PATCH /v1/autosync; POST /v1/autosync/start
        тело не принимает и режим не трогает — иначе чекбокс «отскакивает».
        """
        body: dict[str, Any] = {}
        if dry_run is not None:
            body["dry_run"] = dry_run
        if interval is not None:
            body["interval"] = interval
        return dict(self._request("PATCH", "/v1/autosync", "update_autosync", json_body=body))

    def start_autosync(self, dry_run: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        # Сначала применяем настройки (режим/интервал), затем запускаем движок.
        if dry_run is not None or interval is not None:
            self.update_autosync(dry_run=dry_run, interval=interval)
        return dict(self._request("POST", "/v1/autosync/start", "start_autosync"))

    def stop_autosync(self) -> dict[str, Any]:
        return dict(self._request("POST", "/v1/autosync/stop", "stop_autosync"))

    def clear_halt(self) -> dict[str, Any]:
        return dict(self._request("POST", "/v1/autosync/clear-halt", "clear_halt"))

    def trigger_autosync(
        self, limit: int = 50, stage: str = "C1:NEW", idempotency_key: str | None = None
    ) -> dict[str, Any]:
        key = idempotency_key or f"panel:autosync:run:{uuid.uuid4().hex}"
        body = {"limit": limit, "stage": stage}
        return dict(self._request("POST", "/v1/autosync/runs", "trigger_autosync", json_body=body, idempotency_key=key))

    def read_all_deals(self) -> dict[str, Any]:
        """Читает все заявки воронки в историю (кнопка «Прочитать старые заявки»)."""
        return dict(self._request("POST", "/v1/autosync/reads", "read_all_deals"))

    # ---------- Обратная сверка (камера ↔ заявки) ----------
    def get_reconcile(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/reconcile", "get_reconcile"))

    def run_reconcile(
        self, days: int | None = None, camera_id: str | None = None, idempotency_key: str | None = None
    ) -> dict[str, Any]:
        """Запускает обратную сверку (только отчёт; камеры не меняются)."""
        key = idempotency_key or f"panel:reconcile:run:{uuid.uuid4().hex}"
        body: dict[str, Any] = {}
        if days is not None:
            body["days"] = days
        if camera_id:
            body["camera_id"] = camera_id
        return dict(self._request("POST", "/v1/reconcile", "run_reconcile", json_body=body, idempotency_key=key))

    def set_reconcile_days(self, days: int) -> dict[str, Any]:
        return dict(self._request("POST", "/v1/reconcile-set", "set_reconcile_days", json_body={"days": days}))

    # ---------- Ручные операции с номерами ----------
    def apply_plate_op(
        self,
        camera_id: str,
        op: str,
        plate: str,
        new_plate: str = "",
        place: str = "",
        owner: str = "",
        phone: str = "",
        idempotency_key: str | None = None,
    ) -> dict[str, Any]:
        key = idempotency_key or f"panel:plate-op:{camera_id}:{op}:{plate}:{uuid.uuid4().hex[:16]}"
        body = {
            "camera_id": camera_id,
            "op": op,
            "plate": plate,
            "new_plate": new_plate,
            "place": place,
            "owner": owner,
            "phone": phone,
        }
        return dict(
            self._request("POST", "/v1/plate-operations", "apply_plate_op", json_body=body, idempotency_key=key)
        )

    # ---------- Бэкапы ----------
    def get_backups(self) -> list[dict[str, Any]]:
        res = self._request("GET", "/v1/backups", "get_backups")
        return list(res.get("items", [])) if isinstance(res, dict) else []

    def get_backup_settings(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/backup-settings", "get_backup_settings"))

    def set_backup_settings(
        self,
        dir_: str | None = None,
        time_: str | None = None,
        enabled: bool | None = None,
        keep: int | None = None,
        templates: str | None = None,
    ) -> dict[str, Any]:
        body: dict[str, Any] = {}
        if dir_ is not None:
            body["dir"] = dir_
        if time_ is not None:
            body["time"] = time_
        if enabled is not None:
            body["enabled"] = enabled
        if keep is not None:
            body["keep"] = keep
        if templates is not None:
            body["templates"] = templates
        return dict(self._request("POST", "/v1/backup-settings", "set_backup_settings", json_body=body))

    def trigger_backup(self) -> dict[str, Any]:
        return dict(self._request("POST", "/v1/backups", "trigger_backup"))

    def upload_backup(self, filename: str, data: bytes) -> dict[str, Any]:
        """Загружает свой файл бэкапа в сервис parking (сырое тело JSON) для восстановления."""
        return dict(
            self._request(
                "POST",
                "/v1/backups/upload",
                "upload_backup",
                params={"filename": filename or "parking-backup-uploaded.json"},
                content=data,
                timeout=120.0,
                headers_extra={"Content-Type": "application/json"},
            )
        )

    def download_backup(self, file_name: str) -> bytes:
        data = self._request("GET", f"/v1/backups/{file_name}", "download_backup")
        return bytes(data) if isinstance(data, (bytes, bytearray)) else b""

    def restore_backup(
        self,
        file_name: str,
        camera_id: str | None = None,
        remove_extra: bool = False,
        dry_run: bool = True,
        idempotency_key: str | None = None,
    ) -> dict[str, Any]:
        key = idempotency_key or f"panel:backup:restore:{file_name}:{uuid.uuid4().hex[:16]}"
        body = {
            "camera_id": camera_id,
            "remove_extra": remove_extra,
            "dry_run": dry_run,
        }
        return dict(
            self._request(
                "POST", f"/v1/backups/{file_name}/restore", "restore_backup", json_body=body, idempotency_key=key
            )
        )

    def restore_backup_groups(
        self,
        file_name: str,
        camera_id: str | None = None,
        dry_run: bool = True,
        idempotency_key: str | None = None,
    ) -> dict[str, Any]:
        """Восстановление конфигурации доступа камеры (группы) из бэкапа."""
        key = idempotency_key or f"panel:backup:restore-groups:{file_name}:{uuid.uuid4().hex[:16]}"
        body = {"camera_id": camera_id, "remove_extra": False, "dry_run": dry_run}
        return dict(
            self._request(
                "POST",
                f"/v1/backups/{file_name}/restore-groups",
                "restore_backup_groups",
                json_body=body,
                idempotency_key=key,
            )
        )

    # ---------- Файлы импорта ----------
    def get_import_files(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/import-files", "get_import_files"))

    def download_import_file(self, file_name: str) -> bytes:
        data = self._request("GET", f"/v1/import-files/{file_name}", "download_import_file")
        return bytes(data) if isinstance(data, (bytes, bytearray)) else b""

    # ---------- Диагностика и статистика продаж ----------
    def get_diagnostics(self) -> dict[str, Any]:
        return dict(self._request("GET", "/v1/diagnostics", "get_diagnostics"))

    def get_sales_stats(self, months: int = 0, refresh: bool = False) -> dict[str, Any]:
        params = {"months": months, "refresh": refresh}
        return dict(self._request("GET", "/v1/sales/stats", "get_sales_stats", params=params, timeout=85.0))

    def probe(self) -> tuple[str, str]:
        """Проверка доступности parking и валидности токена при старте."""
        try:
            self.get_autosync()
            return "", ""
        except ParkingAPIError as exc:
            if exc.status == 401:
                return "error", "parking отклонил токен панели (401 unauthorized). Проверьте PANEL_PARKING_TOKEN"
            return "warn", f"parking ответил ошибкой: {exc}"
        except Exception as exc:
            return "warn", f"не удалось подключиться к parking ({self.base_url}): {exc}"
