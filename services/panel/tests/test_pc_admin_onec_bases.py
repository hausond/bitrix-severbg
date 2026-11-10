"""test_pc_admin_onec_bases.py — базы 1С (шаг 10.17a): проксирование маршрутов /api/v1/pcadmin/onec/bases…,
роли, заголовки X-Actor и Idempotency-Key, аудит панели без значений, ключ группы как query-параметр,
ошибки pc-admin и блок «Базы» интерфейса (ui.html)."""

from __future__ import annotations

import re
from pathlib import Path
from typing import Any

import httpx
from fastapi.testclient import TestClient

# Общие фикстуры и помощники — из test_pc_admin (pytest кладёт каталог tests в sys.path).
from test_pc_admin import (  # noqa: F401  (env — фикстура pytest)
    PC_TOKEN,
    Upstream,
    env,
    login,
    problem,
)

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

BASE = "/api/v1/pcadmin"
MID = "0192c3a4-5b6c-7d8e-9f00-112233445566"
BID = "0192c3a4-5b6c-7d8e-9f00-aabbccddeeff"
# Значения выдуманные; в аудит панели они попадать не должны.
HIDDEN_SRVR = "srv-hidden.example:1541"
HIDDEN_REF = "ref_hidden"
HIDDEN_NAME = "Скрытое название"


def _login(client: TestClient) -> None:
    login(client, "ivan.petrov", "example-pcadmin-password")


def _audit(store: Store, like: str) -> list[tuple[str, ...]]:
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE ?", (like,)
    ).fetchall()
    return [tuple(r) for r in rows]


