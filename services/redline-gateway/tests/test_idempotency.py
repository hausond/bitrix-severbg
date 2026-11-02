"""Тесты идемпотентности и обработки неоднозначных исходов (§6.5 стандарта)."""

from collections.abc import Iterator
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from redline_gateway.adapters.camera_pool import CameraPool
from redline_gateway.config import CameraConfig, Settings
from redline_gateway.main import create_app
from redline_gateway.store.idempotency import IdempotencyStore
from tests.fake_camera import FakeCameraServer


@pytest.fixture
def fake_cam() -> Iterator[FakeCameraServer]:
    server = FakeCameraServer()
    try:
        yield server
    finally:
        server.shutdown_server()


@pytest.fixture
def test_client(
    fake_cam: FakeCameraServer, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> Iterator[TestClient]:
    role_file = tmp_path / "deploy-role"
    role_file.write_text("reference\n", encoding="utf-8")
    monkeypatch.setenv("DEPLOY_ROLE_FILE", str(role_file))

    db_file = tmp_path / "test_idempotency.db"
    settings = Settings(
        db_path=db_file,
        write_mode="all",
        request_timeout=2.0,
    )
    cam = CameraConfig(
        id="cam-idempotent",
        name="Идемпотентная камера",
        park="1",
        addr="Адрес 1",
        host="127.0.0.1",
        port=fake_cam.server_port,
        group=1,
    )
    app = create_app(settings)
    app.state.caller_tokens = {"TEST": "example-test-token"}
    app.state.idempotency_store = IdempotencyStore(db_file)
    app.state.camera_pool = CameraPool(settings, [cam])
    with TestClient(app) as client:
        yield client


def test_idempotent_replay(test_client: TestClient) -> None:
    headers = {
        "Authorization": "Bearer example-test-token",
        "Idempotency-Key": "test:key:add:1",
    }
    payload = {"plate": "A000AA00", "group": 1, "owner": "Тест"}

    # 1. Первый запрос — добавление номера
    r1 = test_client.post("/v1/cameras/cam-idempotent/plates", json=payload, headers=headers)
    assert r1.status_code == 200
    assert r1.json()["operation"] == "add"
    assert "Idempotency-Replay" not in r1.headers

    # 2. Повторный запрос с тем же Idempotency-Key возвращает кэшированный ответ
    r2 = test_client.post("/v1/cameras/cam-idempotent/plates", json=payload, headers=headers)
    assert r2.status_code == 200
    assert r2.json() == r1.json()
    assert r2.headers.get("Idempotency-Replay") == "true"


def test_outcome_unknown_on_socket_timeout(
    test_client: TestClient, fake_cam: FakeCameraServer
) -> None:
    headers = {
        "Authorization": "Bearer example-test-token",
        "Idempotency-Key": "test:key:timeout:1",
    }
    payload = {"plate": "B000BB00", "group": 1}

    # Эмулируем обрыв сокета/таймаут именно при вызове Plates/Add (после логина)
    fake_cam.simulate_timeout_on_add = True

    r = test_client.post("/v1/cameras/cam-idempotent/plates", json=payload, headers=headers)
    # Возвращается 504 outcome_unknown
    assert r.status_code == 504
    data = r.json()
    assert data["code"] == "outcome_unknown"
    assert data["type"] == "about:blank"
