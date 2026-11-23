"""
test_api.py — тесты API панели (FastAPI endpoints).
"""

from __future__ import annotations

from pathlib import Path

import httpx
import pytest
from fastapi.testclient import TestClient

from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiConfig, VideoApiSource
from panel.auth import AuthManager
from panel.config import Settings
from panel.intercom_service import IntercomService
from panel.main import create_app
from panel.store.store import Store


@pytest.fixture
def app_client(tmp_path: Path) -> tuple[TestClient, Store, AuthManager]:
    db_file = tmp_path / "panel_test.db"
    store = Store(db_file)
    auth = AuthManager(store)
    auth.admin_login = "testadmin"
    auth.admin_pwd = "example-password"
    auth.bearer_token = "example-bearer-token"

    settings = Settings(
        PANEL_ADMIN_LOGIN="testadmin",
        PANEL_ADMIN_PASSWORD="example-password",
        PANEL_BEARER_TOKEN="example-bearer-token",
        DATA_DIR=tmp_path,
        DB_PATH=db_file,
    )

    # Mock parking adapter
    def parking_handler(request: httpx.Request) -> httpx.Response:
        path = request.url.path
        if path == "/v1/cameras":
            return httpx.Response(200, json={"items": [{"id": "cam1", "name": "Шлагбаум 1"}]})
        if path == "/v1/deals":
            return httpx.Response(200, json={"items": [{"deal_id": 101, "title": "Заявка 101"}]})
        if path == "/v1/reconcile":
            if request.method == "GET":
                return httpx.Response(200, json={"days": 30, "last": None})
            return httpx.Response(200, json={"days": 30, "total": 2, "items": [{"kind": "missing"}]})
        if path == "/v1/reconcile-set":
            return httpx.Response(200, json={"days": 14, "last": None})
        return httpx.Response(404, json={"detail": "not found"})

    parking_transport = httpx.MockTransport(parking_handler)
    parking_http = httpx.Client(transport=parking_transport, base_url="http://test-parking:8081")
    parking = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=parking_http)

    # Mock video adapter
    def video_handler(request: httpx.Request) -> httpx.Response:
        path = request.url.path
        if path == "/v1/status":
            return httpx.Response(
                200,
                json={
                    "version": "1.0.0",
                    "mode": "shadow",
                    "state": "idle",
                    "last_cycle": {"started_at": "2026-11-02T12:00:00Z"},
                    "requests_by_status": {"done": 10},
                    "requests_by_verdict": {"PASS": 8},
                    "dependencies": [{"name": "bitrix-gateway", "ok": True}],
                    "uptime_seconds": 3600,
                },
            )
        if path == "/v1/cycles":
            return httpx.Response(
                202,
                json={
                    "queued_at": "2026-11-02T12:00:00Z",
                },
            )
        return httpx.Response(404, json={"detail": "not found"})

    video_transport = httpx.MockTransport(video_handler)
    from video_access import AuthenticatedClient

    video_mock_client = AuthenticatedClient(base_url="http://test-video:8082", token="example-token")
    video_mock_client._client = httpx.Client(transport=video_transport, base_url="http://test-video:8082")
    video_cfg = VideoApiConfig(url="http://test-video:8082", token="example-token", timeout=10.0)
    video = VideoApiSource(video_cfg, http_client=video_mock_client)

    intercom = IntercomService(store, logs_dir=tmp_path / "intercom-logs")

    app = create_app(
        settings=settings,
        store=store,
        auth=auth,
        parking=parking,
        video=video,
        intercom=intercom,
    )
    client = TestClient(app)
    return client, store, auth


def test_healthz(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    resp = client.get("/healthz")
    assert resp.status_code == 200
    assert resp.json()["status"] == "ok"


def test_readyz(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    resp = client.get("/readyz")
    assert resp.status_code == 200
    assert resp.json()["status"] == "ready"


def test_metrics(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    resp = client.get("/metrics")
    assert resp.status_code == 200
    assert "panel_database_accessible 1" in resp.text


def test_auth_login_and_me(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client

    # Anonymous /api/v1/auth/me -> 200 with authenticated=False
    resp = client.get("/api/v1/auth/me")
    assert resp.status_code == 200
    assert resp.json()["authenticated"] is False

    # Login with valid credentials
    resp = client.post("/api/v1/auth/login", json={"login": "testadmin", "password": "example-password"})
    assert resp.status_code == 200
    data = resp.json()
    assert data["user"] == "testadmin"
    assert data["role"] == "admin"
    assert "session_id" in client.cookies or "panel_session" in client.cookies

    # Now /api/v1/auth/me should succeed
    resp_me = client.get("/api/v1/auth/me")
    assert resp_me.status_code == 200
    assert resp_me.json()["authenticated"] is True
    assert resp_me.json()["user"] == "testadmin"

    # Logout
    resp_logout = client.post("/api/v1/auth/logout")
    assert resp_logout.status_code == 200

    # /api/v1/auth/me is authenticated=False again
    resp_me2 = client.get("/api/v1/auth/me")
    assert resp_me2.status_code == 200
    assert resp_me2.json()["authenticated"] is False


def test_bearer_auth(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    resp = client.get("/api/v1/auth/me", headers={"Authorization": "Bearer example-bearer-token"})
    assert resp.status_code == 200
    assert resp.json()["role"] == "admin"


def test_parking_proxy_endpoints(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    # Authenticate as admin
    client.post("/api/v1/auth/login", json={"login": "testadmin", "password": "example-password"})

    # Cameras
    resp = client.get("/api/v1/parking/cameras")
    assert resp.status_code == 200
    cameras = resp.json()
    assert len(cameras) == 1
    assert cameras[0]["id"] == "cam1"

    # Deals
    resp_deals = client.get("/api/v1/parking/deals")
    assert resp_deals.status_code == 200
    deals = resp_deals.json()
    assert len(deals) == 1
    assert deals[0]["deal_id"] == 101


def test_parking_reconcile_proxy(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    client.post("/api/v1/auth/login", json={"login": "testadmin", "password": "example-password"})

    # Состояние сверки (чтение).
    resp = client.get("/api/v1/parking/reconcile")
    assert resp.status_code == 200
    assert resp.json()["days"] == 30

    # Запуск сверки (админ): параметры уходят в parking, ответ возвращается панелью.
    run = client.post("/api/v1/parking/reconcile?days=30")
    assert run.status_code == 200
    assert run.json()["total"] == 2
    # Смена окна.
    setd = client.post("/api/v1/parking/reconcile-set?days=14")
    assert setd.status_code == 200
    assert setd.json()["days"] == 14


def test_video_endpoints(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    client.post("/api/v1/auth/login", json={"login": "testadmin", "password": "example-password"})

    # Status
    resp = client.get("/api/v1/video/status")
    assert resp.status_code == 200
    assert resp.json()["stats"]["total"] == 10

    # Trigger cycle
    resp_trigger = client.post("/api/v1/video/sync/trigger")
    assert resp_trigger.status_code == 200
    assert resp_trigger.json()["ok"] is True


def test_intercom_status(app_client: tuple[TestClient, Store, AuthManager]) -> None:
    client, _, _ = app_client
    client.post("/api/v1/auth/login", json={"login": "testadmin", "password": "example-password"})

    resp = client.get("/api/v1/intercom/status")
    assert resp.status_code == 200
    assert isinstance(resp.json(), list)
