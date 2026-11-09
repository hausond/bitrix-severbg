"""test_pc_admin_poll.py — автоопрос машин в разделе «Администрирование ПК» (шаг 10.15): проксирование
GET/PUT /api/v1/pcadmin/poll, роли, заголовки X-Actor и Idempotency-Key, аудит панели, ошибки pc-admin, поля
свежести данных в списке машин и блоки интерфейса (ui.html)."""

from __future__ import annotations

import re
from pathlib import Path
from typing import Any

import httpx
import pytest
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

POLL_URL = "/api/v1/pcadmin/poll"
POLLING: dict[str, Any] = {
    "enabled": True,
    "runtime_enabled": True,
    "status_interval_seconds": 600,
    "ports_interval_seconds": 21600,
    "software_interval_seconds": 86400,
    "firewall_interval_seconds": 0,
    "concurrency": 3,
    "backoff_max_seconds": 3600,
    "last_tick_at": "2026-11-09T08:00:00Z",
    "paused_machines": 1,
}


def test_get_poll_proxies_to_pc_admin(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("GET", "/v1/poll")] = httpx.Response(200, json=POLLING)
    resp = client.get(POLL_URL)
    assert resp.status_code == 200 and resp.json() == POLLING
    req = upstream.requests[-1]
    assert req.method == "GET" and req.url.path == "/v1/poll"
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    assert "idempotency-key" not in req.headers


@pytest.mark.parametrize("enabled", [False, True])
def test_put_poll_headers_body_and_audit(env: Env, enabled: bool) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("PUT", "/v1/poll")] = httpx.Response(200, json={**POLLING, "runtime_enabled": enabled})
    resp = client.put(POLL_URL, json={"enabled": enabled})
    assert resp.status_code == 200 and resp.json()["runtime_enabled"] is enabled
    req = upstream.requests[-1]
    assert req.method == "PUT" and req.url.path == "/v1/poll"
    assert req.read() == b'{"enabled":' + (b"true" if enabled else b"false") + b"}"
    assert req.headers["x-actor"] == "ivan.petrov"
    assert re.fullmatch(r"panel:pcadmin:poll-toggle:[0-9a-f]{32}", req.headers["idempotency-key"])
    rows = store.db.execute(
        "SELECT user_login, role, action, resource_id, details FROM audit_log WHERE action = 'pcadmin_poll_toggle'"
    ).fetchall()
    assert [tuple(r) for r in rows] == [
        ("ivan.petrov", "pc_admin", "pcadmin_poll_toggle", "", "resume" if enabled else "pause")
    ]
    assert PC_TOKEN not in " ".join(str(c) for c in rows[0])