def test_read_routes_proxy_without_audit(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    for path, up in [
        (f"/machines/{MID}/onec/bases", f"/v1/machines/{MID}/onec/bases"),
        ("/onec/bases", "/v1/onec/bases"),
    ]:
        upstream.responses[("GET", up)] = httpx.Response(200, json={"items": []})
        resp = client.get(BASE + path)
        assert resp.status_code == 200 and resp.json() == {"items": []}, path
        req = upstream.requests[-1]
        assert req.url.path == up and req.headers["authorization"] == f"Bearer {PC_TOKEN}"
        assert req.headers["x-actor"] == "ivan.petrov" and "idempotency-key" not in req.headers
    assert _audit(store, "pcadmin_onec_base%") == []


def test_found_params_and_key_as_query(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    _login(client)
    upstream.responses[("GET", "/v1/onec/bases/found")] = httpx.Response(200, json={"items": []})
    assert client.get(f"{BASE}/onec/bases/found?kind=server&q=бух&limit=9999").status_code == 200
    req = upstream.requests[-1]
    assert req.url.params["kind"] == "server" and req.url.params["q"] == "бух" and req.url.params["limit"] == "500"
    assert client.get(f"{BASE}/onec/bases/found?kind=bogus").status_code == 400

    key = "server|srv:1541|a b/c"
    upstream.responses[("GET", "/v1/onec/bases/found/machines")] = httpx.Response(200, json={"items": []})
    assert client.get(f"{BASE}/onec/bases/found/machines", params={"key": key}).status_code == 200
    assert upstream.requests[-1].url.params["key"] == key
    assert client.get(f"{BASE}/onec/bases/found/machines").status_code == 400


def test_refresh_routes_audit_without_values(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    upstream.responses[("POST", f"/v1/machines/{MID}/onec/bases/refresh")] = httpx.Response(200, json={"count": 0})
    assert client.post(f"{BASE}/machines/{MID}/onec/bases/refresh").status_code == 200
    upstream.responses[("POST", "/v1/onec/bases/refresh")] = httpx.Response(202, json={"started": True})
    assert client.post(f"{BASE}/onec/bases/refresh").status_code == 202
    assert client.post(f"{BASE}/machines/not-a-uuid/onec/bases/refresh").status_code in (400, 404)
    assert _audit(store, "pcadmin_onec_bases_refresh%") == [
        ("ivan.petrov", "pcadmin_onec_bases_refresh", MID, ""),
        ("ivan.petrov", "pcadmin_onec_bases_refresh_all", "", ""),
    ]


def test_catalog_create_update_delete(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    item = {"id": BID, "name": HIDDEN_NAME}
    upstream.responses[("POST", "/v1/onec/bases")] = httpx.Response(201, json=item)
    resp = client.post(f"{BASE}/onec/bases", json={"name": HIDDEN_NAME, "srvr": HIDDEN_SRVR, "ref": HIDDEN_REF})
    assert resp.status_code == 201 and resp.json() == item
    req = upstream.requests[-1]
    assert re.fullmatch(r"panel:pcadmin:onec-base-create:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert req.headers["x-actor"] == "ivan.petrov"

    upstream.responses[("POST", "/v1/onec/bases/from-found")] = httpx.Response(201, json=item)
    resp = client.post(f"{BASE}/onec/bases/from-found", json={"key": "server|srv|b", "name": HIDDEN_NAME})
    assert resp.status_code == 201
    assert re.fullmatch(
        r"panel:pcadmin:onec-base-from-found:[0-9a-f]{32}", upstream.requests[-1].headers["idempotency-key"]
    )

    upstream.responses[("PATCH", f"/v1/onec/bases/{BID}")] = httpx.Response(200, json=item)
    resp = client.patch(f"{BASE}/onec/bases/{BID}", json={"ref": HIDDEN_REF, "enabled": False})
    assert resp.status_code == 200
    assert upstream.requests[-1].read() and b'"enabled":false' in upstream.requests[-1].read().replace(b" ", b"")

    upstream.responses[("DELETE", f"/v1/onec/bases/{BID}")] = httpx.Response(204)
    resp = client.delete(f"{BASE}/onec/bases/{BID}")
    assert resp.status_code == 200 and resp.json() == {"ok": True}
    assert re.fullmatch(
        r"panel:pcadmin:onec-base-delete:[0-9a-f]{32}", upstream.requests[-1].headers["idempotency-key"]
    )

    rows = _audit(store, "pcadmin_onec_base%")
    assert [r[1] for r in rows] == [
        "pcadmin_onec_base_create",
        "pcadmin_onec_base_from_found",
        "pcadmin_onec_base_update",
        "pcadmin_onec_base_delete",
    ]
    assert rows[0][3] == "fields=name,ref,srvr" and rows[2][2] == BID and rows[2][3] == "fields=enabled,ref"
    dump = repr(rows)
    for secret in (HIDDEN_SRVR, HIDDEN_REF, HIDDEN_NAME):
        assert secret not in dump


def test_catalog_body_validation(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    _login(client)
    assert client.post(f"{BASE}/onec/bases", json={"name": "x", "srvr": "s", "ref": "r", "extra": 1}).status_code == 400
    assert client.post(f"{BASE}/onec/bases", json={"name": "x"}).status_code == 400
    assert client.patch(f"{BASE}/onec/bases/{BID}", json={"enabled": "yes"}).status_code == 400
    assert client.patch(f"{BASE}/onec/bases/not-a-uuid", json={"name": "x"}).status_code in (400, 404)
    assert client.post(f"{BASE}/onec/bases/from-found", json={"key": ""}).status_code == 400
    assert upstream.requests == []


def test_upstream_errors_are_passed_through(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    _login(client)
    for status, code, method, up, call in [
        (
            409,
            "base_key_taken",
            "POST",
            "/v1/onec/bases",
            lambda: client.post(f"{BASE}/onec/bases", json={"name": "x", "srvr": "s", "ref": "r"}),
        ),
        (
            409,
            "base_catalog_full",
            "POST",
            "/v1/onec/bases/from-found",
            lambda: client.post(f"{BASE}/onec/bases/from-found", json={"key": "k"}),
        ),
        (404, "onec_base", "DELETE", f"/v1/onec/bases/{BID}", lambda: client.delete(f"{BASE}/onec/bases/{BID}")),
    ]:
        upstream.responses[(method, up)] = problem(status, code, "detail")
        resp = call()  # type: ignore[no-untyped-call]
        assert resp.status_code == status and resp.json()["code"] == code, code


def test_roles_operator_and_anonymous_forbidden(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    calls = [
        ("get", f"/machines/{MID}/onec/bases", None),
        ("post", f"/machines/{MID}/onec/bases/refresh", None),
        ("post", "/onec/bases/refresh", None),
        ("get", "/onec/bases/found", None),
        ("get", "/onec/bases/found/machines?key=k", None),
        ("get", "/onec/bases", None),
        ("post", "/onec/bases", {"name": "x", "srvr": "s", "ref": "r"}),
        ("post", "/onec/bases/from-found", {"key": "k"}),
        ("patch", f"/onec/bases/{BID}", {"name": "x"}),
        ("delete", f"/onec/bases/{BID}", None),
    ]

    def run(method: str, path: str, body: Any) -> int:
        fn: Any = getattr(client, method)
        resp = fn(BASE + path, json=body) if body is not None else fn(BASE + path)
        return int(resp.status_code)

    for method, path, body in calls:
        assert run(method, path, body) == 401, path
    login(client, "testoperator", "example-operator-password")
    for method, path, body in calls:
        assert run(method, path, body) == 403, path
    assert upstream.requests == []


# --- интерфейс -------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_bases_section() -> None:
    ui = _ui()
    for needle in (
        'id="ocTabBases"',
        "ocSection('bases')",
        'id="ocBasesBox"',
        'id="ocbRows"',
        'id="ocbCatRows"',
        "Найденные на ПК",
        "Каталог баз",
        "Собрать базы со всех ПК с 1С",
        "Добавить вручную",
        "/api/v1/pcadmin/onec/bases/found?",
        "/api/v1/pcadmin/onec/bases/refresh",
        "/api/v1/pcadmin/onec/bases/from-found",
        "encodeURIComponent(b.key)",
    ):
        assert needle in ui, needle


def test_ui_bases_values_are_escaped() -> None:
    """Названия, серверы и пути из ответа сервиса попадают в разметку только через esc()."""
    ui = _ui()
    block = ui[ui.index("function ocbRenderFound(") : ui.index("async function ocbCollectAll(")]
    for expr in (
        "esc(n.name)",
        "esc(target[0])",
        "esc(target[1])",
        "esc(b.name)",
        "esc(b.srvr)",
        "esc(b.ref)",
        "esc(b.folder)",
    ):
        assert expr in block, expr
    for raw in ("${b.", "+b.name+", "+b.srvr+", "+b.ref+", "+b.file_path+", "+n.name+"):
        assert raw not in block, raw
    form = ui[ui.index("function ocbForm(") : ui.index("function ocbVal(")]
    assert "esc(val==null?'':val)" in form and "esc(title)" in form
