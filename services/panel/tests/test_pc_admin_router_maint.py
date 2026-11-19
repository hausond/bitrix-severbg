"""test_pc_admin_router_maint.py — обслуживание роутеров (шаг 10.22): роли (admin — всё; pc_admin — проверка обновлений и
создание бэкапа), проксирование в pc-admin, ключи идемпотентности и X-Actor, проверка входных данных до pc-admin, аудит
без слова подтверждения и содержимого, потоковая отдача бэкапа с безопасным именем файла."""

# ruff: noqa: F811
from __future__ import annotations

import json
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient
from test_pc_admin import PC_TOKEN, Upstream, env, login  # noqa: F401  (env — фикстура pytest)
from test_pc_admin_routers import ROUTER_ID, send

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

# Выдуманные значения: в аудит панели попадать не должны.
OBJECT = "Объект example 7"
HEAVY = {"confirm": OBJECT, "fallback_access": True}
SECRETS = (OBJECT, "7.15.1", "binary-backup-example")

OPEN: list[tuple[str, str, dict[str, Any] | None]] = [  # pc_admin и admin
    ("get", "/routers/updates/status", None),
    ("get", f"/routers/{ROUTER_ID}/maintenance", None),
    ("post", f"/routers/{ROUTER_ID}/updates/check", None),
    ("get", f"/routers/{ROUTER_ID}/backups", None),
    ("post", f"/routers/{ROUTER_ID}/backups", None),
]
ADMIN_ONLY: list[tuple[str, str, dict[str, Any] | None]] = [
    ("put", "/routers/updates/approved/7", {"version": "7.15.1"}),
    ("post", f"/routers/{ROUTER_ID}/access/maintenance", {"enable": True, "confirm": "maintenance"}),
    ("post", f"/routers/{ROUTER_ID}/reboot", HEAVY),
    ("post", f"/routers/{ROUTER_ID}/updates/install", HEAVY),
    ("post", f"/routers/{ROUTER_ID}/updates/firmware", HEAVY),
    ("get", f"/routers/{ROUTER_ID}/backups/5/download", None),
    ("delete", f"/routers/{ROUTER_ID}/backups/5", None),
]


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


