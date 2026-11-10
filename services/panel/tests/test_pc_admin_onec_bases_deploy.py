"""test_pc_admin_onec_bases_deploy.py — назначение баз машинам и прописывание общего списка на ПК (шаг 10.17b):
проксирование маршрутов, роли, X-Actor и Idempotency-Key, аудит панели без значений, строгие тела запросов,
ошибки pc-admin и блок «Назначение баз по машинам» интерфейса (ui.html)."""

from __future__ import annotations

import json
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
MID2 = "0192c3a4-5b6c-7d8e-9f00-112233445567"
BID = "0192c3a4-5b6c-7d8e-9f00-aabbccddeeff"
BID2 = "0192c3a4-5b6c-7d8e-9f00-aabbccddee00"
# Значения выдуманные; в запросы и аудит панели они попадать не должны.
HIDDEN_SRVR = "srv-hidden.example:1541"
HIDDEN_NAME = "Скрытое название"
HIDDEN_PATH = "C:/ProgramData/bitrix-auto/onec/ibases.v8i"


def _login(client: TestClient) -> None:
    login(client, "ivan.petrov", "example-pcadmin-password")


def _audit(store: Store, like: str) -> list[tuple[str, ...]]:
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE ? ORDER BY id", (like,)
    ).fetchall()
    return [tuple(r) for r in rows]


