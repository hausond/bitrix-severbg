"""test_pc_admin_router_clients.py — устройства за роутерами MikroTik (шаг 10.18b): роли, проксирование в pc-admin,
параметры поиска и фильтров, сбор с аудитом без данных устройств, ошибки pc-admin, блоки интерфейса."""

# ruff: noqa: F811
from __future__ import annotations

import json
import logging
import re
import uuid
from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient
from test_pc_admin import PC_TOKEN, Upstream, env, login  # noqa: F401  (env — фикстура pytest)
from test_pc_admin_routers import FP, OTHER_ID, ROUTER_ID, prob, send  # noqa: F401

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

# Выдуманные данные устройств: в аудит панели и журнал попадать не должны.
DEV_MAC = "AA:BB:CC:00:00:01"
DEV_HOST = "ivanov-kv15-example"
DEV_IP = "192.0.2.10"

CASES: list[tuple[str, str, dict[str, Any] | None, str, str]] = [
    ("get", "/routers/collect", None, "GET", "/v1/routers/collect"),
    ("post", "/routers/collect", {"ids": [ROUTER_ID]}, "POST", "/v1/routers/collect"),
    ("post", f"/routers/{ROUTER_ID}/collect", None, "POST", f"/v1/routers/{ROUTER_ID}/collect"),
    ("get", f"/routers/{ROUTER_ID}/collect-status", None, "GET", f"/v1/routers/{ROUTER_ID}/collect-status"),
    ("get", f"/routers/{ROUTER_ID}/clients", None, "GET", f"/v1/routers/{ROUTER_ID}/clients"),
    ("get", f"/routers/{ROUTER_ID}/neighbors", None, "GET", f"/v1/routers/{ROUTER_ID}/neighbors"),
    ("get", "/router-clients?q=aabb", None, "GET", "/v1/router-clients"),
]


# --- роли -------------------------------------------------------------------------------------------------
@pytest.mark.parametrize(("method", "path", "body", "_m", "_p"), CASES)
def test_requires_login(env: Env, method: str, path: str, body: dict[str, Any] | None, _m: str, _p: str) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path, body).status_code == 401
    assert upstream.requests == []


@pytest.mark.parametrize(("method", "path", "body", "_m", "_p"), CASES)
def test_operator_forbidden(env: Env, method: str, path: str, body: dict[str, Any] | None, _m: str, _p: str) -> None:
    """Список устройств и сбор недоступны оператору: ни одного запроса в pc-admin."""
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    resp = send(client, method, path, body)
    assert resp.status_code == 403
    assert upstream.requests == []
    assert DEV_MAC not in resp.text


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
    login(client, user, password)
    resp = send(client, method, path, body)
    assert resp.status_code in (200, 202), resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == (up_method, up_path)


def test_collect_routes_are_not_shadowed_by_router_id(env: Env) -> None:
    """GET /routers/collect — состояние пачки сбора, а не роутер с id «collect»."""
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert send(client, "get", "/routers/collect").status_code == 200
    assert upstream.requests[-1].url.path == "/v1/routers/collect"


