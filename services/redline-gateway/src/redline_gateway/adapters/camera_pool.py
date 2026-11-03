"""Пул сессий и сериализация обращений к камерам Redline."""

from __future__ import annotations

import logging
import socket
import threading
import time
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any, TypeVar

from redline_gateway.adapters.redline_client import HttpResult, RedlineClient
from redline_gateway.config import CameraConfig, Settings
from redline_gateway.metrics import (
    CAMERA_REQUEST_DURATION_SECONDS,
    CAMERA_REQUESTS_TOTAL,
    COOLDOWNS_TOTAL,
    LOGINS_TOTAL,
)

logger = logging.getLogger(__name__)

T = TypeVar("T")


class CameraCooldownError(Exception):
    """Камера находится в защитном кулдауне во избежание блокировки IP."""

    def __init__(self, camera_id: str, remaining_seconds: float) -> None:
        self.camera_id = camera_id
        self.remaining_seconds = remaining_seconds
        msg = (
            f"Камера {camera_id} в защитном кулдауне ({remaining_seconds:.1f} с) "
            "во избежание бана IP"
        )
        super().__init__(msg)


class CameraUpstreamError(Exception):
    """Ошибка взаимодействия с камерой."""

    def __init__(self, camera_id: str, message: str, status: int | None = None) -> None:
        self.camera_id = camera_id
        self.status = status
        super().__init__(message)


@dataclass
class CameraSessionState:
    token: str | None = None
    session_cookie: str | None = None
    authenticated_at: float | None = None
    failed_attempts: int = 0
    cooldown_until: float = 0.0


def _ping_tcp(host: str, port: int = 80, timeout: float = 1.0) -> tuple[bool, float | None]:
    """Проверка доступности TCP-портом."""
    t0 = time.perf_counter()
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True, round((time.perf_counter() - t0) * 1000, 1)
    except OSError:
        return False, None


