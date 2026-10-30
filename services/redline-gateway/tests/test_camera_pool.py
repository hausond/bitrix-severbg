"""Тесты аутентификации Digest, сессий в памяти и защиты от бана IP."""

from collections.abc import Iterator

import pytest

from redline_gateway.adapters.camera_pool import (
    CameraCooldownError,
    CameraPool,
)
from redline_gateway.config import CameraConfig, Settings
from tests.fake_camera import FakeCameraServer


@pytest.fixture
def fake_cam() -> Iterator[FakeCameraServer]:
    server = FakeCameraServer()
    try:
        yield server
    finally:
        server.shutdown_server()


def test_digest_auth_and_session_cache(fake_cam: FakeCameraServer) -> None:
    cam_cfg = CameraConfig(
        id="test-cam-1",
        name="Тестовая камера 1",
        park="1",
        addr="Тестовый адрес",
        host="127.0.0.1",
        port=fake_cam.server_port,
        group=1,
    )
    settings = Settings(
        camera_user="admin",
        camera_password="example-camera-password",
        request_timeout=2.0,
    )
    pool = CameraPool(settings, [cam_cfg])

    # 1. Первый вызов — выполняется логин через Digest, сохраняется X-csrftoken и cookie
    res = pool.execute(
        "test-cam-1",
        "PlateGroup/Get",
        lambda cli: cli.plate_groups(),
    )
    assert res.status == 200
    status = pool.get_camera_status("test-cam-1")
    assert status["has_session"] is True
    assert status["failed_login_attempts"] == 0

    # Проверяем, что в запросах fake_cam были challenge и повторный вход с Digest
    req_paths = [r["path"] for r in fake_cam.requests]
    assert "/API/Web/Login" in req_paths
    assert "/API/AI/PlateGroup/Get" in req_paths

    # 2. Второй вызов — переиспользует сохраненный токен сессии без повторного логина
    initial_req_count = len(fake_cam.requests)
    res2 = pool.execute(
        "test-cam-1",
        "PlateGroup/Get",
        lambda cli: cli.plate_groups(),
    )
    assert res2.status == 200
    # Число обращений увеличилось только на 1 (сам PlateGroup/Get, без повторного Web/Login)
    assert len(fake_cam.requests) == initial_req_count + 1


def test_camera_cooldown_after_login_failure(fake_cam: FakeCameraServer) -> None:
    cam_cfg = CameraConfig(
        id="test-cam-fail",
        name="Тестовая камера с ошибкой логина",
        park="1",
        addr="Тестовый адрес",
        host="127.0.0.1",
        port=fake_cam.server_port,
        group=1,
    )
    settings = Settings(
        camera_user="admin",
        camera_password="wrong-example-password",
        request_timeout=2.0,
    )
    pool = CameraPool(settings, [cam_cfg])

    # Включаем ошибку логина на камере
    fake_cam.fail_login = True

    # Попытка входа вызывает CameraCooldownError и активирует кулдаун
    with pytest.raises(CameraCooldownError) as exc:
        pool.execute(
            "test-cam-fail",
            "PlateGroup/Get",
            lambda cli: cli.plate_groups(),
        )

    assert exc.value.remaining_seconds > 0
    status = pool.get_camera_status("test-cam-fail")
    assert status["in_cooldown"] is True
    assert status["failed_login_attempts"] == 1

    # Повторный вызов во время кулдауна немедленно отклоняется без обращения к камере
    req_count = len(fake_cam.requests)
    with pytest.raises(CameraCooldownError):
        pool.execute(
            "test-cam-fail",
            "PlateGroup/Get",
            lambda cli: cli.plate_groups(),
        )
    # К камере новых запросов не ушло
    assert len(fake_cam.requests) == req_count