def test_read_routes_proxy_without_audit(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    for path, up in [
        ("/onec/bases/machines", "/v1/onec/bases/machines"),
        (f"/machines/{MID}/onec/bases/assigned", f"/v1/machines/{MID}/onec/bases/assigned"),
        (f"/machines/{MID}/onec/bases/preview", f"/v1/machines/{MID}/onec/bases/preview"),
        (f"/machines/{MID}/onec/bases/verify", f"/v1/machines/{MID}/onec/bases/verify"),
    ]:
        upstream.responses[("GET", up)] = httpx.Response(200, json={"ok": 1})
        resp = client.get(BASE + path)
        assert resp.status_code == 200 and resp.json() == {"ok": 1}, path
        req = upstream.requests[-1]
        assert req.url.path == up and req.headers["authorization"] == f"Bearer {PC_TOKEN}"
        assert req.headers["x-actor"] == "ivan.petrov" and "idempotency-key" not in req.headers
    assert _audit(store, "pcadmin_onec_bases_%") == []


def test_machines_list_params(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    _login(client)
    upstream.responses[("GET", "/v1/onec/bases/machines")] = httpx.Response(200, json={"items": []})
    resp = client.get(f"{BASE}/onec/bases/machines?group=Бухгалтерия&q=pc-1&state=drift&limit=9999&cursor=50")
    assert resp.status_code == 200
    p = upstream.requests[-1].url.params
    assert p["group"] == "Бухгалтерия" and p["q"] == "pc-1" and p["state"] == "drift"
    assert p["limit"] == "500" and p["cursor"] == "50"
    assert client.get(f"{BASE}/onec/bases/machines?state=bogus").status_code == 400


def test_assign_put_and_bulk_audit_without_values(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    upstream.responses[("PUT", f"/v1/machines/{MID}/onec/bases/assigned")] = httpx.Response(200, json={"bases": []})
    resp = client.put(f"{BASE}/machines/{MID}/onec/bases/assigned", json={"base_ids": [BID, BID2, BID]})
    assert resp.status_code == 200
    req = upstream.requests[-1]
    assert re.fullmatch(r"panel:pcadmin:onec-bases-assign:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert req.headers["x-actor"] == "ivan.petrov"
    assert json.loads(req.read()) == {"base_ids": [BID, BID2]}  # повтор убран

    upstream.responses[("POST", "/v1/onec/bases/assignments/bulk")] = httpx.Response(200, json={"machines": 2})
    resp = client.post(f"{BASE}/onec/bases/assignments/bulk", json={"machine_ids": [MID, MID2], "add": [BID]})
    assert resp.status_code == 200
    req = upstream.requests[-1]
    assert re.fullmatch(r"panel:pcadmin:onec-bases-bulk-assign:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert json.loads(req.read()) == {"machine_ids": [MID, MID2], "add": [BID], "remove": []}

    assert _audit(store, "pcadmin_onec_bases_assign") == [
        ("ivan.petrov", "pcadmin_onec_bases_assign", MID, "баз 2"),
        ("ivan.petrov", "pcadmin_onec_bases_assign", "", "машин 2, добавить 1, снять 0"),
    ]


def test_apply_and_remove_audit_result(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    upstream.responses[("POST", f"/v1/machines/{MID}/onec/bases/apply")] = httpx.Response(200, json={"verified": True})
    resp = client.post(f"{BASE}/machines/{MID}/onec/bases/apply")
    assert resp.status_code == 200 and resp.json() == {"verified": True}
    req = upstream.requests[-1]
    assert re.fullmatch(r"panel:pcadmin:onec-bases-apply:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert req.headers["x-actor"] == "ivan.petrov" and not req.read()  # тело пустое: значений в запросе нет

    upstream.responses[("POST", f"/v1/machines/{MID}/onec/bases/remove")] = httpx.Response(200, json={"verified": True})
    assert client.post(f"{BASE}/machines/{MID}/onec/bases/remove").status_code == 200
    assert re.fullmatch(
        r"panel:pcadmin:onec-bases-remove:[0-9a-f]{32}", upstream.requests[-1].headers["idempotency-key"]
    )

    upstream.responses[("POST", f"/v1/machines/{MID2}/onec/bases/apply")] = problem(
        409, "platform_not_current", "платформа не актуальна"
    )
    resp = client.post(f"{BASE}/machines/{MID2}/onec/bases/apply")
    assert resp.status_code == 409 and resp.json()["code"] == "platform_not_current"
    upstream.responses[("POST", f"/v1/machines/{MID2}/onec/bases/remove")] = problem(
        504, "outcome_unknown", "исход неизвестен"
    )
    assert client.post(f"{BASE}/machines/{MID2}/onec/bases/remove").status_code == 504

    assert _audit(store, "pcadmin_onec_bases_apply") == [
        ("ivan.petrov", "pcadmin_onec_bases_apply", MID, "выполнено"),
        ("ivan.petrov", "pcadmin_onec_bases_apply", MID2, "отказ platform_not_current"),
    ]
    assert _audit(store, "pcadmin_onec_bases_remove") == [
        ("ivan.petrov", "pcadmin_onec_bases_remove", MID, "выполнено"),
        ("ivan.petrov", "pcadmin_onec_bases_remove", MID2, "отказ outcome_unknown"),
    ]


def test_bulk_apply(env: Env) -> None:  # noqa: F811
    client, store, upstream, _ = env
    _login(client)
    upstream.responses[("POST", "/v1/onec/bases/apply")] = httpx.Response(202, json={"machines": 2})
    resp = client.post(f"{BASE}/onec/bases/apply", json={"machine_ids": [MID, MID2]})
    assert resp.status_code == 202 and resp.json() == {"machines": 2}
    req = upstream.requests[-1]
    assert re.fullmatch(r"panel:pcadmin:onec-bases-bulk-apply:[0-9a-f]{32}", req.headers["idempotency-key"])
    assert json.loads(req.read()) == {"machine_ids": [MID, MID2]}
    upstream.responses[("POST", "/v1/onec/bases/apply")] = problem(409, "apply_in_progress", "уже идёт")
    resp = client.post(f"{BASE}/onec/bases/apply", json={"machine_ids": [MID]})
    assert resp.status_code == 409 and resp.json()["code"] == "apply_in_progress"
    assert _audit(store, "pcadmin_onec_bases_apply") == [
        ("ivan.petrov", "pcadmin_onec_bases_apply", "", "массово, машин 2"),
        ("ivan.petrov", "pcadmin_onec_bases_apply", "", "массово, отказ apply_in_progress"),
    ]


def test_body_validation_and_no_values_pass(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    _login(client)
    put = f"{BASE}/machines/{MID}/onec/bases/assigned"
    bulk = f"{BASE}/onec/bases/assignments/bulk"
    many = [MID] * 3 + [f"0192c3a4-5b6c-7d8e-9f00-{i:012x}" for i in range(60)]
    for resp in (
        client.put(put, json={"base_ids": ["x"]}),
        client.put(put, json={"base_ids": [BID], "connect": HIDDEN_SRVR}),
        client.put(put, json={}),
        client.put(f"{BASE}/machines/not-a-uuid/onec/bases/assigned", json={"base_ids": []}),
        client.post(bulk, json={"machine_ids": [], "add": [BID]}),
        client.post(bulk, json={"machine_ids": [MID]}),
        client.post(bulk, json={"machine_ids": [MID], "add": [BID], "name": HIDDEN_NAME}),
        client.post(bulk, json={"machine_ids": many, "add": [BID]}),
        client.post(f"{BASE}/onec/bases/apply", json={"machine_ids": many}),
        client.post(f"{BASE}/onec/bases/apply", json={"machine_ids": [MID], "list_path": HIDDEN_PATH}),
        client.post(f"{BASE}/onec/bases/apply", json={"machine_ids": ["zzz"]}),
        client.post(f"{BASE}/machines/not-a-uuid/onec/bases/apply"),
    ):
        assert resp.status_code in (400, 404, 422), resp.text
    assert upstream.requests == []


def test_roles_operator_and_anonymous_forbidden(env: Env) -> None:  # noqa: F811
    client, _, upstream, _ = env
    calls: list[tuple[str, str, Any]] = [
        ("get", "/onec/bases/machines", None),
        ("get", f"/machines/{MID}/onec/bases/assigned", None),
        ("put", f"/machines/{MID}/onec/bases/assigned", {"base_ids": []}),
        ("post", "/onec/bases/assignments/bulk", {"machine_ids": [MID], "add": [BID]}),
        ("get", f"/machines/{MID}/onec/bases/preview", None),
        ("post", f"/machines/{MID}/onec/bases/apply", None),
        ("post", "/onec/bases/apply", {"machine_ids": [MID]}),
        ("get", f"/machines/{MID}/onec/bases/verify", None),
        ("post", f"/machines/{MID}/onec/bases/remove", None),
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


def test_ui_has_assignment_block() -> None:
    ui = _ui()
    for needle in (
        'id="ocbAsgBox"',
        "Назначение баз по машинам",
        'id="ocbAsgRows"',
        "Назначить базы…",
        "Применить на ПК",
        "Применить на всех с расхождением",
        "Проверить на ПК",
        "Отключить",
        "/api/v1/pcadmin/onec/bases/machines",
        "/api/v1/pcadmin/onec/bases/assignments/bulk",
        "/api/v1/pcadmin/onec/bases/apply",
        "режим записи выключен",
        "после установки будут прописаны базы",
    ):
        assert needle in ui, needle


def test_ui_assignment_values_are_escaped() -> None:
    """Названия машин и баз, пути и тексты из ответов сервиса попадают в разметку только через esc()/textContent."""
    ui = _ui()
    block = ui[ui.index("function ocbAsgRender(") : ui.index("/* ocbAsgEnd */")]
    assert "esc(" in block
    for raw in ("${m.", "${b.", "+m.name+", "+b.name+", "+m.ip+", "innerHTML=m.", "innerHTML=b."):
        assert raw not in block, raw


def test_ui_verify_checks_bases_present_in_1c() -> None:
    """«Проверить на ПК» сначала собирает списки баз 1С с ПК и сверяет каталог с ними, а не с нашим файлом."""
    ui = _ui()
    block = ui[ui.index("async function ocbAsgVerify(") : ui.index("async function ocbAsgRemove(")]
    assert "/refresh'" in block and "ocbPresence(" in block and "Есть ли в 1С на ПК" in block
    assert "ocbPresence(snap" in ui[ui.index("async function ocbAsgEdit(") : ui.index("async function ocbAsgPreview(")]