class CameraPool:
    """Централизованный менеджер подключений к камерам."""

    def __init__(self, settings: Settings, cameras: list[CameraConfig]) -> None:
        self.settings = settings
        self._cameras = {cam.id: cam for cam in cameras}
        self._locks: dict[str, threading.RLock] = {cam.id: threading.RLock() for cam in cameras}
        self._states: dict[str, CameraSessionState] = {
            cam.id: CameraSessionState() for cam in cameras
        }
        self._global_lock = threading.RLock()

    def get_camera_config(self, camera_id: str) -> CameraConfig | None:
        return self._cameras.get(camera_id)

    def list_cameras_config(self) -> list[CameraConfig]:
        return list(self._cameras.values())

    def _get_lock(self, camera_id: str) -> threading.RLock:
        with self._global_lock:
            if camera_id not in self._locks:
                self._locks[camera_id] = threading.RLock()
            return self._locks[camera_id]

    def _get_state(self, camera_id: str) -> CameraSessionState:
        with self._global_lock:
            if camera_id not in self._states:
                self._states[camera_id] = CameraSessionState()
            return self._states[camera_id]

    def get_camera_status(self, camera_id: str) -> dict[str, Any]:
        """Возвращает текущую телеметрию состояния камеры с проверкой TCP и Login/Range."""
        cam = self._cameras.get(camera_id)
        if not cam:
            return {}
        state = self._get_state(camera_id)
        now = time.time()
        in_cool = now < state.cooldown_until
        rem = max(0.0, round(state.cooldown_until - now, 1)) if in_cool else 0.0

        tcp_ok, tcp_ms = _ping_tcp(cam.host, cam.port, timeout=1.0)
        http_ok = False
        site_version = ""
        err = ""

        if tcp_ok:
            t0 = time.perf_counter()
            try:
                # Login/Range без аутентификации (без входа)
                client = RedlineClient(
                    host=cam.host,
                    port=cam.port,
                    timeout=3.0,
                    userhash_mode="off",
                )
                res = client.post("Login/Range", {})
                duration = time.perf_counter() - t0
                CAMERA_REQUEST_DURATION_SECONDS.labels(
                    camera_id=camera_id, operation="range"
                ).observe(duration)
                if res.status == 200:
                    http_ok = True
                    data = res.json()
                    if isinstance(data, dict):
                        site_version = str(data.get("data", {}).get("site_version", "") or "")
                    CAMERA_REQUESTS_TOTAL.labels(
                        camera_id=camera_id, operation="range", result="success"
                    ).inc()
                else:
                    err = f"HTTP {res.status}"
                    CAMERA_REQUESTS_TOTAL.labels(
                        camera_id=camera_id, operation="range", result="error"
                    ).inc()
            except Exception as exc:
                duration = time.perf_counter() - t0
                CAMERA_REQUEST_DURATION_SECONDS.labels(
                    camera_id=camera_id, operation="range"
                ).observe(duration)
                CAMERA_REQUESTS_TOTAL.labels(
                    camera_id=camera_id, operation="range", result="error"
                ).inc()
                err = str(exc)
        else:
            err = "нет связи по TCP"
            CAMERA_REQUESTS_TOTAL.labels(
                camera_id=camera_id, operation="range", result="error"
            ).inc()

        is_online = tcp_ok and http_ok
        return {
            "id": cam.id,
            "name": cam.name,
            "park": cam.park,
            "addr": cam.addr,
            "group": cam.group,
            "is_online": is_online,
            "has_session": bool(state.token),
            "in_cooldown": in_cool,
            "cooldown_remaining_seconds": rem,
            "failed_login_attempts": state.failed_attempts,
            "last_authenticated_at": (
                time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(state.authenticated_at))
                if state.authenticated_at
                else None
            ),
            "tcp_ok": tcp_ok,
            "tcp_ms": tcp_ms,
            "http_ok": http_ok,
            "site_version": site_version,
            "error": err,
        }

    def _resolve_credentials(self, cam: CameraConfig) -> tuple[str, str]:
        import os

        user = (
            os.environ.get(cam.user_env, "")
            or self.settings.camera_user
            or os.environ.get("CAMERA_USER", "")
            or "admin"
        ).strip()
        pwd = (
            os.environ.get(cam.pass_env, "")
            or self.settings.camera_password
            or os.environ.get("CAMERA_PASSWORD", "")
        ).strip()
        return user, pwd

    def execute(
        self,
        camera_id: str,
        operation: str,
        func: Callable[[RedlineClient], HttpResult],
        timeout: float | None = None,
    ) -> HttpResult:
        """Выполняет операцию с камерой под защитой персонального мьютекса и проверки кулдауна."""
        cam = self.get_camera_config(camera_id)
        if not cam:
            raise ValueError(f"Камера '{camera_id}' не найдена в конфигурации")

        state = self._get_state(camera_id)
        lock = self._get_lock(camera_id)
        t_req = timeout or self.settings.request_timeout

        now = time.time()
        if now < state.cooldown_until:
            rem = max(0.0, state.cooldown_until - now)
            raise CameraCooldownError(camera_id, rem)

        t0 = time.perf_counter()
        with lock:
            # Повторная проверка кулдауна после захвата мьютекса
            now = time.time()
            if now < state.cooldown_until:
                rem = max(0.0, state.cooldown_until - now)
                raise CameraCooldownError(camera_id, rem)

            user, password = self._resolve_credentials(cam)
            client = RedlineClient(
                host=cam.host,
                port=cam.port,
                timeout=t_req,
                userhash_mode="off",
                token=state.token,
                session_cookie=state.session_cookie,
            )

            # Проверяем или восстанавливаем сессию, если токена нет
            if not state.token and user:
                self._do_login(camera_id, client, user, password, state)

            # Выполняем основное действие
            try:
                res = func(client)
            except Exception as exc:
                duration = time.perf_counter() - t0
                CAMERA_REQUEST_DURATION_SECONDS.labels(
                    camera_id=camera_id, operation=operation
                ).observe(duration)
                CAMERA_REQUESTS_TOTAL.labels(
                    camera_id=camera_id, operation=operation, result="error"
                ).inc()
                raise CameraUpstreamError(camera_id, f"Сбой вызова камеры: {exc}") from exc

            # Если сессия протухла (no_login, 400 или 401) — пробуем перелогиниться РОВНО 1 раз
            needs_relogin = False
            if res.status in (400, 401):
                needs_relogin = True
            elif res.status == 200:
                data = res.json()
                if isinstance(data, dict):
                    err_code = str(data.get("error_code", "")).lower()
                    if "no_login" in err_code:
                        needs_relogin = True

            if needs_relogin and user:
                logger.info(
                    "Сессия камеры истекла, повторный вход (не более 1 раза)",
                    extra={"camera_id": camera_id, "operation": operation},
                )
                state.token = None
                state.session_cookie = None
                self._do_login(camera_id, client, user, password, state)
                # Повторяем действие с новой сессией
                res = func(client)

            if res.status is None:
                duration = time.perf_counter() - t0
                CAMERA_REQUEST_DURATION_SECONDS.labels(
                    camera_id=camera_id, operation=operation
                ).observe(duration)
                CAMERA_REQUESTS_TOTAL.labels(
                    camera_id=camera_id, operation=operation, result="error"
                ).inc()
                err_text = res.body.decode("utf-8", errors="replace")[:120]
                raise CameraUpstreamError(
                    camera_id, f"Камера не ответила (таймаут/обрыв): {err_text}"
                )

            duration = time.perf_counter() - t0
            CAMERA_REQUEST_DURATION_SECONDS.labels(
                camera_id=camera_id, operation=operation
            ).observe(duration)

            res_label = "success" if res.status == 200 else "error"
            CAMERA_REQUESTS_TOTAL.labels(
                camera_id=camera_id, operation=operation, result=res_label
            ).inc()

            # Обновляем состояние сессии при успехе
            if res.status == 200:
                state.failed_attempts = 0
                state.token = client.token
                state.session_cookie = client.session_cookie

            return res

    def _do_login(
        self,
        camera_id: str,
        client: RedlineClient,
        user: str,
        password: str,
        state: CameraSessionState,
    ) -> None:
        """Выполняет вход в камеру с учетом аппаратного бана."""
        login_res = client.login(user, password)
        if login_res.status == 200 and client.token:
            LOGINS_TOTAL.labels(camera_id=camera_id, result="success").inc()
            state.failed_attempts = 0
            state.cooldown_until = 0.0
            state.token = client.token
            state.session_cookie = client.session_cookie
            state.authenticated_at = time.time()
            logger.info("Успешная аутентификация на камере", extra={"camera_id": camera_id})
            return

        # Неудача входа
        LOGINS_TOTAL.labels(camera_id=camera_id, result="failure").inc()
        state.failed_attempts += 1
        data = login_res.json() if login_res.body else {}
        block_time = 180.0
        if isinstance(data, dict):
            block_time = float(data.get("block_remain_time", 180.0) or 180.0)

        # Активируем защитный кулдаун
        state.cooldown_until = time.time() + block_time
        COOLDOWNS_TOTAL.labels(camera_id=camera_id).inc()
        logger.warning(
            "Неудачный вход на камеру, активирован защитный кулдаун",
            extra={"camera_id": camera_id, "duration_ms": block_time * 1000},
        )
        raise CameraCooldownError(camera_id, block_time)
