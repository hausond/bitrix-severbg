"""test_pc_admin_router_write.py — запись на роутеры (шаг 10.19b/c): роли, проксирование в pc-admin, ключи
идемпотентности, проверка входных данных до pc-admin, аудит без значений запроса, отказы защиты записи."""

# ruff: noqa: F811
from __future__ import annotations

import json
import re
import uuid
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient
from test_pc_admin import PC_TOKEN, Upstream, env, login  # noqa: F401  (env — фикстура pytest)
from test_pc_admin_routers import OTHER_ID, ROUTER_ID, send

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

# Выдуманные значения: в аудит панели попадать не должны.
LEASE = {"action": "add", "address": "192.0.2.77", "mac_address": "AA:BB:CC:DD:EE:77", "server": "dhcp-example"}
NAT = {"action": "add", "protocol": "tcp", "dst_port": "18080", "to_address": "192.0.2.78", "to_port": 80}
SECRETS = ("192.0.2.77", "AA:BB:CC:DD:EE:77", "dhcp-example", "192.0.2.78", "18080")

OPEN: list[tuple[str, str, dict[str, Any] | None]] = [  # доступны ролям pc_admin и admin
    (
        "post",
        f"/routers/{ROUTER_ID}/dhcp/lease-action",
        {"action": "make_static", "address": "192.0.2.77", "mac_address": "AA:BB:CC:DD:EE:77"},
    ),
    ("post", f"/routers/{ROUTER_ID}/nat/forward", NAT),
    ("get", f"/routers/{ROUTER_ID}/nat/owned", None),
    (
        "post",
        f"/routers/{ROUTER_ID}/firewall/filter",
        {"action": "add", "chain": "input", "rule_action": "accept", "protocol": "tcp", "dst_port": "8080"},
    ),
    ("get", f"/routers/{ROUTER_ID}/firewall/rules", None),
    (
        "post",
        f"/routers/{ROUTER_ID}/firewall/address-list",
        {"action": "add", "list": "blocklist", "address": "192.0.2.10"},
    ),
    ("get", f"/routers/{ROUTER_ID}/firewall/address-list", None),
    ("post", f"/routers/{ROUTER_ID}/clients/comment", {"mac": "AA:BB:CC:DD:EE:77", "comment": "Кв. 15"}),
    ("post", f"/routers/{ROUTER_ID}/services/disable", {"services": ["telnet", "ftp"]}),
    ("post", f"/routers/{ROUTER_ID}/access/install", None),
    ("post", "/routers/access/install", {"ids": [ROUTER_ID, OTHER_ID]}),
    ("get", "/routers/access/install", None),
]
ADMIN_ONLY: list[tuple[str, str, dict[str, Any] | None]] = [
    ("post", f"/routers/{ROUTER_ID}/access/restrict-ssh", {"confirm": "restrict-ssh"}),
    ("post", f"/routers/{ROUTER_ID}/access/restrict-ssh/confirm", None),
]


def _up_path(path: str) -> str:
    return "/v1" + path


# --- роли -------------------------------------------------------------------------------------------------
@pytest.mark.parametrize(("method", "path", "body"), OPEN + ADMIN_ONLY)
def test_requires_login(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path, body).status_code == 401
    assert upstream.requests == []


