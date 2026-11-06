"""test_pc_admin.py — раздел «Администрирование ПК»: роли, проксирование в pc-admin, заголовки, аудит, ошибки."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient

from panel.adapters.parking import ParkingAdapter
from panel.adapters.pc_admin import PcAdminAdapter, actor_name
from panel.adapters.video_source import VideoApiConfig, VideoApiSource
from panel.auth import AuthManager
from panel.config import Settings
from panel.intercom_service import IntercomService
from panel.main import create_app
from panel.store.store import Store

MACHINE_ID = "0192c3a4-5b6c-7d8e-9f00-112233445566"
PC_TOKEN = "example-pc-admin-token"


class Upstream:
    """Поддельный pc-admin: запоминает запросы и отвечает по таблице."""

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
    auth.pc_admin_login, auth.pc_admin_pwd = "ivan.petrov", "example-pcadmin-password"
    settings = Settings(PANEL_ADMIN_LOGIN="testadmin", DATA_DIR=tmp_path, DB_PATH=tmp_path / "panel.db")

    upstream = Upstream()
    client = httpx.Client(transport=httpx.MockTransport(upstream.handler), base_url="http://pc-admin:8087")
    pc_admin = PcAdminAdapter("http://pc-admin:8087", PC_TOKEN, client=client)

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
    app = create_app(settings, store, auth, parking, video, intercom, pc_admin)
    return TestClient(app), store, upstream, auth


def login(client: TestClient, user: str, password: str) -> None:
    resp = client.post("/api/v1/auth/login", json={"login": user, "password": password})
    assert resp.status_code == 200, resp.text


# --- роли --------------------------------------------------------------------------------------
def test_requires_login(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    assert client.get("/api/v1/pcadmin/machines").status_code == 401
    assert upstream.requests == []


def test_operator_forbidden(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    for method, path in [("get", "/machines"), ("get", "/info"), ("post", "/machines/refresh"), ("get", "/audit")]:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 403, path
    assert upstream.requests == []


@pytest.mark.parametrize(
    ("user", "password", "role"),
    [
        ("testadmin", "example-password", "admin"),
        ("ivan.petrov", "example-pcadmin-password", "pc_admin"),
    ],
)
def test_admin_and_pc_admin_allowed(
    env: tuple[TestClient, Store, Upstream, AuthManager], user: str, password: str, role: str
) -> None:
    client, _, upstream, _ = env
    login(client, user, password)
    assert client.get("/api/v1/auth/me").json()["role"] == role
    resp = client.get("/api/v1/pcadmin/machines")
    assert resp.status_code == 200
    assert upstream.requests[-1].url.path == "/v1/machines"


def test_pc_admin_role_only_pcadmin_section(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    # pc_admin не оператор и не админ: чужие разделы закрыты.
    assert client.post("/api/v1/video/sync/trigger").status_code == 403


def test_pc_admin_account_disabled_without_password(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _, auth = env
    auth.pc_admin_pwd = ""
    resp = client.post("/api/v1/auth/login", json={"login": "ivan.petrov", "password": ""})
    assert resp.status_code != 200
    assert auth.authenticate_credentials("ivan.petrov", "") is None


# --- заголовки и тело в pc-admin ------------------------------------------------------------
def test_headers_actor_and_bearer(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    client.post("/api/v1/pcadmin/machines", json={"name": "PC-01", "ip": "11.100.0.10"})
    req = upstream.requests[-1]
    assert req.method == "POST" and req.url.path == "/v1/machines"
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    key = req.headers["idempotency-key"]
    assert key.startswith("panel:pcadmin:machine-create:")
    # Ключ должен проходить проверку pc-admin: <caller>:<entity>:<id>:<action>
    import re

    assert re.match(r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$", key)
    # X-Request-ID — всегда корректный UUID (pc-admin отклоняет другое).
    import uuid

    uuid.UUID(req.headers["x-request-id"])
    assert b"PC-01" in req.content


def test_machine_password_passed_through(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    """Необязательный пароль машины уходит в pc-admin как есть; в аудит панели значение не попадает."""
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    resp = client.post(
        "/api/v1/pcadmin/machines",
        json={"name": "PC-01", "ip": "11.100.0.10", "password": "example-machine-secret-1"},
    )
    assert resp.status_code == 200
    req = upstream.requests[-1]
    assert req.url.path == "/v1/machines"
    assert b'"password"' in req.content and b"example-machine-secret-1" in req.content

    login(client, "testadmin", "example-password")
    client.patch(
        "/api/v1/pcadmin/machines/00000000-0000-0000-0000-000000000001",
        json={"password": ""},
    )
    # Сброс до эталонного пароля: пустая строка передаётся, значение не пишется в аудит панели.
    assert b'"password"' in upstream.requests[-1].content
    audit_rows = store.list_audit()
    assert any(r["action"] == "pcadmin_machine_create" for r in audit_rows)
    assert all("example-machine-secret-1" not in (r.get("details") or "") for r in audit_rows)


def test_each_click_has_own_idempotency_key(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/install-key")
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/install-key")
    keys = {r.headers["idempotency-key"] for r in upstream.requests if r.url.path.endswith("/ssh/install-key")}
    assert len(keys) == 2


def test_actor_is_sanitized() -> None:
    assert actor_name("Иван Петров") == "_" * 11
    assert actor_name("a b/c") == "a_b_c"
    assert actor_name("") == "unknown"
    assert len(actor_name("x" * 300)) == 100


def test_proxied_endpoints_map_to_pc_admin_paths(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    cases = [
        ("get", "/info", "GET", "/v1/info"),
        ("get", f"/machines/{MACHINE_ID}/status", "GET", f"/v1/machines/{MACHINE_ID}/status"),
        ("post", f"/machines/{MACHINE_ID}/refresh", "POST", f"/v1/machines/{MACHINE_ID}/status/refresh"),
        ("post", "/machines/refresh", "POST", "/v1/machines/refresh"),
        ("post", f"/machines/{MACHINE_ID}/install-key", "POST", f"/v1/machines/{MACHINE_ID}/ssh/install-key"),
        ("post", f"/machines/{MACHINE_ID}/forget-host-key", "POST", f"/v1/machines/{MACHINE_ID}/ssh/forget-host-key"),
        ("get", "/audit", "GET", "/v1/audit"),
    ]
    for method, path, up_method, up_path in cases:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 200, path
        last = upstream.requests[-1]
        assert (last.method, last.url.path) == (up_method, up_path), path


def test_list_filters_are_passed(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.get("/api/v1/pcadmin/machines", params={"group": "Касса", "online": "true", "limit": 9999})
    q = upstream.requests[-1].url.params
    assert q["group"] == "Касса" and q["online"] == "true" and q["limit"] == "500"


def test_invalid_machine_id_does_not_reach_upstream(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.post("/api/v1/pcadmin/machines/not-an-id/install-key")
    assert resp.status_code == 400
    assert resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


def test_delete_returns_ok(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("DELETE", f"/v1/machines/{MACHINE_ID}")] = httpx.Response(204)
    resp = client.delete(f"/api/v1/pcadmin/machines/{MACHINE_ID}")
    assert resp.status_code == 200 and resp.json() == {"ok": True}


def test_csv_import_passes_body_and_dry_run(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    csv = b"name,ip\nPC-01,11.100.0.10\n"
    resp = client.post(
        "/api/v1/pcadmin/machines/import?dry_run=true", content=csv, headers={"Content-Type": "text/csv"}
    )
    assert resp.status_code == 200
    last = upstream.requests[-1]
    assert last.url.params["dry_run"] == "true"
    assert last.headers["content-type"].startswith("text/csv")
    assert last.content == csv
    big = client.post("/api/v1/pcadmin/machines/import", content=b"x" * (256 * 1024 + 1))
    assert big.status_code == 413


# --- ошибки pc-admin -------------------------------------------------------------------------
def problem(status: int, code: str, detail: str) -> httpx.Response:
    return httpx.Response(
        status,
        json={"type": "about:blank", "title": "t", "status": status, "code": code, "detail": detail},
        headers={"Content-Type": "application/problem+json"},
    )


@pytest.mark.parametrize(
    ("status", "code"),
    [
        (403, "forbidden_by_guard"),
        (409, "conflict"),
        (502, "ssh_auth_failed"),
        (504, "outcome_unknown"),
    ],
)
def test_upstream_problem_is_passed_through(
    env: tuple[TestClient, Store, Upstream, AuthManager], status: int, code: str
) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/ssh/install-key")] = problem(status, code, "подробности")
    resp = client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/install-key")
    assert resp.status_code == status
    assert resp.json()["code"] == code and resp.json()["detail"] == "подробности"


def test_upstream_401_is_not_shown_as_login_required(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/info")] = problem(401, "unauthorized", "x")
    resp = client.get("/api/v1/pcadmin/info")
    assert resp.status_code == 502 and resp.json()["code"] == "pc_admin_auth_failed"


def test_upstream_down(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _upstream, _ = env
    login(client, "testadmin", "example-password")

    def boom(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused", request=request)

    app: Any = client.app
    app.state.pc_admin = PcAdminAdapter(
        "http://pc-admin:8087",
        PC_TOKEN,
        client=httpx.Client(transport=httpx.MockTransport(boom), base_url="http://pc-admin:8087"),
    )
    resp = client.get("/api/v1/pcadmin/machines")
    assert resp.status_code == 502 and resp.json()["code"] == "upstream_unavailable"


def test_not_configured_returns_503(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    app: Any = client.app
    app.state.pc_admin = PcAdminAdapter("http://pc-admin:8087", "")
    resp = client.get("/api/v1/pcadmin/machines")
    assert resp.status_code == 503 and resp.json()["code"] == "pc_admin_not_configured"


# --- аудит панели ---------------------------------------------------------------------------------
def test_mutations_are_audited_without_secrets(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, _, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    client.post("/api/v1/pcadmin/machines", json={"name": "PC-01", "ip": "11.100.0.10", "assignee": "Выдуманов В. В."})
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/install-key")
    client.get("/api/v1/pcadmin/machines")
    rows = store.db.execute(
        "SELECT user_login, action, details FROM audit_log WHERE action LIKE 'pcadmin_%'"
    ).fetchall()
    actions = [r[1] for r in rows]
    assert actions == ["pcadmin_machine_create", "pcadmin_install_key"]
    assert all(r[0] == "ivan.petrov" for r in rows)
    blob = " ".join(str(c) for r in rows for c in r)
    assert "Выдуманов" not in blob and PC_TOKEN not in blob


def test_token_not_in_responses(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    for path in ("/info", "/machines", "/audit"):
        assert PC_TOKEN not in client.get("/api/v1/pcadmin" + path).text


# --- установленное ПО ----------------------------------------------------------------------------
SOFTWARE_CASES = [
    ("get", f"/machines/{MACHINE_ID}/software", "GET", f"/v1/machines/{MACHINE_ID}/software"),
    ("post", f"/machines/{MACHINE_ID}/software/refresh", "POST", f"/v1/machines/{MACHINE_ID}/software/refresh"),
    ("post", "/software/refresh", "POST", "/v1/software/refresh"),
    ("get", "/software", "GET", "/v1/software"),
    ("get", "/software/machines?name=Example", "GET", "/v1/software/machines"),
]


def test_software_endpoints_map_to_pc_admin_paths(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    for user, password in (("testadmin", "example-password"), ("ivan.petrov", "example-pcadmin-password")):
        login(client, user, password)
        for method, path, up_method, up_path in SOFTWARE_CASES:
            resp = getattr(client, method)("/api/v1/pcadmin" + path)
            assert resp.status_code in (200, 202), (user, path, resp.text)
            last = upstream.requests[-1]
            assert (last.method, last.url.path) == (up_method, up_path), path
            assert last.headers["authorization"] == f"Bearer {PC_TOKEN}"
            assert last.headers["x-actor"] == user
            # Опросы ПО, как и опрос состояния, ключа идемпотентности не требуют (контракт pc-admin).
            assert "idempotency-key" not in last.headers
    # Общий опрос отвечает 202, как pc-admin.
    upstream.responses[("POST", "/v1/software/refresh")] = httpx.Response(202, json={"machines": 3})
    resp = client.post("/api/v1/pcadmin/software/refresh")
    assert resp.status_code == 202 and resp.json() == {"machines": 3}


def test_software_roles(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    for method, path, _, _ in SOFTWARE_CASES:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 401, path
    login(client, "testoperator", "example-operator-password")
    for method, path, _, _ in SOFTWARE_CASES:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 403, path
    assert upstream.requests == []


def test_software_query_params_are_passed(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.get(
        f"/api/v1/pcadmin/machines/{MACHINE_ID}/software", params={"q": "100% Free_Tool", "limit": 9999, "cursor": "50"}
    )
    q = upstream.requests[-1].url.params
    assert q["q"] == "100% Free_Tool" and q["limit"] == "500" and q["cursor"] == "50"
    client.get("/api/v1/pcadmin/software", params={"q": "офис"})
    q = upstream.requests[-1].url.params
    assert q["q"] == "офис" and q["limit"] == "50" and "cursor" not in q
    client.get("/api/v1/pcadmin/software/machines", params={"name": "Пример Офис", "version": ""})
    q = upstream.requests[-1].url.params
    assert q["name"] == "Пример Офис" and q["version"] == ""
    client.get("/api/v1/pcadmin/software/machines", params={"name": "Пример Офис"})
    assert "version" not in upstream.requests[-1].url.params


def test_software_invalid_machine_id_does_not_reach_upstream(
    env: tuple[TestClient, Store, Upstream, AuthManager],
) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert client.get("/api/v1/pcadmin/machines/zzz/software").status_code == 400
    assert client.post("/api/v1/pcadmin/machines/zzz/software/refresh").status_code == 400
    assert upstream.requests == []


@pytest.mark.parametrize(("status", "code"), [(404, "not_found"), (409, "conflict"), (400, "validation_failed")])
def test_software_upstream_problem_is_passed_through(
    env: tuple[TestClient, Store, Upstream, AuthManager], status: int, code: str
) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", "/v1/software/refresh")] = problem(status, code, "подробности")
    resp = client.post("/api/v1/pcadmin/software/refresh")
    assert resp.status_code == status and resp.json()["code"] == code and resp.json()["detail"] == "подробности"


def test_software_refresh_is_audited_without_values(env: tuple[TestClient, Store, Upstream, AuthManager]) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/software/refresh")] = httpx.Response(
        200, json={"machine_id": MACHINE_ID, "count": 1, "items": [{"name": "Секретная Программа"}]}
    )
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/software/refresh")
    client.post("/api/v1/pcadmin/software/refresh")
    client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/software", params={"q": "Секретная"})
    client.get("/api/v1/pcadmin/software", params={"q": "Секретная"})
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE 'pcadmin_%'"
    ).fetchall()
    assert [(r[0], r[1], r[2]) for r in rows] == [
        ("ivan.petrov", "pcadmin_software_refresh", MACHINE_ID),
        ("ivan.petrov", "pcadmin_software_refresh_all", ""),
    ]
    blob = " ".join(str(c) for r in rows for c in r)
    assert "Секретная" not in blob and PC_TOKEN not in blob


def test_ui_has_software_blocks() -> None:
    from panel import main as panel_main

    ui = (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")
    for needle in (
        'data-pv="psoftware"',
        'id="v-psoftware"',
        'id="pc-sw-block"',
        "/api/v1/pcadmin/software",
        "/api/v1/pcadmin/software/machines",
        "/software/refresh",
        "Обновить список",
        "Обновить списки на всех машинах",
        "данных ещё нет",
    ):
        assert needle in ui, needle
