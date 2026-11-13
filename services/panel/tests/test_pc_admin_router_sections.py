"""test_pc_admin_router_sections.py — данные роутера «как в Winbox» (шаг 10.19a): роли, проксирование в pc-admin,
заголовки и ключи идемпотентности, проверки входа, скачивание текста, аудит без данных, блоки интерфейса."""

# ruff: noqa: F811
from __future__ import annotations

import json
import re
import uuid
from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient
from test_pc_admin import PC_TOKEN, Upstream, env, login  # noqa: F401  (env — фикстура pytest)
from test_pc_admin_routers import OTHER_ID, ROUTER_ID, send

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

# Выдуманные данные: в аудит панели попадать не должны.
LOG_LINE = "12:00:01 system,info user-example logged in from 192.0.2.99 via ssh"
CONFIG_TEXT = "/ip address\nadd address=192.0.2.1/24 interface=ether1\n"

CASES: list[tuple[str, str, dict[str, Any] | None, str, str]] = [
    ("get", "/routers/refresh", None, "GET", "/v1/routers/refresh"),
    ("post", "/routers/refresh", {"ids": [ROUTER_ID]}, "POST", "/v1/routers/refresh"),
    ("post", f"/routers/{ROUTER_ID}/refresh", None, "POST", f"/v1/routers/{ROUTER_ID}/refresh"),
    ("get", f"/routers/{ROUTER_ID}/sections", None, "GET", f"/v1/routers/{ROUTER_ID}/sections"),
    ("get", f"/routers/{ROUTER_ID}/sections/dhcp", None, "GET", f"/v1/routers/{ROUTER_ID}/sections/dhcp"),
    ("get", f"/routers/{ROUTER_ID}/log", None, "GET", f"/v1/routers/{ROUTER_ID}/log"),
    ("post", f"/routers/{ROUTER_ID}/config/snapshot", None, "POST", f"/v1/routers/{ROUTER_ID}/config/snapshot"),
    ("get", f"/routers/{ROUTER_ID}/config/snapshots", None, "GET", f"/v1/routers/{ROUTER_ID}/config/snapshots"),
    ("get", f"/routers/{ROUTER_ID}/config/snapshots/7", None, "GET", f"/v1/routers/{ROUTER_ID}/config/snapshots/7"),
    ("get", f"/routers/{ROUTER_ID}/config/diff?from=1&to=2", None, "GET", f"/v1/routers/{ROUTER_ID}/config/diff"),
    (
        "get",
        f"/routers/{ROUTER_ID}/config/snapshots/7/download",
        None,
        "GET",
        f"/v1/routers/{ROUTER_ID}/config/snapshots/7/download",
    ),
]


def _prepare(upstream: Upstream) -> None:
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/log")] = httpx.Response(
        200, json={"lines": [LOG_LINE], "error_code": None, "topics": ["system"]}
    )
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/config/snapshots/7/download")] = httpx.Response(
        200, content=CONFIG_TEXT.encode(), headers={"Content-Type": "text/plain"}
    )
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/refresh")] = httpx.Response(
        200,
        json={
            "result": "ok",
            "error_code": None,
            "sections": [{"section": "interfaces", "state": "ok"}, {"section": "dhcp", "state": "failed"}],
        },
    )


# --- роли -------------------------------------------------------------------------------------------------
@pytest.mark.parametrize(("method", "path", "body", "_m", "_p"), CASES)
def test_requires_login(env: Env, method: str, path: str, body: dict[str, Any] | None, _m: str, _p: str) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path, body).status_code == 401
    assert upstream.requests == []


@pytest.mark.parametrize(("method", "path", "body", "_m", "_p"), CASES)
def test_operator_forbidden(env: Env, method: str, path: str, body: dict[str, Any] | None, _m: str, _p: str) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    assert send(client, method, path, body).status_code == 403
    assert upstream.requests == []