# --- заголовки и параметры -----------------------------------------------------------------------------------
def test_collect_headers_and_idempotency(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    send(client, "post", f"/routers/{ROUTER_ID}/collect")
    req = upstream.requests[-1]
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    key = req.headers["idempotency-key"]
    assert key.startswith("panel:pcadmin:router-collect:") and re.match(r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$", key)
    uuid.UUID(req.headers["x-request-id"])
    send(client, "post", f"/routers/{ROUTER_ID}/collect")
    assert upstream.requests[-1].headers["idempotency-key"] != key
    send(client, "post", "/routers/collect", {"ids": [ROUTER_ID, OTHER_ID]})
    req = upstream.requests[-1]
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:routers-collect-bulk:")
    assert json.loads(req.content) == {"ids": [ROUTER_ID, OTHER_ID]}


def test_read_requests_have_no_idempotency_key(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    for path in (
        "/routers/collect",
        f"/routers/{ROUTER_ID}/collect-status",
        f"/routers/{ROUTER_ID}/clients",
        f"/routers/{ROUTER_ID}/neighbors",
        "/router-clients?q=aabb",
    ):
        send(client, "get", path)
    assert all("idempotency-key" not in r.headers for r in upstream.requests)


def test_clients_params_are_forwarded(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    send(
        client,
        "get",
        f"/routers/{ROUTER_ID}/clients?q=ivanov&source=arp&active=true&interface=ether3"
        f"&include_router_interfaces=true&limit=50&cursor=abc",
    )
    assert dict(upstream.requests[-1].url.params) == {
        "q": "ivanov",
        "source": "arp",
        "active": "true",
        "interface": "ether3",
        "include_router_interfaces": "true",
        "limit": "50",
        "cursor": "abc",
    }
    send(client, "get", f"/routers/{ROUTER_ID}/clients?active=false&limit=99999")
    assert dict(upstream.requests[-1].url.params) == {"active": "false", "limit": "500"}
    send(client, "get", f"/routers/{ROUTER_ID}/clients")
    assert dict(upstream.requests[-1].url.params) == {"limit": "500"}


def test_search_params_are_forwarded(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    send(client, "get", f"/router-clients?q=aa:bb:cc&router_id={ROUTER_ID}&source=dhcp&active=false&limit=20&cursor=zz")
    assert dict(upstream.requests[-1].url.params) == {
        "q": "aa:bb:cc",
        "router_id": ROUTER_ID,
        "source": "dhcp",
        "active": "false",
        "limit": "20",
        "cursor": "zz",
    }
    # Слишком длинная строка поиска обрезается, а не отправляется целиком.
    send(client, "get", "/router-clients?q=" + "a" * 500)
    assert len(upstream.requests[-1].url.params["q"]) == 64


@pytest.mark.parametrize(
    ("method", "path", "body"),
    [
        ("get", "/routers/not-a-uuid/clients", None),
        ("get", "/routers/not-a-uuid/neighbors", None),
        ("get", "/routers/not-a-uuid/collect-status", None),
        ("post", "/routers/not-a-uuid/collect", None),
        ("get", f"/routers/{ROUTER_ID}/clients?source=wifi", None),
        ("get", "/router-clients?q=aabb&source=wifi", None),
        ("get", "/router-clients?q=aabb&router_id=not-a-uuid", None),
        ("post", "/routers/collect", {"ids": []}),
        ("post", "/routers/collect", {"ids": ["not-a-uuid"]}),
        ("post", "/routers/collect", {"ids": [ROUTER_ID, ROUTER_ID]}),
        ("post", "/routers/collect", {"ids": [str(uuid.uuid4()) for _ in range(51)]}),
        ("post", "/routers/collect", {"ids": [ROUTER_ID], "all": True}),
    ],
)
def test_invalid_requests_do_not_reach_pc_admin(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, method, path, body)
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed", resp.text
    assert upstream.requests == []


def test_search_requires_q(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert send(client, "get", "/router-clients").status_code == 400
    assert upstream.requests == []


# --- ошибки pc-admin ---------------------------------------------------------------------------------------------
@pytest.mark.parametrize(
    ("status", "code"),
    [
        (404, "router_not_found"),
        (409, "router_paused"),
        (409, "router_no_password"),
        (409, "check_in_progress"),
        (409, "collect_in_progress"),
        (409, "batch_in_progress"),
        (503, "secrets_not_configured"),
        (504, "ssh_timeout"),
    ],
)
def test_collect_upstream_problem_is_passed_through(env: Env, status: int, code: str) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/collect")] = prob(status, code)
    resp = send(client, "post", f"/routers/{ROUTER_ID}/collect")
    assert resp.status_code == status and resp.json()["code"] == code


def test_collect_too_soon_keeps_retry_after(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/collect")] = prob(429, "too_soon", {"Retry-After": "42"})
    resp = send(client, "post", f"/routers/{ROUTER_ID}/collect")
    assert resp.status_code == 429 and resp.json()["code"] == "too_soon" and resp.headers["retry-after"] == "42"


def test_query_rejected_422_is_passed_through(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/router-clients")] = prob(422, "validation_failed")
    resp = send(client, "get", "/router-clients?q=ab")
    assert resp.status_code == 422 and resp.json()["code"] == "validation_failed"


# --- аудит панели ----------------------------------------------------------------------------------------------------
def test_audit_has_actions_and_results_without_device_data(env: Env, caplog: pytest.LogCaptureFixture) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    caplog.set_level(logging.DEBUG)
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/collect")] = httpx.Response(
        200, json={"result": "ok", "error_code": None, "clients": 3, "snapshot_replaced": True}
    )
    upstream.responses[("POST", "/v1/routers/collect")] = httpx.Response(
        202, json={"accepted": 2, "skipped_paused": 0, "skipped_no_password": 0, "skipped_too_soon": 0}
    )
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/clients")] = httpx.Response(
        200, json={"items": [{"mac": DEV_MAC, "hostname": DEV_HOST, "arp_address": DEV_IP}]}
    )
    send(client, "post", f"/routers/{ROUTER_ID}/collect")
    send(client, "post", "/routers/collect", {"ids": [ROUTER_ID, OTHER_ID]})
    send(client, "get", f"/routers/{ROUTER_ID}/clients?q={DEV_HOST}")
    send(client, "get", f"/router-clients?q={DEV_MAC}")
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE 'pcadmin_router%' ORDER BY id"
    ).fetchall()
    assert [r[1] for r in rows] == ["pcadmin_router_collect", "pcadmin_routers_collect_bulk"]
    assert all(r[0] == "ivan.petrov" for r in rows)
    assert rows[0][2] == ROUTER_ID and rows[0][3] == "итог ok" and rows[1][3] == "выбрано 2, принято 2"
    everything = (
        " ".join(str(c) for r in store.db.execute("SELECT * FROM audit_log").fetchall() for c in r) + caplog.text
    )
    for secret in (DEV_MAC, DEV_HOST, DEV_IP, PC_TOKEN):
        assert secret not in everything, secret


def test_audit_records_failed_collect_code_and_refusals(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/collect")] = httpx.Response(
        200, json={"result": "failed", "error_code": "auth_failed"}
    )
    send(client, "post", f"/routers/{ROUTER_ID}/collect")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/collect")] = prob(409, "router_paused")
    send(client, "post", f"/routers/{ROUTER_ID}/collect")
    upstream.responses[("POST", "/v1/routers/collect")] = prob(409, "batch_in_progress")
    send(client, "post", "/routers/collect", {"ids": [ROUTER_ID]})
    rows = [
        (r[0], r[1])
        for r in store.db.execute(
            "SELECT action, details FROM audit_log WHERE action LIKE 'pcadmin_router%' ORDER BY id"
        ).fetchall()
    ]
    assert rows == [
        ("pcadmin_router_collect", "итог failed (auth_failed)"),
        ("pcadmin_router_collect", "отказ router_paused"),
        ("pcadmin_routers_collect_bulk", "отказ batch_in_progress"),
    ]


def test_token_not_in_responses(env: Env) -> None:
    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    for path in ("/routers/collect", f"/routers/{ROUTER_ID}/clients", f"/routers/{ROUTER_ID}/neighbors"):
        assert PC_TOKEN not in client.get("/api/v1/pcadmin" + path).text


# --- интерфейс ------------------------------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def _block() -> str:
    ui = _ui()
    return ui[ui.index("// --- Микротики") : ui.index("// --- конец Микротики")]


def test_ui_has_devices_views() -> None:
    ui = _ui()
    for needle in (
        'id="pc-rt-collect-sel"',
        'id="pc-rt-devq"',
        'id="pc-rt-dev-body"',
        "Собрать устройства",
        "Собрать с выбранных",
        "Найти устройство",
        "Подключённые устройства",
        "Соседи",
        "Активность — эвристика",
        "/api/v1/pcadmin/routers/collect",
        "/api/v1/pcadmin/router-clients",
        "/collect-status",
        "/neighbors",
        "include_router_interfaces",
    ):
        assert needle in ui, needle


def test_ui_devices_are_rendered_as_text_only() -> None:
    """Имена хостов и прочие данные устройств — недоверенные строки из сети: только textContent, без разметки."""
    block = _block()
    assert "innerHTML" not in block and "outerHTML" not in block and "insertAdjacentHTML" not in block
    assert "onclick=" not in block and "document.write" not in block
    assert "localStorage" not in block and "sessionStorage" not in block


def test_ui_device_search_requires_min_length_before_request() -> None:
    block = _block()
    assert "fragmentTooShort" in block or "pcRtQueryOk" in block


def test_ui_soft_refusals_do_not_use_blocking_alert() -> None:
    """Ожидаемые отказы (слишком рано, пачка идёт, пауза) — строка над таблицей, а не окно alert."""
    ui = _ui()
    block = _block()
    assert 'id="pc-rt-notice"' in ui
    assert "async function rtCall(" in block and "too_soon" in block and "rtCooldown(" in block
    # одиночные и пакетные действия идут через rtCall, а не через pcCall с окном
    for url in ("/check'", "/collect'", "routers/check'", "routers/collect'"):
        assert f"pcCall('/api/v1/pcadmin/routers/'+encodeURIComponent(r.id)+'{url}" not in block