@pytest.mark.parametrize(("method", "path", "body"), OPEN + ADMIN_ONLY)
def test_operator_forbidden(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    assert send(client, method, path, body).status_code == 403
    assert upstream.requests == []


@pytest.mark.parametrize(
    ("user", "password"), [("testadmin", "example-password"), ("ivan.petrov", "example-pcadmin-password")]
)
@pytest.mark.parametrize(("method", "path", "body"), OPEN)
def test_admin_and_pc_admin_may_write(
    env: Env, user: str, password: str, method: str, path: str, body: dict[str, Any] | None
) -> None:
    client, _, upstream, _ = env
    login(client, user, password)
    resp = send(client, method, path, body)
    assert resp.status_code in (200, 202), resp.text
    assert upstream.requests[-1].url.path == _up_path(path)


@pytest.mark.parametrize(("method", "path", "body"), ADMIN_ONLY)
def test_restrict_ssh_is_admin_only(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    resp = send(client, method, path, body)
    assert resp.status_code == 403
    assert upstream.requests == []
    login(client, "testadmin", "example-password")
    assert send(client, method, path, body).status_code == 200
    assert upstream.requests[-1].url.path == _up_path(path)


def test_batch_route_is_not_shadowed_by_router_id(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert send(client, "get", "/routers/access/install").status_code == 200
    assert upstream.requests[-1].url.path == "/v1/routers/access/install"


# --- заголовки, тела, ключи --------------------------------------------------------------------------------
def test_headers_body_and_unique_idempotency_keys(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    body = {"action": "make_static", "address": "192.0.2.77", "mac_address": "AA:BB:CC:DD:EE:77", "dry_run": True}
    send(client, "post", f"/routers/{ROUTER_ID}/dhcp/lease-action", body)
    req = upstream.requests[-1]
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    key = req.headers["idempotency-key"]
    assert key.startswith("panel:pcadmin:router-dhcp-lease:") and re.match(r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$", key)
    uuid.UUID(req.headers["x-request-id"])
    assert json.loads(req.content) == body
    send(client, "post", f"/routers/{ROUTER_ID}/dhcp/lease-action", body)
    assert upstream.requests[-1].headers["idempotency-key"] != key  # каждое нажатие — отдельная операция

    send(client, "post", f"/routers/{ROUTER_ID}/nat/forward", NAT)
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:pcadmin:router-nat-forward:")
    assert json.loads(upstream.requests[-1].content) == {**NAT, "dry_run": False}
    send(client, "post", f"/routers/{ROUTER_ID}/services/disable", {"services": ["api"]})
    assert json.loads(upstream.requests[-1].content) == {"services": ["api"], "dry_run": False}
    send(client, "post", "/routers/access/install", {"ids": [ROUTER_ID]})
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:pcadmin:routers-install-access-bulk:")
    login(client, "testadmin", "example-password")
    send(client, "post", f"/routers/{ROUTER_ID}/access/restrict-ssh", {"confirm": "restrict-ssh", "dry_run": True})
    assert json.loads(upstream.requests[-1].content) == {"confirm": "restrict-ssh", "dry_run": True}
    assert upstream.requests[-1].headers["idempotency-key"].startswith("panel:pcadmin:router-restrict-ssh:")
    assert upstream.requests[-1].headers["x-actor"] == "testadmin"


def test_patch_read_only_is_proxied_and_audited_with_value(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    assert send(client, "patch", f"/routers/{ROUTER_ID}", {"read_only": False}).status_code == 200
    assert json.loads(upstream.requests[-1].content) == {"read_only": False}
    entries = [e for e in store.list_audit(20) if e["action"] == "pcadmin_router_update"]
    assert entries and entries[0]["details"] == "выполнено; read_only=нет"
    before = len(upstream.requests)
    assert send(client, "patch", f"/routers/{ROUTER_ID}", {"read_only": "no"}).status_code == 400
    assert len(upstream.requests) == before  # нестрогое значение флага до pc-admin не доходит
    assert send(client, "patch", f"/routers/{ROUTER_ID}", {"name": "Новое название"}).status_code == 200
    details = {e["details"] for e in store.list_audit(20) if e["action"] == "pcadmin_router_update"}
    assert details == {"выполнено; read_only=нет", "выполнено"}


def test_owned_nat_list_is_proxied(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    rule = {
        "label": "pcadmin:1a2b3c4d",
        "chain": "dstnat",
        "action": "dst-nat",
        "protocol": "tcp",
        "dst_port": "8080",
        "to_addresses": "192.0.2.9",
        "to_ports": "80",
        "in_interface": "",
        "disabled": False,
    }
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/nat/owned")] = httpx.Response(
        200, json={"rules": [rule], "error_code": None}
    )
    resp = send(client, "get", f"/routers/{ROUTER_ID}/nat/owned")
    assert resp.status_code == 200
    assert upstream.requests[-1].url.path == f"/v1/routers/{ROUTER_ID}/nat/owned"
    assert upstream.requests[-1].headers["x-actor"] == "ivan.petrov"
    assert resp.json()["rules"][0]["label"] == "pcadmin:1a2b3c4d"


def test_firewall_rule_and_address_list_proxied(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    body = {"action": "add", "chain": "input", "rule_action": "accept", "protocol": "tcp", "dst_port": "8080"}
    send(client, "post", f"/routers/{ROUTER_ID}/firewall/filter", body)
    req = upstream.requests[-1]
    assert req.url.path == f"/v1/routers/{ROUTER_ID}/firewall/filter"
    assert json.loads(req.content) == {**body, "dry_run": False}
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:router-filter-rule:")
    send(
        client,
        "post",
        f"/routers/{ROUTER_ID}/firewall/address-list",
        {"action": "add", "list": "blocklist", "address": "192.0.2.10"},
    )
    assert json.loads(upstream.requests[-1].content) == {
        "action": "add",
        "list": "blocklist",
        "address": "192.0.2.10",
        "dry_run": False,
    }
    resp = send(client, "get", f"/routers/{ROUTER_ID}/firewall/address-list?list=blocklist")
    assert resp.status_code == 200
    assert upstream.requests[-1].url.path == f"/v1/routers/{ROUTER_ID}/firewall/address-list"
    assert upstream.requests[-1].url.params["list"] == "blocklist"


# --- проверка входных данных ----------------------------------------------------------------------------------
@pytest.mark.parametrize(
    ("path", "body"),
    [
        (f"/routers/{ROUTER_ID}/dhcp/lease-action", {"action": "wipe"}),
        (f"/routers/{ROUTER_ID}/dhcp/lease-action", {"action": "delete", "address": "192.0.2." + "1" * 20}),
        (f"/routers/{ROUTER_ID}/dhcp/lease-action", {"action": "delete", "extra": 1}),
        (f"/routers/{ROUTER_ID}/dhcp/lease-action", {"action": "delete", "dry_run": "yes"}),
        (f"/routers/{ROUTER_ID}/nat/forward", {"action": "add", "protocol": "icmp"}),
        (f"/routers/{ROUTER_ID}/nat/forward", {"action": "add", "to_port": 70000}),
        (f"/routers/{ROUTER_ID}/nat/forward", {"action": "add", "dst_port": "1" * 30}),
        (f"/routers/{ROUTER_ID}/services/disable", {"services": []}),
        (f"/routers/{ROUTER_ID}/services/disable", {"services": ["ssh"]}),
        (f"/routers/{ROUTER_ID}/services/disable", {"services": ["winbox"]}),
        (f"/routers/{ROUTER_ID}/services/disable", {"services": ["telnet"] * 6}),
        ("/routers/access/install", {"ids": []}),
        ("/routers/access/install", {"ids": ["not-a-uuid"]}),
        ("/routers/access/install", {"ids": [ROUTER_ID, ROUTER_ID]}),
        ("/routers/access/install", {"ids": [str(uuid.uuid4()) for _ in range(11)]}),
        ("/routers/access/install", {"ids": [ROUTER_ID], "all": True}),
        (
            "/routers/not-a-uuid/dhcp/lease-action",
            {"action": "delete", "address": "192.0.2.10", "mac_address": "AA:BB:CC:DD:EE:01"},
        ),
        ("/routers/not-a-uuid/nat/forward", NAT),
        ("/routers/not-a-uuid/services/disable", {"services": ["ftp"]}),
        ("/routers/not-a-uuid/access/install", None),
    ],
)
def test_invalid_requests_do_not_reach_pc_admin(env: Env, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, "post", path, body)
    assert resp.status_code in (400, 404, 422), resp.text
    assert upstream.requests == []


@pytest.mark.parametrize(
    "body",
    [{"confirm": "yes"}, {"confirm": ""}, {"confirm": "RESTRICT-SSH"}, {"confirm": "restrict-ssh", "extra": 1}, {}],
)
def test_restrict_needs_confirm_word(env: Env, body: dict[str, Any]) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, "post", f"/routers/{ROUTER_ID}/access/restrict-ssh", body)
    assert resp.status_code in (400, 422), resp.text
    assert upstream.requests == []


# --- аудит без значений ---------------------------------------------------------------------------------------
def test_audit_has_no_request_values(env: Env) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/dhcp/lease-action")] = httpx.Response(
        200, json={"status": "applied", "object_id": "*2B", "router": {}}
    )
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/nat/forward")] = httpx.Response(
        200, json={"status": "already_applied", "router": {}}
    )
    login(client, "ivan.petrov", "example-pcadmin-password")
    send(client, "post", f"/routers/{ROUTER_ID}/dhcp/lease-action", LEASE)
    send(client, "post", f"/routers/{ROUTER_ID}/nat/forward", NAT)
    send(client, "post", f"/routers/{ROUTER_ID}/services/disable", {"services": ["telnet", "ftp"], "dry_run": True})
    send(client, "post", f"/routers/{ROUTER_ID}/access/install")
    send(client, "post", "/routers/access/install", {"ids": [ROUTER_ID]})
    entries = store.list_audit(100)
    by_action = {e["action"]: e for e in entries}
    assert by_action["pcadmin_router_dhcp_lease"]["details"] == "add; итог applied"
    assert by_action["pcadmin_router_nat_forward"]["details"] == "add; итог already_applied"
    assert by_action["pcadmin_router_services_disable"]["details"] == "сервисов 2; пробный прогон; итог "
    assert by_action["pcadmin_router_install_access"]["resource_id"] == ROUTER_ID
    assert by_action["pcadmin_routers_install_access_bulk"]["details"] == "выбрано 1, принято 0"
    blob = json.dumps(entries, ensure_ascii=False)
    for leak in SECRETS:
        assert leak not in blob


@pytest.mark.parametrize(
    ("status", "code"),
    [
        (403, "forbidden_by_guard"),
        (409, "write_refused_not_found"),
        (429, "too_soon"),
        (502, "verify_failed"),
        (502, "snapshot_failed"),
        (503, "router_keys_not_configured"),
        (504, "outcome_unknown"),
    ],
)
def test_pc_admin_errors_are_relayed_and_audited(env: Env, status: int, code: str) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/dhcp/lease-action")] = httpx.Response(
        status, json={"code": code, "title": "t", "detail": "d"}, headers={"Retry-After": "30"} if status == 429 else {}
    )
    login(client, "testadmin", "example-password")
    resp = send(client, "post", f"/routers/{ROUTER_ID}/dhcp/lease-action", LEASE)
    assert resp.status_code == status and resp.json()["code"] == code
    entry = next(e for e in store.list_audit(20) if e["action"] == "pcadmin_router_dhcp_lease")
    assert entry["details"] == f"add; отказ {code}"


# --- блоки интерфейса -----------------------------------------------------------------------------------------
def _ui() -> str:
    from pathlib import Path

    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_write_tab_and_controls() -> None:
    ui = _ui()
    for needle in (
        "['write','Запись']",
        "rcViewWrite",
        "/dhcp/lease-action",
        "/nat/forward",
        "/services/disable",
        "/access/install",
        "/access/restrict-ssh",
        "/access/restrict-ssh/confirm",
        "read_only",
        "pc-rt-install-sel",
        "pc-rt-ibatch",
        "restrict-ssh",
        "Пробный прогон",
        "Подтвердить ограничение",
        "install_failed",
    ):
        assert needle in ui, needle


def test_ui_write_block_renders_values_as_text() -> None:
    ui = _ui()
    block = ui[ui.index("/* ---- запись на роутеры (шаг 10.19b/c)") : ui.index("// --- конец Микротики")]
    assert "innerHTML" not in block and "outerHTML" not in block and "insertAdjacentHTML" not in block
    assert "onclick=" not in block and "localStorage" not in block and "sessionStorage" not in block


def test_ui_key_access_keeps_read_buttons_enabled() -> None:
    """После установки доступа по ключу пароль администратора в реестре стёрт: кнопки чтения не должны гаснуть."""
    ui = _ui()
    assert ui.count("r.password_state!=='set'&&r.access_mode!=='key'") == 2
    assert "r.password_state!=='set';" not in ui


# --- название устройства (comment аренды DHCP) -------------------------------------------------------------------
def test_client_comment_is_proxied_and_audited_without_values(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    body = {"mac": "AA:BB:CC:DD:EE:77", "comment": "Кв. 15 Подъезд 2"}
    assert send(client, "post", f"/routers/{ROUTER_ID}/clients/comment", body).status_code == 200
    req = upstream.requests[-1]
    assert req.url.path == f"/v1/routers/{ROUTER_ID}/clients/comment"
    assert json.loads(req.content) == {**body, "dry_run": False}
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:router-client-comment:")
    assert req.headers["x-actor"] == "ivan.petrov"
    entries = [e for e in store.list_audit(20) if e["action"] == "pcadmin_router_client_comment"]
    assert len(entries) == 1 and entries[0]["details"].startswith("название; итог")
    dump = json.dumps(store.list_audit(50), ensure_ascii=False)
    assert "AA:BB:CC:DD:EE:77" not in dump and "Кв. 15" not in dump  # ни MAC, ни название в аудит не попадают
    send(client, "post", f"/routers/{ROUTER_ID}/clients/comment", body)
    assert upstream.requests[-1].headers["idempotency-key"] != req.headers["idempotency-key"]


@pytest.mark.parametrize(
    "body",
    [
        {"mac": "AA:BB:CC:DD:EE:77"},  # нет названия
        {"mac": "AA:BB:CC:DD:EE:77", "comment": "x" * 401},
        {"mac": "AA:BB:CC:DD:EE:77" + "0", "comment": "x"},
        {"mac": "AA:BB:CC:DD:EE:77", "comment": "x", "dry_run": "yes"},
        {"mac": "AA:BB:CC:DD:EE:77", "comment": "x", "лишнее": 1},
    ],
)
def test_client_comment_rejects_bad_input_before_pc_admin(env: Env, body: dict[str, Any]) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    assert send(client, "post", f"/routers/{ROUTER_ID}/clients/comment", body).status_code == 400
    assert upstream.requests == []