@pytest.mark.parametrize(
    ("user", "password"),
    [("testadmin", "example-password"), ("ivan.petrov", "example-pcadmin-password")],
)
@pytest.mark.parametrize(("method", "path", "body", "up_method", "up_path"), CASES)
def test_admin_and_pc_admin_map_to_pc_admin(
    env: Env,
    user: str,
    password: str,
    method: str,
    path: str,
    body: dict[str, Any] | None,
    up_method: str,
    up_path: str,
) -> None:
    client, _, upstream, _ = env
    _prepare(upstream)
    login(client, user, password)
    resp = send(client, method, path, body)
    assert resp.status_code in (200, 202), resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == (up_method, up_path)


def test_batch_routes_are_not_shadowed_by_router_id(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert send(client, "get", "/routers/refresh").status_code == 200
    assert upstream.requests[-1].url.path == "/v1/routers/refresh"


# --- заголовки, ключи, параметры -------------------------------------------------------------------------------
def test_refresh_headers_and_idempotency(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    send(client, "post", f"/routers/{ROUTER_ID}/refresh")
    req = upstream.requests[-1]
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    key = req.headers["idempotency-key"]
    assert key.startswith("panel:pcadmin:router-refresh:") and re.match(r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$", key)
    uuid.UUID(req.headers["x-request-id"])
    send(client, "post", f"/routers/{ROUTER_ID}/refresh")
    assert upstream.requests[-1].headers["idempotency-key"] != key
    send(client, "post", "/routers/refresh", {"ids": [ROUTER_ID, OTHER_ID]})
    req = upstream.requests[-1]
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:routers-refresh-bulk:")
    assert json.loads(req.content) == {"ids": [ROUTER_ID, OTHER_ID]}
    send(client, "post", f"/routers/{ROUTER_ID}/config/snapshot")
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:pcadmin:router-config-snapshot:")


def test_reads_have_no_idempotency_key_but_carry_actor(env: Env) -> None:
    client, _, upstream, _ = env
    _prepare(upstream)
    login(client, "testadmin", "example-password")
    for path in (
        "/routers/refresh",
        f"/routers/{ROUTER_ID}/sections",
        f"/routers/{ROUTER_ID}/sections/system",
        f"/routers/{ROUTER_ID}/log",
        f"/routers/{ROUTER_ID}/config/snapshots",
        f"/routers/{ROUTER_ID}/config/snapshots/7",
        f"/routers/{ROUTER_ID}/config/diff?from=1&to=2",
        f"/routers/{ROUTER_ID}/config/snapshots/7/download",
    ):
        send(client, "get", path)
    assert all("idempotency-key" not in r.headers for r in upstream.requests)
    assert all(r.headers["x-actor"] == "testadmin" for r in upstream.requests)


def test_log_and_diff_params(env: Env) -> None:
    client, _, upstream, _ = env
    _prepare(upstream)
    login(client, "testadmin", "example-password")
    send(client, "get", f"/routers/{ROUTER_ID}/log?lines=50&topic=system")
    assert dict(upstream.requests[-1].url.params) == {"lines": "50", "topic": "system"}
    send(client, "get", f"/routers/{ROUTER_ID}/log?lines=99999")
    assert dict(upstream.requests[-1].url.params) == {"lines": "1000"}
    send(client, "get", f"/routers/{ROUTER_ID}/log")
    assert dict(upstream.requests[-1].url.params) == {"lines": "200"}
    send(client, "get", f"/routers/{ROUTER_ID}/config/diff?from=3&to=9")
    assert dict(upstream.requests[-1].url.params) == {"from": "3", "to": "9"}


@pytest.mark.parametrize(
    ("method", "path", "body"),
    [
        ("post", "/routers/not-a-uuid/refresh", None),
        ("get", "/routers/not-a-uuid/sections", None),
        ("get", f"/routers/{ROUTER_ID}/sections/nope", None),
        ("get", f"/routers/{ROUTER_ID}/sections/..%2Fusers", None),
        ("get", "/routers/not-a-uuid/log", None),
        ("post", "/routers/not-a-uuid/config/snapshot", None),
        ("get", "/routers/not-a-uuid/config/snapshots", None),
        ("get", "/routers/not-a-uuid/config/snapshots/1", None),
        ("get", "/routers/not-a-uuid/config/snapshots/1/download", None),
        ("post", "/routers/refresh", {"ids": []}),
        ("post", "/routers/refresh", {"ids": ["not-a-uuid"]}),
        ("post", "/routers/refresh", {"ids": [ROUTER_ID, ROUTER_ID]}),
        ("post", "/routers/refresh", {"ids": [str(uuid.uuid4()) for _ in range(51)]}),
        ("post", "/routers/refresh", {"ids": [ROUTER_ID], "all": True}),
    ],
)
def test_invalid_requests_do_not_reach_pc_admin(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, method, path, body)
    assert resp.status_code in (400, 404), resp.text
    assert upstream.requests == []


# --- аудит без данных и скачивание ------------------------------------------------------------------------------
def test_download_is_text_attachment_and_audited(env: Env) -> None:
    client, store, upstream, _ = env
    _prepare(upstream)
    login(client, "ivan.petrov", "example-pcadmin-password")
    resp = send(client, "get", f"/routers/{ROUTER_ID}/config/snapshots/7/download")
    assert resp.status_code == 200
    assert resp.text == CONFIG_TEXT
    assert resp.headers["content-type"].startswith("text/plain")
    assert resp.headers["content-disposition"] == 'attachment; filename="router-config-7.rsc"'
    assert resp.headers["cache-control"] == "no-store"
    entries = [e for e in store.list_audit(50) if e["action"] == "pcadmin_router_config_download"]
    assert len(entries) == 1 and entries[0]["resource_id"] == ROUTER_ID
    assert "192.0.2" not in json.dumps(entries)


def test_audit_has_no_router_data(env: Env, tmp_path: Path) -> None:
    client, store, upstream, _ = env
    _prepare(upstream)
    login(client, "ivan.petrov", "example-pcadmin-password")
    send(client, "post", f"/routers/{ROUTER_ID}/refresh")
    send(client, "get", f"/routers/{ROUTER_ID}/log")
    send(client, "post", f"/routers/{ROUTER_ID}/config/snapshot")
    send(client, "post", "/routers/refresh", {"ids": [ROUTER_ID]})
    entries = store.list_audit(100)
    actions = {e["action"]: e for e in entries}
    assert actions["pcadmin_router_refresh"]["details"] == "итог ok; разделов 2, с ошибкой 1"
    assert actions["pcadmin_router_log"]["details"] == "строк 1"
    assert {"pcadmin_router_config_snapshot", "pcadmin_routers_refresh_bulk"} <= set(actions)
    blob = json.dumps(entries, ensure_ascii=False)
    for leak in ("192.0.2.99", "logged in", "user-example"):
        assert leak not in blob


@pytest.mark.parametrize(
    ("status", "code"),
    [(404, "router_not_found"), (409, "refresh_in_progress"), (429, "too_soon"), (503, "secrets_not_configured")],
)
def test_pc_admin_errors_are_relayed(env: Env, status: int, code: str) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/refresh")] = httpx.Response(
        status, json={"code": code, "title": "t", "detail": "d"}, headers={"Retry-After": "30"} if status == 429 else {}
    )
    login(client, "testadmin", "example-password")
    resp = send(client, "post", f"/routers/{ROUTER_ID}/refresh")
    assert resp.status_code == status and resp.json()["code"] == code
    if status == 429:
        assert resp.headers["retry-after"] == "30"
    assert any(
        e["action"] == "pcadmin_router_refresh" and e["details"] == f"отказ {code}" for e in store.list_audit(20)
    )
