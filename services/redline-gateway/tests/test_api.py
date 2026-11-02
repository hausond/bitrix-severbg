"""Сквозные тесты REST API шлюза redline-gateway."""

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
def client(
    fake_cam: FakeCameraServer, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> Iterator[TestClient]:
    role_file = tmp_path / "deploy-role"
    role_file.write_text("reference\n", encoding="utf-8")
    monkeypatch.setenv("DEPLOY_ROLE_FILE", str(role_file))

    db_file = tmp_path / "test_api.db"
    settings = Settings(
        db_path=db_file,
        write_mode="all",
        request_timeout=2.0,
    )
    cam = CameraConfig(
        id="cam-1",
        name="Камера 1",
        park="51",
        addr="г. Нефтеюганск, мкр. 17",
        host="127.0.0.1",
        port=fake_cam.server_port,
        group=1,
    )
    app = create_app(settings)
    app.state.caller_tokens = {"PARKING": "example-parking-token"}
    app.state.idempotency_store = IdempotencyStore(db_file)
    app.state.camera_pool = CameraPool(settings, [cam])
    with TestClient(app) as test_client:
        yield test_client


def test_service_endpoints(client: TestClient) -> None:
    # /healthz без авторизации
    r = client.get("/healthz")
    assert r.status_code == 200
    assert r.json()["status"] == "pass"
    assert "X-Request-ID" in r.headers

    # /readyz без авторизации
    r = client.get("/readyz")
    assert r.status_code == 200
    assert r.json()["status"] == "pass"

    # /metrics без авторизации
    r = client.get("/metrics")
    assert r.status_code == 200
    assert "redline_gw_camera_requests_total" in r.text


def test_cameras_list_and_get(client: TestClient) -> None:
    headers = {"Authorization": "Bearer example-parking-token"}

    # 401 без токена
    assert client.get("/v1/cameras").status_code == 401

    r = client.get("/v1/cameras", headers=headers)
    assert r.status_code == 200
    data = r.json()
    assert data["total"] == 1
    assert data["items"][0]["id"] == "cam-1"

    r2 = client.get("/v1/cameras/cam-1", headers=headers)
    assert r2.status_code == 200
    assert r2.json()["id"] == "cam-1"

    # 404 для несуществующей камеры
    r3 = client.get("/v1/cameras/cam-unknown", headers=headers)
    assert r3.status_code == 404
    assert r3.json()["code"] == "camera_not_found"


def test_plates_read_and_details(client: TestClient, fake_cam: FakeCameraServer) -> None:
    headers = {"Authorization": "Bearer example-parking-token"}
    fake_cam.plates["A000AA00"] = {
        "Id": "A000AA00",
        "GrpId": 1,
        "PlateColor": 5,
        "Owner": "12 Иванов И.И.",
        "Phone": "+7 900 000-00-00",
    }

    # Чтение полного списка
    r = client.get("/v1/cameras/cam-1/plates", headers=headers)
    assert r.status_code == 200
    data = r.json()
    assert data["items"] == ["A000AA00"]
    assert data["total"] == 1

    # Чтение деталей
    r_det = client.post(
        "/v1/cameras/cam-1/plates/details",
        json={"plate_ids": ["A000AA00"]},
        headers=headers,
    )
    assert r_det.status_code == 200
    details = r_det.json()
    assert details["total"] == 1
    assert details["items"][0]["plate"] == "A000AA00"
    assert details["items"][0]["owner"] == "12 Иванов И.И."


def test_plate_add_existing_code_minus_two(client: TestClient, fake_cam: FakeCameraServer) -> None:
    headers = {
        "Authorization": "Bearer example-parking-token",
        "Idempotency-Key": "test:add:existing:1",
    }
    # Номер уже добавлен на камеру
    fake_cam.plates["A000AA00"] = {
        "Id": "A000AA00",
        "GrpId": 1,
        "PlateColor": 0,
        "Owner": "",
    }

    # Повторный add существующего номера (камера вернет Result: [-2]) — успех и обновление
    r = client.post(
        "/v1/cameras/cam-1/plates",
        json={"plate": "A000AA00", "owner": "Новый Владелец", "place": "15"},
        headers=headers,
    )
    assert r.status_code == 200
    data = r.json()
    assert data["result"] == "ok"
    assert "уже есть" in data["message"]


def test_plate_add_error_code_minus_ten(client: TestClient, fake_cam: FakeCameraServer) -> None:
    headers = {
        "Authorization": "Bearer example-parking-token",
        "Idempotency-Key": "test:add:err10:1",
    }
    fake_cam.return_code_for_add = -10  # Ошибка параметров на камере

    r = client.post(
        "/v1/cameras/cam-1/plates",
        json={"plate": "B000BB00"},
        headers=headers,
    )
    assert r.status_code == 502
    assert r.json()["code"] == "upstream_unavailable"


def test_plate_remove_and_change(client: TestClient, fake_cam: FakeCameraServer) -> None:
    fake_cam.plates["A000AA00"] = {"Id": "A000AA00", "GrpId": 1}

    # Удаление
    r_del = client.delete(
        "/v1/cameras/cam-1/plates/A000AA00",
        headers={"Authorization": "Bearer example-parking-token", "Idempotency-Key": "test:del:1"},
    )
    assert r_del.status_code == 200
    assert r_del.json()["operation"] == "remove"
    assert "A000AA00" not in fake_cam.plates

    # Замена номера
    fake_cam.plates["B000BB00"] = {"Id": "B000BB00", "GrpId": 1}
    r_chg = client.post(
        "/v1/cameras/cam-1/plates/B000BB00/change",
        json={"new_plate": "C000CC00", "owner": "Петров"},
        headers={"Authorization": "Bearer example-parking-token", "Idempotency-Key": "test:chg:1"},
    )
    assert r_chg.status_code == 200
    data = r_chg.json()
    assert data["operation"] == "change"
    assert data["plate"] == "B000BB00"
    assert data["new_plate"] == "C000CC00"
    assert "B000BB00" not in fake_cam.plates
    assert "C000CC00" in fake_cam.plates