def test_each_toggle_has_own_idempotency_key(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    client.put(POLL_URL, json={"enabled": False})
    client.put(POLL_URL, json={"enabled": False})
    keys = [r.headers["idempotency-key"] for r in upstream.requests if r.method == "PUT"]
    assert len(keys) == 2 and keys[0] != keys[1]


def test_roles(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    # Не вошли — 401; оператор — 403: до pc-admin и до аудита запрос не доходит.
    assert client.get(POLL_URL).status_code == 401
    assert client.put(POLL_URL, json={"enabled": False}).status_code == 401
    login(client, "testoperator", "example-operator-password")
    assert client.get(POLL_URL).status_code == 403
    assert client.put(POLL_URL, json={"enabled": False}).status_code == 403
    assert upstream.requests == []
    assert store.db.execute("SELECT count(*) FROM audit_log WHERE action = 'pcadmin_poll_toggle'").fetchone()[0] == 0
    # admin и pc_admin допускаются.
    for user, password in [("testadmin", "example-password"), ("ivan.petrov", "example-pcadmin-password")]:
        c2 = TestClient(client.app)
        login(c2, user, password)
        assert c2.get(POLL_URL).status_code == 200
        assert c2.put(POLL_URL, json={"enabled": True}).status_code == 200


@pytest.mark.parametrize(
    "body",
    [{}, {"enabled": "yes"}, {"enabled": None}, {"enabled": True, "extra": 1}, {"enabled": 5}, []],
)
def test_put_body_is_validated(env: Env, body: Any) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    resp = client.put(POLL_URL, json=body)
    assert resp.status_code == 422 or resp.status_code == 400, resp.text
    assert upstream.requests == []
    assert store.db.execute("SELECT count(*) FROM audit_log WHERE action = 'pcadmin_poll_toggle'").fetchone()[0] == 0


def test_put_conflict_when_polling_disabled_by_settings(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("PUT", "/v1/poll")] = problem(409, "conflict", "автоопрос выключен настройкой сервиса")
    resp = client.put(POLL_URL, json={"enabled": True})
    assert resp.status_code == 409
    assert resp.json()["code"] == "conflict" and "настройк" in resp.json()["detail"]


def test_poll_upstream_unavailable(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")

    def boom(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("нет связи")

    client.app.state.pc_admin._client = httpx.Client(  # type: ignore[attr-defined]
        transport=httpx.MockTransport(boom), base_url="http://pc-admin:8087"
    )
    resp = client.get(POLL_URL)
    assert resp.status_code == 502 and resp.json()["code"] == "upstream_unavailable"
    assert upstream.requests == []


def test_machine_freshness_fields_pass_through(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    machine = {
        "id": "0192c3a4-5b6c-7d8e-9f00-112233445566",
        "name": "PC-01",
        "online": False,
        "last_seen_at": "2026-11-09T07:00:00Z",
        "last_online_at": "2026-11-09T07:00:00Z",
        "status_attempted_at": "2026-11-09T08:00:00Z",
        "poll_paused_reason": "ssh_auth_failed",
    }
    upstream.responses[("GET", "/v1/machines")] = httpx.Response(200, json={"items": [machine], "next_cursor": None})
    resp = client.get("/api/v1/pcadmin/machines")
    assert resp.status_code == 200 and resp.json()["items"] == [machine]


# --- интерфейс -------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_poll_blocks() -> None:
    ui = _ui()
    for needle in (
        'id="pcPollBar"',
        'id="pcPollText"',
        'id="pcPollBtn"',
        "/api/v1/pcadmin/poll",
        "method:'PUT'",
        "pcPollToggle",
        "pcPollRender",
        "pcAutoReload",
        "visibilitychange",
        "document.visibilityState",
        "Автоопрос выключен настройками сервиса",
        "Приостановить автоопрос",
        "Возобновить автоопрос",
        "last_online_at",
        "status_attempted_at",
        "poll_paused_reason",
        "не отвечает ",
        "обновлено ",
        "автоопрос остановлен",
    ):
        assert needle in ui, needle


def test_ui_poll_values_are_not_inserted_as_html() -> None:
    """Строка автоопроса собирается через textContent; значения из ответа в innerHTML идут только через esc()."""
    ui = _ui()
    start = ui.index("function pcPollRender()")
    block = ui[start : ui.index("async function pcPollToggle", start)]
    assert "innerHTML" not in block
    assert block.count("textContent") >= 3
    fresh = ui[ui.index("function pcFresh(m)") : ui.index("async function pcRefreshOne")]
    assert "esc(pcAgo(" in fresh and "esc(pcTime(" in fresh
    # Причина паузы и подсказка в строке списка — только через esc().
    row = ui[ui.index("if(m.poll_paused_reason){") : ui.index("const ownPw=")]
    assert "esc(pwhy)" in row and "esc(PC_PAUSE_HINT" in row


def test_ui_auto_reload_does_not_touch_open_dialogs() -> None:
    ui = _ui()
    start = ui.index("function pcAutoReload()")
    block = ui[start : ui.index("setInterval(pcAutoReload", start)]
    assert "pcModal" in block and "style.display!=='none'" in block
    assert "visibilityState!=='visible'" in block
    assert "pcLoad(true)" in block
    # Фоновое перечитывание не показывает «загрузка…», не показывает окон с ошибками и не вызывает опрос по SSH.
    load = ui[ui.index("async function pcLoad(silent)") : ui.index("function pcPollRender()")]
    assert "!!silent" in load and "if(info&&!silent)" in load
    assert "/refresh" not in load
