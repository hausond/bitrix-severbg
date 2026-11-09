"""test_pc_admin_onec.py — вкладка «1С» раздела «Администрирование ПК» (шаг 10.16a): проксирование
GET /api/v1/pcadmin/onec, /onec/machines и POST /onec/check, роли, заголовки X-Actor и Idempotency-Key, аудит панели,
ошибки pc-admin, проверка параметров и блоки интерфейса (ui.html)."""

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

from panel.adapters.pc_admin import PcAdminAdapter
from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

BASE = "/api/v1/pcadmin"
INFO: dict[str, Any] = {
    "configured": True,
    "check_interval_seconds": 3600,
    "auto_check_paused_reason": None,
    "reference": {
        "version": "8.3.27.2342",
        "source_rel_path": "setuptc64_8_3_27_2342.rar",
        "source_kind": "file",
        "detected_at": "2026-11-09T08:00:00Z",
        "previous_version": None,
        "checked_at": "2026-11-09T09:00:00Z",
        "stale": False,
        "error_code": None,
    },
    "summary": {"total": 3, "current": 1, "outdated": 1, "ahead": 0, "no_data": 1, "none": 4},
}
MACHINES: dict[str, Any] = {
    "items": [
        {
            "id": "0192c3a4-5b6c-7d8e-9f00-112233445566",
            "name": "PC-1",
            "ip": "11.100.22.10",
            "group": None,
            "online": True,
            "installed": [{"version": "8.3.9.2033", "arch": 64}],
            "status": "outdated",
            "status_reason": "",
            "software_collected_at": "2026-11-09T08:30:00Z",
        }
    ],
    "next_cursor": None,
}


def test_onec_info_proxies_to_pc_admin(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("GET", "/v1/onec")] = httpx.Response(200, json=INFO)
    resp = client.get(f"{BASE}/onec")
    assert resp.status_code == 200 and resp.json() == INFO
    req = upstream.requests[-1]
    assert req.method == "GET" and req.url.path == "/v1/onec"
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    assert "idempotency-key" not in req.headers
    # Чтение сведений в аудит панели не пишется.
    assert store.db.execute("SELECT count(*) FROM audit_log WHERE action LIKE 'pcadmin_onec%'").fetchone()[0] == 0


def test_onec_machines_params(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/onec/machines")] = httpx.Response(200, json=MACHINES)
    resp = client.get(
        f"{BASE}/onec/machines",
        params={"status": "outdated", "group": "Бухгалтерия", "q": "pc-", "include_none": "true", "limit": 9999},
    )
    assert resp.status_code == 200 and resp.json() == MACHINES
    got = dict(upstream.requests[-1].url.params)
    assert got == {
        "status": "outdated",
        "group": "Бухгалтерия",
        "q": "pc-",
        "include_none": "true",
        "limit": "500",
    }
    # Без параметров — только лимит; машины без 1С по умолчанию не запрашиваются.
    client.get(f"{BASE}/onec/machines")
    assert dict(upstream.requests[-1].url.params) == {"limit": "500"}


def test_onec_machines_rejects_unknown_status(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.get(f"{BASE}/onec/machines", params={"status": "bogus"})
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


def test_onec_check_headers_and_audit(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    answer = {"ok": True, "error_code": None, "reference": INFO["reference"]}
    upstream.responses[("POST", "/v1/onec/check")] = httpx.Response(200, json=answer)
    resp = client.post(f"{BASE}/onec/check")
    assert resp.status_code == 200 and resp.json() == answer
    req = upstream.requests[-1]
    assert req.method == "POST" and req.url.path == "/v1/onec/check"
    assert req.headers["x-actor"] == "ivan.petrov"
    assert re.fullmatch(r"panel:pcadmin:onec-check:[0-9a-f]{32}", req.headers["idempotency-key"])
    rows = store.db.execute(
        "SELECT user_login, role, action, resource_id, details FROM audit_log WHERE action = 'pcadmin_onec_check'"
    ).fetchall()
    assert [tuple(r) for r in rows] == [("ivan.petrov", "pc_admin", "pcadmin_onec_check", "", "")]
    # Второе нажатие — отдельная операция с другим ключом.
    client.post(f"{BASE}/onec/check")
    assert upstream.requests[-1].headers["idempotency-key"] != req.headers["idempotency-key"]


def test_onec_check_not_configured_is_passed_through(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", "/v1/onec/check")] = problem(409, "conflict", "не заданы настройки обменки")
    resp = client.post(f"{BASE}/onec/check")
    assert resp.status_code == 409 and resp.json()["code"] == "conflict"


def test_onec_upstream_unavailable_is_502(env: Env) -> None:  # noqa: F811
    client, _, _, _ = env
    login(client, "testadmin", "example-password")

    def boom(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("down", request=request)

    app: Any = client.app
    app.state.pc_admin = PcAdminAdapter(
        "http://pc-admin:8087",
        PC_TOKEN,
        client=httpx.Client(transport=httpx.MockTransport(boom), base_url="http://pc-admin:8087"),
    )
    resp = client.get(f"{BASE}/onec")
    assert resp.status_code == 502 and resp.json()["code"] == "upstream_unavailable"


def test_onec_operator_and_anonymous_forbidden(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    assert client.get(f"{BASE}/onec").status_code == 401
    login(client, "testoperator", "example-operator-password")
    for method, path in [("get", "/onec"), ("get", "/onec/machines"), ("post", "/onec/check")]:
        assert getattr(client, method)(BASE + path).status_code == 403, path
    assert upstream.requests == []


# --- интерфейс -------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_onec_tab() -> None:
    ui = _ui()
    # Название вкладки — с кириллической «С» (U+0421), не с латинской C.
    assert 'data-pv="ponec" onclick="pgo(\'ponec\')">1С</button>' in ui
    for needle in (
        'id="v-ponec"',
        'id="ocKpi"',
        'id="ocRef"',
        'id="ocStatus"',
        'id="ocGroup"',
        'id="ocQuery"',
        'id="ocNone"',
        "показать машины без 1С",
        "Проверить обменку сейчас",
        "Обновить списки ПО на всех машинах",
        "Обновление версий — в следующем обновлении",
        "/api/v1/pcadmin/onec/machines",
        "/api/v1/pcadmin/onec/check",
        "/api/v1/pcadmin/onec'",
        "Актуальная",
        "Устарела",
        "Новее эталона",
        "Нет данных",
        "Автопроверки остановлены",
        "if(v==='ponec')ocLoad();",
    ):
        assert needle in ui, needle


def test_ui_onec_values_are_escaped() -> None:
    """Значения из ответа сервиса (имена, версии, источник, коды) в разметку попадают только через esc()."""
    ui = _ui()
    start = ui.index("function ocRenderInfo()")
    info = ui[start : ui.index("function ocSetStatus", start)]
    for expr in ("esc(r.version)", "esc(r.source_rel_path)", "esc(pcTime(r.checked_at))", "esc(r.previous_version)"):
        assert expr in info, expr
    load = ui[ui.index("async function ocLoad()") : ui.index("async function ocCheck")]
    for expr in ("esc(m.name)", "esc(m.ip)", "esc(m.group||'—')", "esc(v.version)", "esc(s[1])"):
        assert expr in load, expr
    assert "${m.name}" not in load and "${m.ip}" not in load


@pytest.mark.parametrize("old", ["Проверить обменку", "ocCheck"])
def test_ui_onec_does_not_call_update(old: str) -> None:
    """Вкладка только читает: вызова обновления версий в интерфейсе нет."""
    ui = _ui()
    assert old in ui
    assert "/onec/update" not in ui
