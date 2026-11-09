"""test_pc_admin_ports.py — порты и брандмауэр в разделе «Администрирование ПК»: роли, проксирование, проверка
тел запросов, заголовки, аудит без значений, ошибки pc-admin, сроки медленных операций, блоки интерфейса."""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient

# Общие фикстуры и помощники — из test_pc_admin (pytest кладёт каталог tests в sys.path).
from test_pc_admin import (  # noqa: F401  (env — фикстура pytest)
    MACHINE_ID,
    PC_TOKEN,
    Upstream,
    env,
    login,
    problem,
)

from panel.adapters.pc_admin import PcAdminAdapter
from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

PORT_READ_CASES = [
    ("get", f"/machines/{MACHINE_ID}/ports", "GET", f"/v1/machines/{MACHINE_ID}/ports"),
    ("post", f"/machines/{MACHINE_ID}/ports/refresh", "POST", f"/v1/machines/{MACHINE_ID}/ports/refresh"),
    ("post", "/ports/refresh", "POST", "/v1/ports/refresh"),
    ("get", "/ports/search?port=3389", "GET", "/v1/ports/search"),
    ("get", f"/machines/{MACHINE_ID}/firewall", "GET", f"/v1/machines/{MACHINE_ID}/firewall"),
    ("post", f"/machines/{MACHINE_ID}/firewall/refresh", "POST", f"/v1/machines/{MACHINE_ID}/firewall/refresh"),
]
CLOSE_BODY: dict[str, Any] = {
    "protocol": "tcp",
    "port": 3389,
    "expected_process": "svchost",
    "action": "stop_service",
    "service_name": "TermService",
}
CLOSE_URL = f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports/close"
START_URL = f"/api/v1/pcadmin/machines/{MACHINE_ID}/services/start"


