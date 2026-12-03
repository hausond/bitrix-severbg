"""test_bot.py — раздел «Bot»: роли, проксирование в max-gateway, заголовки, аудит, ошибки."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient

from panel.adapters.bot import BotAdapter
from panel.adapters.parking import ParkingAdapter
from panel.adapters.video_source import VideoApiConfig, VideoApiSource
from panel.auth import AuthManager
from panel.config import Settings
from panel.intercom_service import IntercomService
from panel.main import create_app
from panel.store.store import Store

BOT_TOKEN = "example-max-gateway-token"


class Upstream:
    """Поддельный max-gateway: запоминает запросы и отвечает по таблице."""

    def __init__(self) -> None:
        self.requests: list[httpx.Request] = []
        self.responses: dict[tuple[str, str], httpx.Response] = {}

    def handler(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        key = (request.method, request.url.path)
        if key in self.responses:
            return self.responses[key]
        return httpx.Response(200, json={"ok": True, "path": request.url.path})


@pytest.fixture
def env(tmp_path: Path) -> tuple[TestClient, Store, Upstream, AuthManager]:
    store = Store(tmp_path / "panel.db")
    auth = AuthManager(store)
    auth.admin_login, auth.admin_pwd = "testadmin", "example-password"
    auth.operator_login, auth.operator_pwd = "testoperator", "example-operator-password"
    settings = Settings(PANEL_ADMIN_LOGIN="testadmin", DATA_DIR=tmp_path, DB_PATH=tmp_path / "panel.db")

    upstream = Upstream()
    client = httpx.Client(transport=httpx.MockTransport(upstream.handler), base_url="http://max-gateway:8085")
    bot = BotAdapter("http://max-gateway:8085", BOT_TOKEN, client=client)

    parking = ParkingAdapter(
        base_url="http://p:8081",
        token="example-token",
        client=httpx.Client(
            transport=httpx.MockTransport(lambda r: httpx.Response(200, json={})), base_url="http://p:8081"
        ),
    )
    from video_access import AuthenticatedClient

    vclient = AuthenticatedClient(base_url="http://v:8082", token="example-token")
    video = VideoApiSource(VideoApiConfig(url="http://v:8082", token="example-token", timeout=5.0), http_client=vclient)
    intercom = IntercomService(store, logs_dir=tmp_path / "logs")
    app = create_app(settings, store, auth, parking, video, intercom, bot=bot)
    return TestClient(app), store, upstream, auth


def login(client: TestClient, user: str, password: str) -> None:
    resp = client.post("/api/v1/auth/login", json={"login": user, "password": password})
    assert resp.status_code == 200, resp.text


def problem(status: int, code: str, detail: str) -> httpx.Response:
    return httpx.Response(
        status,
        json={"type": "about:blank", "title": "t", "status": status, "code": code, "detail": detail},
        headers={"Content-Type": "application/problem+json"},
    )


# --- роли --------------------------------------------------------------------------------------
def test_requires_login(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    for method, path in [
        ("get", "/status"),
        ("get", "/stats"),
        ("get", "/domophones"),
        ("get", "/alerts"),
        ("put", "/alerts"),
        ("post", "/check"),
        ("post", "/test"),
    ]:
        resp = getattr(client, method)("/api/v1/bot" + path)
        assert resp.status_code == 401, path
    assert upstream.requests == []


def test_operator_forbidden_for_admin_actions(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    body = {"enabled": True, "down_after_seconds": 1200, "confirm_ok": 2}
    assert client.put("/api/v1/bot/alerts", json=body).status_code == 403
    assert client.post("/api/v1/bot/test").status_code == 403
    assert upstream.requests == []


def test_operator_allowed_for_read_paths(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    for path in ("/status", "/stats", "/domophones", "/cameras", "/registry", "/alerts"):
        assert client.get("/api/v1/bot" + path).status_code == 200, path


# --- состояние ---------------------------------------------------------------------------------
def test_status_available(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/info")] = httpx.Response(200, json={"service": "max-gateway", "version": "1.0.0"})
    upstream.responses[("GET", "/readyz")] = httpx.Response(200, json={"status": "ok", "checks": []})
    resp = client.get("/api/v1/bot/status")
    assert resp.status_code == 200
    data = resp.json()
    assert data["configured"] is True and data["available"] is True and data["error"] is None
    assert data["info"] == {"service": "max-gateway", "version": "1.0.0"}
    assert data["ready"] == {"status": "ok", "checks": []}


def test_status_upstream_error(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/info")] = problem(500, "internal", "сломалось")
    resp = client.get("/api/v1/bot/status")
    assert resp.status_code == 200
    data = resp.json()
    assert data["configured"] is True and data["available"] is False
    assert data["info"] is None and data["error"]


def test_status_not_configured(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    app: Any = client.app
    app.state.bot = BotAdapter("http://max-gateway:8085", "")
    resp = client.get("/api/v1/bot/status")
    assert resp.status_code == 200
    data = resp.json()
    assert data["configured"] is False and data["available"] is False
    assert data["error"] == "не задан PANEL_BOT_TOKEN"
    assert upstream.requests == []


# --- проксирование -----------------------------------------------------------------------------
def test_read_endpoints_map_to_gateway_paths(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    cases = [
        # (метод панели, путь панели, метод шлюза, путь шлюза)
        ("get", "/domophones", "GET", "/v1/domophones"),
        ("get", "/stats", "GET", "/v1/alerts/stats"),
        ("get", "/alerts", "GET", "/v1/alerts"),
        ("post", "/check", "POST", "/v1/checks"),
    ]
    for method, path, up_method, up_path in cases:
        assert getattr(client, method)("/api/v1/bot" + path).status_code == 200, path
        last = upstream.requests[-1]
        assert (last.method, last.url.path) == (up_method, up_path), path
        assert last.headers["authorization"] == f"Bearer {BOT_TOKEN}"


def test_status_queries_info_and_readyz(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert client.get("/api/v1/bot/status").status_code == 200
    paths = [(r.method, r.url.path) for r in upstream.requests]
    assert ("GET", "/v1/info") in paths and ("GET", "/readyz") in paths


def test_stats_passes_days(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.get("/api/v1/bot/stats", params={"days": 7})
    last = upstream.requests[-1]
    assert last.url.path == "/v1/alerts/stats" and last.url.params["days"] == "7"


def test_alerts_limit_is_passed(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.get("/api/v1/bot/alerts", params={"limit": 250})
    assert upstream.requests[-1].url.params["limit"] == "250"
    # Значение вне диапазона 1..500 отклоняет сама панель, до шлюза запрос не доходит.
    assert client.get("/api/v1/bot/alerts", params={"limit": 9999}).status_code == 400


# --- управление оповещениями -------------------------------------------------------------------
def test_alerts_update_proxied_with_idempotency_and_audit(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    body = {"enabled": True, "down_after_seconds": 240, "confirm_ok": 2}
    resp = client.put("/api/v1/bot/alerts", json=body)
    assert resp.status_code == 200
    last = upstream.requests[-1]
    assert (last.method, last.url.path) == ("PUT", "/v1/alerts")
    assert last.headers["authorization"] == f"Bearer {BOT_TOKEN}"
    key = last.headers["idempotency-key"]
    assert key.startswith("panel:bot:alerts-update:")
    import uuid

    uuid.UUID(last.headers["x-request-id"])
    assert b'"down_after_seconds":240' in last.content
    rows = store.db.execute("SELECT user_login, action, details FROM audit_log WHERE action='bot_alerts_update'").fetchall()
    assert len(rows) == 1
    assert rows[0][0] == "testadmin" and rows[0][2] == "on"


def test_alerts_disable_audited_off(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, _, _ = env
    login(client, "testadmin", "example-password")
    client.put("/api/v1/bot/alerts", json={"enabled": False, "down_after_seconds": 60, "confirm_ok": 1})
    row = store.db.execute("SELECT details FROM audit_log WHERE action='bot_alerts_update'").fetchone()
    assert row[0] == "off"


def test_check_and_test_have_idempotency(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.post("/api/v1/bot/check")
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:bot:check:")
    client.post("/api/v1/bot/test")
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:bot:test:")


def test_test_action_is_audited(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, _, _ = env
    login(client, "testadmin", "example-password")
    client.post("/api/v1/bot/test")
    rows = store.db.execute("SELECT user_login, action FROM audit_log WHERE action='bot_test'").fetchall()
    assert [(r[0], r[1]) for r in rows] == [("testadmin", "bot_test")]


# --- ошибки шлюза ------------------------------------------------------------------------------
def test_upstream_problem_is_passed_through(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", "/v1/checks")] = problem(409, "conflict", "цикл уже идёт")
    resp = client.post("/api/v1/bot/check")
    assert resp.status_code == 409
    assert resp.headers["content-type"].startswith("application/problem+json")
    assert resp.json()["code"] == "conflict" and resp.json()["detail"] == "цикл уже идёт"


def test_upstream_down_on_stats(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _upstream, _ = env
    login(client, "testadmin", "example-password")

    def boom(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused", request=request)

    app: Any = client.app
    app.state.bot = BotAdapter(
        "http://max-gateway:8085",
        BOT_TOKEN,
        client=httpx.Client(transport=httpx.MockTransport(boom), base_url="http://max-gateway:8085"),
    )
    resp = client.get("/api/v1/bot/stats")
    assert resp.status_code == 502 and resp.json()["code"] == "upstream_unavailable"


def test_upstream_401_is_not_shown_as_login_required(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/domophones")] = problem(401, "unauthorized", "x")
    resp = client.get("/api/v1/bot/domophones")
    assert resp.status_code == 502 and resp.json()["code"] == "bot_auth_failed"


def test_not_configured_returns_503(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    app: Any = client.app
    app.state.bot = BotAdapter("http://max-gateway:8085", "")
    resp = client.get("/api/v1/bot/stats")
    assert resp.status_code == 503 and resp.json()["code"] == "bot_not_configured"


# --- секреты -----------------------------------------------------------------------------------
def test_no_secrets_in_audit_or_responses(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/domophones")] = httpx.Response(200, json={"domophones": [{"host": "10.0.0.5"}]})
    client.put("/api/v1/bot/alerts", json={"enabled": True, "down_after_seconds": 1200, "confirm_ok": 2})
    client.post("/api/v1/bot/test")
    assert BOT_TOKEN not in client.get("/api/v1/bot/status").text
    rows = store.db.execute("SELECT user_login, role, action, details FROM audit_log WHERE action LIKE 'bot_%'").fetchall()
    blob = " ".join(str(c) for r in rows for c in r)
    assert BOT_TOKEN not in blob
    assert {r[2] for r in rows} == {"bot_alerts_update", "bot_test"}


# --- камеры и реестр ---------------------------------------------------------------------------
def test_cameras_proxied(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/cameras")] = httpx.Response(
        200, json={"devices": [{"id": "cam-1", "kind": "camera", "state": "up"}]}
    )
    resp = client.get("/api/v1/bot/cameras")
    assert resp.status_code == 200
    assert resp.json()["devices"][0]["id"] == "cam-1"
    last = upstream.requests[-1]
    assert (last.method, last.url.path) == ("GET", "/v1/cameras")
    assert last.headers["authorization"] == f"Bearer {BOT_TOKEN}"


def test_registry_discover_is_audited_and_admin_only(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    assert client.post("/api/v1/bot/registry/discover").status_code == 403
    assert upstream.requests == []

    login(client, "testadmin", "example-password")
    upstream.responses[("POST", "/v1/registry/discover")] = httpx.Response(
        200, json={"found": 5, "added": 3, "failed": ["ipeye"]}
    )
    resp = client.post("/api/v1/bot/registry/discover")
    assert resp.status_code == 200
    assert resp.json() == {"found": 5, "added": 3, "failed": ["ipeye"]}
    key = upstream.requests[-1].headers["idempotency-key"]
    assert key.startswith("panel:bot:registry-discover:")
    rows = store.db.execute("SELECT action FROM audit_log WHERE action='bot_registry_discover'").fetchall()
    assert len(rows) == 1


def test_registry_create_and_update_and_delete(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")

    # Ручное добавление камеры: тело уходит как есть, идемпотентно.
    upstream.responses[("POST", "/v1/registry")] = httpx.Response(
        200, json={"id": "cam-192-0-2-7", "kind": "camera", "enabled": True, "source": "manual", "label": "Двор"}
    )
    resp = client.post("/api/v1/bot/registry", json={"kind": "camera", "host": "192.0.2.7", "label": "Двор"})
    assert resp.status_code == 200
    last = upstream.requests[-1]
    assert (last.method, last.url.path) == ("POST", "/v1/registry")
    assert last.headers["idempotency-key"].startswith("panel:bot:registry-create:")
    assert b'"host":"192.0.2.7"' in last.content

    # Включение записи — admin, с аудитом.
    upstream.responses[("PUT", "/v1/registry/cam-192-0-2-7")] = httpx.Response(
        200, json={"id": "cam-192-0-2-7", "kind": "camera", "enabled": False, "source": "manual", "label": "Двор"}
    )
    resp = client.put("/api/v1/bot/registry/cam-192-0-2-7", json={"enabled": False})
    assert resp.status_code == 200
    assert resp.json()["enabled"] is False
    assert b'"enabled":false' in upstream.requests[-1].content
    rows = store.db.execute(
        "SELECT details FROM audit_log WHERE action='bot_registry_update'"
    ).fetchall()
    assert rows and "cam-192-0-2-7" in rows[0][0]

    # Удаление.
    upstream.responses[("DELETE", "/v1/registry/cam-192-0-2-7")] = httpx.Response(204)
    resp = client.delete("/api/v1/bot/registry/cam-192-0-2-7")
    assert resp.status_code == 204
    rows = store.db.execute("SELECT details FROM audit_log WHERE action='bot_registry_delete'").fetchall()
    assert rows and rows[0][0] == "cam-192-0-2-7"


def test_registry_invalid_kind_rejected_locally(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.post("/api/v1/bot/registry", json={"kind": "nvr", "host": "192.0.2.1"})
    assert resp.status_code == 400
    assert upstream.requests == []