@pytest.mark.parametrize(("method", "path", "body"), OPEN)
def test_pc_admin_may_check_and_back_up(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    assert send(client, method, path, body).status_code == 200
    assert upstream.requests[-1].url.path == "/v1" + path


@pytest.mark.parametrize(("method", "path", "body"), ADMIN_ONLY)
def test_dangerous_actions_are_admin_only(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    assert send(client, method, path, body).status_code == 403
    assert upstream.requests == []
    login(client, "testadmin", "example-password")
    resp = send(client, method, path, body)
    assert resp.status_code in (200, 202, 204), resp.text
    assert upstream.requests[-1].url.path == "/v1" + path


def test_static_paths_are_not_shadowed_by_router_id(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    assert send(client, "get", "/routers/updates/status").status_code == 200
    assert upstream.requests[-1].url.path == "/v1/routers/updates/status"


def test_heavy_action_headers_body_dry_run_and_audit(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, "post", f"/routers/{ROUTER_ID}/reboot?dry_run=true", HEAVY)
    assert resp.status_code == 202
    req = upstream.requests[-1]
    assert req.url.path == f"/v1/routers/{ROUTER_ID}/reboot" and req.url.params["dry_run"] == "true"
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "testadmin"
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:router-reboot:")
    assert json.loads(req.content) == HEAVY
    first = req.headers["idempotency-key"]
    send(client, "post", f"/routers/{ROUTER_ID}/reboot", HEAVY)
    assert upstream.requests[-1].headers["idempotency-key"] != first
    assert "dry_run" not in upstream.requests[-1].url.params
    send(client, "post", f"/routers/{ROUTER_ID}/updates/install", HEAVY)
    send(client, "post", f"/routers/{ROUTER_ID}/updates/firmware", HEAVY)
    send(client, "put", "/routers/updates/approved/7", {"version": "7.15.1"})
    entries = {e["action"]: e for e in store.list_audit(50)}
    for action in (
        "pcadmin_router_reboot",
        "pcadmin_router_update_install",
        "pcadmin_router_update_firmware",
        "pcadmin_router_update_approve",
    ):
        assert action in entries, action
    assert entries["pcadmin_router_reboot"]["resource_id"] == ROUTER_ID
    blob = json.dumps(store.list_audit(50), ensure_ascii=False)
    for secret in SECRETS:
        assert secret not in blob


def test_validation_happens_before_pc_admin(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    bad_heavy: list[dict[str, Any]] = [
        {"confirm": OBJECT},
        {"fallback_access": True},
        {"confirm": OBJECT, "fallback_access": "yes"},
        {"confirm": OBJECT, "fallback_access": True, "force": True},
        {"confirm": "я" * 400, "fallback_access": True},
    ]
    for body in bad_heavy:
        assert send(client, "post", f"/routers/{ROUTER_ID}/reboot", body).status_code == 400, body
    assert send(client, "put", "/routers/updates/approved/8", {"version": "8.1"}).status_code == 400
    assert send(client, "put", "/routers/updates/approved/7", {"version": "x" * 40}).status_code == 400
    assert (
        send(client, "post", f"/routers/{ROUTER_ID}/access/maintenance", {"enable": True, "confirm": "да"}).status_code
        == 400
    )
    assert (
        send(
            client, "post", f"/routers/{ROUTER_ID}/access/maintenance", {"enable": "yes", "confirm": "maintenance"}
        ).status_code
        == 400
    )
    assert upstream.requests == []


def test_upstream_refusal_is_audited_with_code_only(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/updates/install")] = httpx.Response(
        409,
        json={"code": "version_not_approved", "title": "Конфликт состояния", "detail": "версия не утверждена"},
    )
    resp = send(client, "post", f"/routers/{ROUTER_ID}/updates/install", HEAVY)
    assert resp.status_code == 409 and resp.json()["code"] == "version_not_approved"
    entry = next(e for e in store.list_audit(20) if e["action"] == "pcadmin_router_update_install")
    assert "отказ version_not_approved" in entry["details"] and OBJECT not in entry["details"]


def test_backup_download_streams_with_safe_name_and_audit(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    data = b"binary-backup-example\x00\x01\x02" * 50
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/backups/5/download")] = httpx.Response(
        200,
        content=data,
        headers={
            "content-type": "application/octet-stream",
            "content-disposition": 'attachment; filename="pcadmin-20261117-103045-5.backup"',
        },
    )
    resp = client.get(f"/api/v1/pcadmin/routers/{ROUTER_ID}/backups/5/download")
    assert resp.status_code == 200 and resp.content == data
    assert resp.headers["content-type"] == "application/octet-stream"
    assert resp.headers["content-disposition"] == 'attachment; filename="pcadmin-20261117-103045-5.backup"'
    assert resp.headers["cache-control"] == "no-store"
    assert upstream.requests[-1].headers["x-actor"] == "testadmin"
    entry = next(e for e in store.list_audit(20) if e["action"] == "pcadmin_router_backup_download")
    assert entry["details"] == "бэкап 5" and "binary-backup" not in json.dumps(store.list_audit(20), ensure_ascii=False)

    # Чужое имя файла из ответа не доверяется.
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/backups/6/download")] = httpx.Response(
        200,
        content=b"x",
        headers={"content-disposition": 'attachment; filename="../../etc/passwd; host-198.51.100.7.backup"'},
    )
    resp = client.get(f"/api/v1/pcadmin/routers/{ROUTER_ID}/backups/6/download")
    assert resp.headers["content-disposition"] == 'attachment; filename="pcadmin-backup.backup"'

    # Ошибка pc-admin — понятный ответ и запись об отказе, без тела файла.
    upstream.responses[("GET", f"/v1/routers/{ROUTER_ID}/backups/7/download")] = httpx.Response(
        404, json={"code": "router_backup_not_found", "title": "Бэкап не найден", "detail": "нет"}
    )
    resp = client.get(f"/api/v1/pcadmin/routers/{ROUTER_ID}/backups/7/download")
    assert resp.status_code == 404 and resp.json()["code"] == "router_backup_not_found"
    assert any(e["details"] == "отказ router_backup_not_found" for e in store.list_audit(30))


def test_backup_delete_and_create_audited(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("DELETE", f"/v1/routers/{ROUTER_ID}/backups/5")] = httpx.Response(204)
    assert send(client, "delete", f"/routers/{ROUTER_ID}/backups/5").status_code == 204
    assert send(client, "post", f"/routers/{ROUTER_ID}/backups?dry_run=true").status_code == 200
    assert upstream.requests[-1].url.params["dry_run"] == "true"
    actions = {e["action"] for e in store.list_audit(30)}
    assert {"pcadmin_router_backup_delete", "pcadmin_router_backup_create"} <= actions