def test_read_endpoints_map_to_pc_admin_paths(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    for user, password in (("testadmin", "example-password"), ("ivan.petrov", "example-pcadmin-password")):
        login(client, user, password)
        for method, path, up_method, up_path in PORT_READ_CASES:
            resp = getattr(client, method)("/api/v1/pcadmin" + path)
            assert resp.status_code in (200, 202), (user, path, resp.text)
            last = upstream.requests[-1]
            assert (last.method, last.url.path) == (up_method, up_path), path
            assert last.headers["authorization"] == f"Bearer {PC_TOKEN}"
            assert last.headers["x-actor"] == user
            # Опросы и чтение ключа идемпотентности не требуют (контракт pc-admin).
            assert "idempotency-key" not in last.headers
    upstream.responses[("POST", "/v1/ports/refresh")] = httpx.Response(202, json={"machines": 3})
    resp = client.post("/api/v1/pcadmin/ports/refresh")
    assert resp.status_code == 202 and resp.json() == {"machines": 3}


def test_roles(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    write_cases = [(CLOSE_URL, CLOSE_BODY), (START_URL, {"service_name": "Spooler"})]
    for method, path, _, _ in PORT_READ_CASES:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 401, path
    for url, body in write_cases:
        assert client.post(url, json=body).status_code == 401, url
    login(client, "testoperator", "example-operator-password")
    for method, path, _, _ in PORT_READ_CASES:
        assert getattr(client, method)("/api/v1/pcadmin" + path).status_code == 403, path
    for url, body in write_cases:
        assert client.post(url, json=body).status_code == 403, url
    assert upstream.requests == []


def test_query_params_are_passed(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.get(
        f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports",
        params={"proto": "udp", "scope": "loopback", "q": "100% Free_Tool", "limit": 9999, "cursor": "50"},
    )
    q = upstream.requests[-1].url.params
    assert (q["proto"], q["scope"], q["q"], q["limit"], q["cursor"]) == (
        "udp",
        "loopback",
        "100% Free_Tool",
        "500",
        "50",
    )
    client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports")
    q = upstream.requests[-1].url.params
    assert q["limit"] == "100" and not {"proto", "scope", "q", "cursor"} & set(q)
    client.get("/api/v1/pcadmin/ports/search", params={"port": 445, "proto": "tcp"})
    q = upstream.requests[-1].url.params
    assert q["port"] == "445" and q["proto"] == "tcp"
    client.get(
        f"/api/v1/pcadmin/machines/{MACHINE_ID}/firewall",
        params={"direction": "inbound", "action": "block", "enabled": "false", "q": "telnet"},
    )
    q = upstream.requests[-1].url.params
    assert (q["direction"], q["action"], q["enabled"], q["q"]) == ("inbound", "block", "false", "telnet")


def test_invalid_input_does_not_reach_upstream(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    for method, path in (
        ("get", "/ports"),
        ("post", "/ports/refresh"),
        ("get", "/firewall"),
        ("post", "/firewall/refresh"),
    ):
        assert getattr(client, method)("/api/v1/pcadmin/machines/zzz" + path).status_code == 400, path
    assert client.post("/api/v1/pcadmin/machines/zzz/ports/close", json=CLOSE_BODY).status_code == 400
    assert client.post("/api/v1/pcadmin/machines/zzz/services/start", json={"service_name": "x"}).status_code == 400
    for bad in ("0", "65536", "-1"):
        assert client.get("/api/v1/pcadmin/ports/search", params={"port": bad}).status_code == 400, bad
    assert client.get("/api/v1/pcadmin/ports/search").status_code == 400
    for params in ({"proto": "icmp"}, {"scope": "world"}):
        assert client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports", params=params).status_code == 400, params
    for params in ({"direction": "both"}, {"action": "drop"}, {"enabled": "maybe"}):
        assert client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/firewall", params=params).status_code == 400, params
    assert upstream.requests == []


@pytest.mark.parametrize(
    "patch",
    [
        {"port": 0},
        {"port": 65536},
        {"port": "80;calc"},
        {"protocol": "icmp"},
        {"action": "kill"},
        {"expected_process": ""},
        {"expected_process": "a'; calc"},
        {"expected_process": " svchost"},
        {"expected_process": "x" * 101},
        {"service_name": "Term*"},
        {"service_name": "a b"},
        {"service_name": None},
        {"action": "stop_process"},
        {"pid": 4},
    ],
)
def test_close_body_is_validated(env: Env, patch: dict[str, Any]) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.post(CLOSE_URL, json={**CLOSE_BODY, **patch})
    assert resp.status_code == 400, resp.text
    assert upstream.requests == []
    # Непроверенные значения в аудит панели не попадают: записи о закрытии нет.
    assert store.db.execute("SELECT COUNT(*) FROM audit_log WHERE action = 'pcadmin_port_close'").fetchone()[0] == 0


def test_close_goes_to_pc_admin_with_idempotency_key(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    result = {"machine_id": MACHINE_ID, "protocol": "tcp", "port": 3389, "action": "stop_service", "outcome": "closed"}
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/ports/close")] = httpx.Response(200, json=result)
    resp = client.post(CLOSE_URL, json=CLOSE_BODY)
    assert resp.status_code == 200 and resp.json() == result
    sent = upstream.requests[-1]
    assert (sent.method, sent.url.path) == ("POST", f"/v1/machines/{MACHINE_ID}/ports/close")
    assert sent.headers["x-actor"] == "ivan.petrov"
    assert sent.headers["idempotency-key"].startswith("panel:pcadmin:port-close:")
    assert json.loads(sent.content) == CLOSE_BODY
    # Каждое нажатие — отдельная операция: ключи разные.
    client.post(CLOSE_URL, json=CLOSE_BODY)
    assert upstream.requests[-1].headers["idempotency-key"] != sent.headers["idempotency-key"]
    # stop_process уходит без имени службы.
    app_body = {"protocol": "tcp", "port": 8080, "expected_process": "myapp", "action": "stop_process"}
    client.post(CLOSE_URL, json=app_body)
    assert json.loads(upstream.requests[-1].content) == app_body


def test_start_service_goes_to_pc_admin(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert client.post(START_URL, json={"service_name": "TermService"}).status_code == 200
    sent = upstream.requests[-1]
    assert (sent.method, sent.url.path) == ("POST", f"/v1/machines/{MACHINE_ID}/services/start")
    assert sent.headers["idempotency-key"].startswith("panel:pcadmin:service-start:")
    assert sent.headers["x-actor"] == "testadmin"
    assert json.loads(sent.content) == {"service_name": "TermService"}
    for bad in ("", "a b", "x;y", "Term*", "x" * 81):
        assert client.post(START_URL, json={"service_name": bad}).status_code == 400, bad
    assert client.post(START_URL, json={"service_name": "Spooler", "x": 1}).status_code == 400


@pytest.mark.parametrize(
    ("status", "code"),
    [
        (403, "forbidden_by_guard"),
        (404, "machine_not_found"),
        (409, "conflict"),
        (502, "ssh_unreachable"),
        (504, "outcome_unknown"),
    ],
)
def test_write_upstream_problem_is_passed_through(env: Env, status: int, code: str) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/ports/close")] = problem(status, code, "подробности")
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/services/start")] = problem(status, code, "подробности")
    for url, body in ((CLOSE_URL, CLOSE_BODY), (START_URL, {"service_name": "Spooler"})):
        resp = client.post(url, json=body)
        assert resp.status_code == status and resp.json()["code"] == code and resp.json()["detail"] == "подробности"


def test_actions_are_audited_without_values(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    secret = {"items": [{"process": "СекретныйПроцесс", "address": "10.55.66.77"}]}
    upstream.responses[("POST", f"/v1/machines/{MACHINE_ID}/ports/refresh")] = httpx.Response(200, json=secret)
    upstream.responses[("GET", f"/v1/machines/{MACHINE_ID}/ports")] = httpx.Response(200, json=secret)
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports/refresh")
    client.post("/api/v1/pcadmin/ports/refresh")
    client.post(f"/api/v1/pcadmin/machines/{MACHINE_ID}/firewall/refresh")
    client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/ports", params={"q": "СекретныйПроцесс"})
    client.get("/api/v1/pcadmin/ports/search", params={"port": 3389})
    client.get(f"/api/v1/pcadmin/machines/{MACHINE_ID}/firewall", params={"q": "СекретныйПроцесс"})
    client.post(CLOSE_URL, json=CLOSE_BODY)
    client.post(
        CLOSE_URL,
        json={"protocol": "tcp", "port": 8080, "expected_process": "СекретныйПроцесс", "action": "stop_process"},
    )
    client.post(START_URL, json={"service_name": "TermService"})
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE 'pcadmin_%' ORDER BY id"
    ).fetchall()
    assert [tuple(r) for r in rows] == [
        ("ivan.petrov", "pcadmin_ports_refresh", MACHINE_ID, ""),
        ("ivan.petrov", "pcadmin_ports_refresh_all", "", ""),
        ("ivan.petrov", "pcadmin_firewall_refresh", MACHINE_ID, ""),
        ("ivan.petrov", "pcadmin_port_close", MACHINE_ID, "tcp/3389 stop_service TermService"),
        ("ivan.petrov", "pcadmin_port_close", MACHINE_ID, "tcp/8080 stop_process"),
        ("ivan.petrov", "pcadmin_service_start", MACHINE_ID, "start TermService"),
    ]
    blob = " ".join(str(c) for r in rows for c in r)
    assert "СекретныйПроцесс" not in blob and "10.55.66.77" not in blob and PC_TOKEN not in blob


def test_slow_operations_use_longer_timeout() -> None:
    seen: dict[str, Any] = {}

    def handler(request: httpx.Request) -> httpx.Response:
        seen[request.url.path] = request.extensions.get("timeout")
        return httpx.Response(200, json={})

    http = httpx.Client(transport=httpx.MockTransport(handler), base_url="http://pc-admin:8087", timeout=5.0)
    adapter = PcAdminAdapter("http://pc-admin:8087", PC_TOKEN, client=http)
    adapter.request("GET", "/v1/info")
    adapter.request("POST", "/v1/machines/x/ports/close", json={}, idempotency_action="port-close", timeout=130.0)
    assert seen["/v1/info"]["read"] == 5.0
    assert seen["/v1/machines/x/ports/close"]["read"] == 130.0


def test_ui_has_ports_and_firewall_blocks() -> None:
    from panel import main as panel_main

    ui = (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")
    for needle in (
        'data-pv="pports"',
        'id="v-pports"',
        'id="pc-ports-block"',
        'id="pc-fw-block"',
        "/api/v1/pcadmin/ports/search",
        "/ports/refresh",
        "/ports/close",
        "/services/start",
        "/firewall",
        "Обновить порты",
        "Закрыть порт",
        "только просмотр",
    ):
        assert needle in ui, needle
