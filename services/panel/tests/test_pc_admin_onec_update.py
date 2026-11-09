"""test_pc_admin_onec_update.py — обновление платформы 1С на машине (шаг 10.16b): проксирование
POST/GET /api/v1/pcadmin/machines/{id}/onec/update, GET …/onec/preflight, GET /onec/updates, роли, заголовки X-Actor
и Idempotency-Key, аудит панели, коды отказов pc-admin, проверка тела и блоки интерфейса (ui.html)."""

from __future__ import annotations

import json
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

BASE = "/api/v1/pcadmin"
MID = "0192c3a4-5b6c-7d8e-9f00-112233445566"
UPD = f"/v1/machines/{MID}/onec/update"
JOB: dict[str, Any] = {
    "id": "a" * 32,
    "machine_id": MID,
    "version": "8.3.27.2342",
    "mode": "install",
    "state": "queued",
    "phase": "queued",
    "created_at": "2026-11-09T09:00:00Z",
    "started_at": None,
    "finished_at": None,
    "exit_code": None,
    "error_code": None,
    "warning": None,
    "reboot_required": False,
    "verified": None,
    "actor": "ivan.petrov",
}


def test_update_accepted_headers_body_and_audit(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("POST", UPD)] = httpx.Response(202, json=JOB)
    resp = client.post(f"{BASE}/machines/{MID}/onec/update", json={})
    assert resp.status_code == 202 and resp.json() == JOB
    req = upstream.requests[-1]
    assert req.method == "POST" and req.url.path == UPD
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    assert re.fullmatch(r"panel:pcadmin:onec-update:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert json.loads(req.content) == {"stage_only": False}
    rows = store.db.execute(
        "SELECT user_login, role, action, resource_id, details FROM audit_log WHERE action = 'pcadmin_onec_update'"
    ).fetchall()
    assert [tuple(r) for r in rows] == [("ivan.petrov", "pc_admin", "pcadmin_onec_update", MID, "install")]
    # Каждое нажатие — отдельная операция с другим ключом.
    client.post(f"{BASE}/machines/{MID}/onec/update", json={})
    assert upstream.requests[-1].headers["idempotency-key"] != req.headers["idempotency-key"]


def test_update_stage_only_and_already_current(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", UPD)] = httpx.Response(202, json={**JOB, "mode": "stage_only"})
    resp = client.post(f"{BASE}/machines/{MID}/onec/update", json={"stage_only": True})
    assert resp.status_code == 202 and json.loads(upstream.requests[-1].content) == {"stage_only": True}
    details = store.db.execute("SELECT details FROM audit_log WHERE action = 'pcadmin_onec_update'").fetchone()[0]
    assert details == "stage_only"
    # Эталонная платформа уже стоит: pc-admin отвечает 200 без задачи — панель тоже 200.
    current = {"status": "already_current", "version": "8.3.27.2342"}
    upstream.responses[("POST", UPD)] = httpx.Response(200, json=current)
    resp = client.post(f"{BASE}/machines/{MID}/onec/update", json={})
    assert resp.status_code == 200 and resp.json() == current


@pytest.mark.parametrize(
    "body",
    [
        {"version": "8.3.1.1"},
        {"stage_only": True, "source": "evil"},
        {"url": "http://evil.example/x.msi"},
        {"user": "u", "password": "p"},
        {"stage_only": "yes"},
        {"stage_only": 1},
    ],
)
def test_update_rejects_extra_fields_and_bad_types(env: Env, body: dict[str, Any]) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.post(f"{BASE}/machines/{MID}/onec/update", json=body)
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []
    assert store.db.execute("SELECT count(*) FROM audit_log WHERE action = 'pcadmin_onec_update'").fetchone()[0] == 0


def test_update_requires_body_and_valid_machine_id(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert client.post(f"{BASE}/machines/{MID}/onec/update").status_code == 400
    resp = client.post(f"{BASE}/machines/not-a-uuid/onec/update", json={})
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


@pytest.mark.parametrize(
    ("status", "code"),
    [
        (403, "forbidden_by_guard"),
        (404, "machine_not_found"),
        (409, "application_running"),
        (409, "update_in_progress"),
        (409, "manifest_not_ready"),
        (502, "ssh_unreachable"),
        (504, "outcome_unknown"),
    ],
)
def test_update_upstream_problems_keep_status_and_code(env: Env, status: int, code: str) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", UPD)] = problem(status, code, "причина")
    resp = client.post(f"{BASE}/machines/{MID}/onec/update", json={})
    assert resp.status_code == status and resp.json()["code"] == code


def test_preflight_and_update_state_are_read_only_proxies(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    pre = {"machine_id": MID, "version": "8.3.27.2342", "ready": True, "already_current": False, "checks": []}
    upstream.responses[("GET", f"/v1/machines/{MID}/onec/preflight")] = httpx.Response(200, json=pre)
    resp = client.get(f"{BASE}/machines/{MID}/onec/preflight")
    assert resp.status_code == 200 and resp.json() == pre
    req = upstream.requests[-1]
    assert req.method == "GET" and "idempotency-key" not in req.headers and req.headers["x-actor"] == "ivan.petrov"
    upstream.responses[("GET", UPD)] = httpx.Response(200, json=JOB)
    resp = client.get(f"{BASE}/machines/{MID}/onec/update")
    assert resp.status_code == 200 and resp.json() == JOB
    # Чтение в аудит панели не пишется.
    assert store.db.execute("SELECT count(*) FROM audit_log WHERE action LIKE 'pcadmin_onec%'").fetchone()[0] == 0
    # Неверный идентификатор машины не доходит до сервиса.
    n = len(upstream.requests)
    assert client.get(f"{BASE}/machines/zzz/onec/preflight").status_code == 400
    assert client.get(f"{BASE}/machines/zzz/onec/update").status_code == 400
    assert len(upstream.requests) == n


def test_updates_list_params_and_validation(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    page = {"items": [JOB], "next_cursor": None}
    upstream.responses[("GET", "/v1/onec/updates")] = httpx.Response(200, json=page)
    resp = client.get(f"{BASE}/onec/updates", params={"state": "running", "limit": 9999, "cursor": "abc"})
    assert resp.status_code == 200 and resp.json() == page
    assert dict(upstream.requests[-1].url.params) == {"state": "running", "limit": "500", "cursor": "abc"}
    client.get(f"{BASE}/onec/updates")
    assert dict(upstream.requests[-1].url.params) == {"limit": "50"}
    n = len(upstream.requests)
    bad = client.get(f"{BASE}/onec/updates", params={"state": "bogus"})
    assert bad.status_code == 400 and bad.json()["code"] == "validation_failed"
    assert len(upstream.requests) == n


def test_update_routes_for_operator_and_anonymous(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    calls: list[tuple[str, str, dict[str, Any] | None]] = [
        ("get", f"/machines/{MID}/onec/preflight", None),
        ("get", f"/machines/{MID}/onec/update", None),
        ("post", f"/machines/{MID}/onec/update", {}),
        ("get", "/onec/updates", None),
    ]
    for method, path, body in calls:
        kw: dict[str, Any] = {} if body is None else {"json": body}
        assert getattr(client, method)(BASE + path, **kw).status_code == 401, path
    login(client, "testoperator", "example-operator-password")
    for method, path, body in calls:
        kw = {} if body is None else {"json": body}
        assert getattr(client, method)(BASE + path, **kw).status_code == 403, path
    assert upstream.requests == []


# --- интерфейс -------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_update_blocks() -> None:
    ui = _ui()
    for needle in (
        'id="ocBanner"',
        '<th style="width:130px">Действие</th>',
        "function ocUpdateOpen(id)",
        "async function ocUpdateStart(id,stageOnly,btn)",
        "/onec/preflight'",
        "/onec/update'",
        "stage_only:!!stageOnly",
        "режим записи выключен",
        "Только скопировать дистрибутив",
        "Исход обновления неясен",
        "Режим записи сервиса — off: действие будет отклонено.",
        "ocSchedulePoll(items)",
    ):
        assert needle in ui, needle


def test_ui_update_does_not_send_version_or_credentials() -> None:
    """Из браузера уходит только stage_only: версии, путей и учётных данных в запросе нет."""
    ui = _ui()
    start = ui.index("async function ocUpdateStart(")
    body = ui[start : ui.index("\n}\n", start)]
    assert "JSON.stringify({stage_only:!!stageOnly})" in body
    for word in ("version", "password", "login", "url"):
        assert word not in body, word


def test_ui_update_values_are_escaped() -> None:
    """Значения из ответа сервиса в разметку обновления попадают только через esc()."""
    ui = _ui()
    start = ui.index("/* ---- 1С: обновление платформы")
    block = ui[start : ui.index("/* ---- порты: поиск по всем машинам", start)]
    for expr in (
        "esc(j.version)",
        "esc(OC_JOB_PHASE[j.phase]||j.phase)",
        "esc(m.name)",
        "esc(pf.version||'—')",
        "esc(c.detail)",
        "esc(man.version)",
    ):
        assert expr in block, expr
    assert "${" not in block, "в блоке обновления нет шаблонных подстановок без esc()"
