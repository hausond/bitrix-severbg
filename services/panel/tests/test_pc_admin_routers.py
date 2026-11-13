"""test_pc_admin_routers.py — реестр роутеров MikroTik в разделе «Администрирование ПК» (шаг 10.18a): роли,
проксирование в pc-admin, заголовки, пароль только на запись, проверка тел запросов, аудит без значений, ошибки
pc-admin (включая Retry-After), блоки интерфейса."""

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

# Общие фикстуры и помощники — из test_pc_admin (pytest кладёт каталог tests в sys.path).
from test_pc_admin import (  # noqa: F401  (env — фикстура pytest)
    PC_TOKEN,
    Upstream,
    env,
    login,
)

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]


def prob(status: int, code: str, headers: dict[str, str] | None = None) -> httpx.Response:
    return httpx.Response(
        status,
        json={"type": "about:blank", "title": "t", "status": status, "code": code, "detail": "Описание ошибки"},
        headers={"Content-Type": "application/problem+json", **(headers or {})},
    )


ROUTER_ID = "0192c3a4-5b6c-7d8e-9f00-aabbccddeeff"
OTHER_ID = "0192c3a4-5b6c-7d8e-9f00-aabbccddee00"
# Выдуманные значения: пароль и сведения о роутере не должны попадать в аудит панели, журнал и ответы об ошибках.
ROUTER_PW = "pw-example-router-0001"
ROUTER_NAME = "Объект example 7"
ROUTER_HOST = "198.51.100.77"
ROUTER_USER = "user-example"
FP = "SHA256:" + "A" * 43

CASES: list[tuple[str, str, dict[str, Any] | None, str, str]] = [
    ("get", "/routers", None, "GET", "/v1/routers"),
    ("get", "/routers?state=paused&q=abc", None, "GET", "/v1/routers"),
    ("post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST}, "POST", "/v1/routers"),
    ("get", "/routers/check", None, "GET", "/v1/routers/check"),
    ("post", "/routers/check", {"ids": [ROUTER_ID]}, "POST", "/v1/routers/check"),
    ("get", f"/routers/{ROUTER_ID}", None, "GET", f"/v1/routers/{ROUTER_ID}"),
    ("patch", f"/routers/{ROUTER_ID}", {"name": "Новое"}, "PATCH", f"/v1/routers/{ROUTER_ID}"),
    ("delete", f"/routers/{ROUTER_ID}", None, "DELETE", f"/v1/routers/{ROUTER_ID}"),
    ("put", f"/routers/{ROUTER_ID}/credentials", {"username": "u"}, "PUT", f"/v1/routers/{ROUTER_ID}/credentials"),
    ("post", f"/routers/{ROUTER_ID}/check", None, "POST", f"/v1/routers/{ROUTER_ID}/check"),
    (
        "post",
        f"/routers/{ROUTER_ID}/host-key/accept",
        {"fingerprint": FP},
        "POST",
        f"/v1/routers/{ROUTER_ID}/host-key/accept",
    ),
]


def send(client: TestClient, method: str, path: str, body: dict[str, Any] | None = None) -> httpx.Response:
    kwargs: dict[str, Any] = {}
    if body is not None:
        kwargs["json"] = body
    resp: httpx.Response = client.request(method, "/api/v1/pcadmin" + path, **kwargs)
    return resp


def last_json(upstream: Upstream) -> dict[str, Any]:
    result: dict[str, Any] = json.loads(upstream.requests[-1].content)
    return result


# --- роли --------------------------------------------------------------------------------------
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
    login(client, user, password)
    resp = send(client, method, path, body)
    assert resp.status_code in (200, 201, 202), resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == (up_method, up_path)


def test_ok_for_unconfigured_integration_is_503(env: Env) -> None:
    from typing import cast

    from panel.adapters.pc_admin import PcAdminAdapter

    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    app = cast(Any, client.app)
    app.state.pc_admin = PcAdminAdapter("http://pc-admin:8087", "")
    resp = client.get("/api/v1/pcadmin/routers")
    assert resp.status_code == 503 and resp.json()["code"] == "pc_admin_not_configured"


# --- заголовки и тела ------------------------------------------------------------------------
def test_write_headers(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    send(client, "post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST, "port": 2222, "username": ROUTER_USER})
    req = upstream.requests[-1]
    assert req.headers["authorization"] == f"Bearer {PC_TOKEN}"
    assert req.headers["x-actor"] == "ivan.petrov"
    key = req.headers["idempotency-key"]
    assert key.startswith("panel:pcadmin:router-create:") and re.match(r"^[a-z0-9-]+:[A-Za-z0-9_.:-]+$", key)
    uuid.UUID(req.headers["x-request-id"])
    assert last_json(upstream) == {"name": ROUTER_NAME, "host": ROUTER_HOST, "port": 2222, "username": ROUTER_USER}
    # Каждое нажатие — отдельная операция.
    send(client, "post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST})
    assert upstream.requests[-1].headers["idempotency-key"] != key


def test_actions_use_own_idempotency_prefixes(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    expected = {
        ("patch", f"/routers/{ROUTER_ID}"): "router-update",
        ("delete", f"/routers/{ROUTER_ID}"): "router-delete",
        ("put", f"/routers/{ROUTER_ID}/credentials"): "router-credentials",
        ("post", f"/routers/{ROUTER_ID}/check"): "router-check",
        ("post", f"/routers/{ROUTER_ID}/host-key/accept"): "router-host-key-accept",
        ("post", "/routers/check"): "routers-check-bulk",
    }
    bodies: dict[str, dict[str, Any]] = {
        "router-update": {"name": "n"},
        "router-credentials": {"username": "u"},
        "router-host-key-accept": {"fingerprint": FP},
        "routers-check-bulk": {"ids": [ROUTER_ID]},
    }
    for (method, path), action in expected.items():
        assert send(client, method, path, bodies.get(action)).status_code in (200, 202)
        assert upstream.requests[-1].headers["idempotency-key"].startswith(f"panel:pcadmin:{action}:"), action


def test_read_requests_have_no_idempotency_key(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    send(client, "get", "/routers")
    send(client, "get", f"/routers/{ROUTER_ID}")
    send(client, "get", "/routers/check")
    assert all("idempotency-key" not in r.headers for r in upstream.requests)


def test_list_params(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    send(client, "get", "/routers?state=paused&q=школа&limit=50&cursor=" + ROUTER_ID)
    params = dict(upstream.requests[-1].url.params)
    assert params == {"state": "paused", "q": "школа", "limit": "50", "cursor": ROUTER_ID}
    send(client, "get", "/routers?limit=99999")
    assert upstream.requests[-1].url.params["limit"] == "500"


def test_password_is_forwarded_but_never_returned_or_logged(env: Env, caplog: pytest.LogCaptureFixture) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    caplog.set_level(logging.DEBUG)
    upstream.responses[("POST", "/v1/routers")] = httpx.Response(
        201, json={"id": ROUTER_ID, "name": ROUTER_NAME, "password_state": "set"}
    )
    resp = send(client, "post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST, "password": ROUTER_PW})
    assert resp.status_code == 201 and resp.json()["id"] == ROUTER_ID
    assert last_json(upstream)["password"] == ROUTER_PW
    assert ROUTER_PW not in resp.text
    put = send(client, "put", f"/routers/{ROUTER_ID}/credentials", {"password": ROUTER_PW})
    assert put.status_code == 200 and ROUTER_PW not in put.text
    # Недопустимый запрос с паролем: ошибка называет поля, но не значения.
    bad = send(client, "post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST, "password": ROUTER_PW, "x": 1})
    assert bad.status_code == 400 and ROUTER_PW not in bad.text and ROUTER_HOST not in bad.text
    assert ROUTER_PW not in caplog.text
    rows = store.db.execute("SELECT * FROM audit_log").fetchall()
    assert ROUTER_PW not in " ".join(str(c) for r in rows for c in r)


def test_credentials_body_shapes(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    path = f"/routers/{ROUTER_ID}/credentials"
    send(client, "put", path, {"username": ROUTER_USER})
    assert last_json(upstream) == {"username": ROUTER_USER}  # без пароля — пароль не меняется
    send(client, "put", path, {"password": ""})
    assert last_json(upstream) == {"password": ""}  # пустой пароль — стереть
    send(client, "put", path, {"username": ROUTER_USER, "password": ROUTER_PW})
    assert last_json(upstream) == {"username": ROUTER_USER, "password": ROUTER_PW}
    send(client, "put", path, {"password": None})
    assert last_json(upstream) == {}


def test_patch_forwards_only_given_fields(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    send(client, "patch", f"/routers/{ROUTER_ID}", {"legacy_ssh": True, "port": 2200})
    assert last_json(upstream) == {"legacy_ssh": True, "port": 2200}


@pytest.mark.parametrize(
    ("method", "path", "body"),
    [
        ("post", "/routers", {"name": "n"}),
        ("post", "/routers", {"host": "198.51.100.1"}),
        ("post", "/routers", {"name": "n", "host": "198.51.100.1", "state": "ok"}),
        ("post", "/routers", {"name": "n", "host": "198.51.100.1", "port": "много"}),
        ("patch", f"/routers/{ROUTER_ID}", {"state": "ok"}),
        ("patch", f"/routers/{ROUTER_ID}", {"legacy_ssh": "yes"}),
        ("put", f"/routers/{ROUTER_ID}/credentials", {"host": "198.51.100.1"}),
        ("post", f"/routers/{ROUTER_ID}/host-key/accept", {}),
        ("post", "/routers/check", {"ids": []}),
        ("post", "/routers/check", {"ids": ["not-a-uuid"]}),
        ("post", "/routers/check", {"ids": [ROUTER_ID, ROUTER_ID]}),
        ("post", "/routers/check", {"ids": [str(uuid.uuid4()) for _ in range(51)]}),
        ("post", "/routers/check", {"ids": [ROUTER_ID], "all": True}),
        ("get", "/routers/not-a-uuid", None),
        ("patch", "/routers/not-a-uuid", {"name": "n"}),
        ("delete", "/routers/not-a-uuid", None),
        ("put", "/routers/not-a-uuid/credentials", {"username": "u"}),
        ("post", "/routers/not-a-uuid/check", None),
        ("post", "/routers/not-a-uuid/host-key/accept", {"fingerprint": FP}),
        ("get", "/routers?state=weird", None),
    ],
)
def test_invalid_requests_do_not_reach_pc_admin(env: Env, method: str, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, method, path, body)
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed", resp.text
    assert upstream.requests == []


def test_batch_forwards_ids_as_given(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = send(client, "post", "/routers/check", {"ids": [ROUTER_ID, OTHER_ID]})
    assert resp.status_code == 202
    assert last_json(upstream) == {"ids": [ROUTER_ID, OTHER_ID]}


# --- импорт ---------------------------------------------------------------------------------------
CSV = f"Адрес;ip;Пароль\n{ROUTER_NAME};{ROUTER_HOST};{ROUTER_PW}\n".encode()


def test_import_dry_run_is_default_and_body_is_passed_as_is(env: Env, caplog: pytest.LogCaptureFixture) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    caplog.set_level(logging.DEBUG)
    resp = client.post("/api/v1/pcadmin/routers/import", content=CSV, headers={"Content-Type": "text/csv"})
    assert resp.status_code == 200
    req = upstream.requests[-1]
    assert req.url.path == "/v1/routers/import"
    assert dict(req.url.params) == {"dry_run": "true", "update": "false"}
    assert req.content == CSV
    assert req.headers["content-type"].startswith("text/csv")
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:routers-import:")
    # Пробный прогон в аудит панели не пишется.
    assert (
        store.db.execute("SELECT count(*) FROM audit_log WHERE action LIKE 'pcadmin_routers_import'").fetchone()[0] == 0
    )

    upstream.responses[("POST", "/v1/routers/import")] = httpx.Response(
        200, json={"dry_run": False, "rows": 1, "created": 1, "updated": 0, "skipped": 0, "errors": []}
    )
    real = client.post(
        "/api/v1/pcadmin/routers/import?dry_run=false&update=true", content=CSV, headers={"Content-Type": "text/csv"}
    )
    assert real.status_code == 200 and real.json()["created"] == 1
    assert dict(upstream.requests[-1].url.params) == {"dry_run": "false", "update": "true"}
    rows = store.db.execute("SELECT action, details FROM audit_log WHERE action = 'pcadmin_routers_import'").fetchall()
    assert len(rows) == 1 and rows[0][1] == "создано 1, обновлено 0"
    everything = (
        " ".join(str(c) for r in store.db.execute("SELECT * FROM audit_log").fetchall() for c in r) + caplog.text
    )
    for secret in (ROUTER_PW, ROUTER_HOST, ROUTER_NAME):
        assert secret not in everything, secret


def test_import_excel_book_is_forwarded_byte_for_byte(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    # Книга Excel (.xlsx — zip, начинается с «PK») тоже уходит как есть, под типом text/csv: разбирает её pc-admin.
    book = b"PK\x03\x04" + bytes(range(256)) * 4
    resp = client.post(
        "/api/v1/pcadmin/routers/import",
        content=book,
        headers={"Content-Type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
    )
    assert resp.status_code == 200
    req = upstream.requests[-1]
    assert req.content == book
    assert req.headers["content-type"].startswith("text/csv")


def test_import_too_large(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    resp = client.post(
        "/api/v1/pcadmin/routers/import", content=b"x" * (256 * 1024 + 1), headers={"Content-Type": "text/csv"}
    )
    assert resp.status_code == 413 and resp.json()["code"] == "payload_too_large"
    assert upstream.requests == []


# --- ошибки pc-admin ----------------------------------------------------------------------------------
@pytest.mark.parametrize(
    ("status", "code"),
    [
        (404, "router_not_found"),
        (409, "router_paused"),
        (409, "router_no_password"),
        (409, "duplicate_router"),
        (409, "check_in_progress"),
        (409, "batch_in_progress"),
        (503, "secrets_not_configured"),
        (504, "ssh_timeout"),
        (400, "validation_failed"),
    ],
)
def test_upstream_problem_is_passed_through(env: Env, status: int, code: str) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/check")] = prob(status, code)
    resp = send(client, "post", f"/routers/{ROUTER_ID}/check")
    assert resp.status_code == status and resp.json()["code"] == code


def test_too_soon_keeps_retry_after(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/check")] = prob(429, "too_soon", {"Retry-After": "42"})
    resp = send(client, "post", f"/routers/{ROUTER_ID}/check")
    assert resp.status_code == 429 and resp.json()["code"] == "too_soon" and resp.headers["retry-after"] == "42"
    # Мусор в Retry-After не пересылается.
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/check")] = prob(429, "too_soon", {"Retry-After": "soon"})
    resp = send(client, "post", f"/routers/{ROUTER_ID}/check")
    assert resp.status_code == 429 and "retry-after" not in resp.headers


def test_upstream_401_is_not_login_required(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("GET", "/v1/routers")] = prob(401, "unauthorized")
    resp = send(client, "get", "/routers")
    assert resp.status_code == 502 and resp.json()["code"] == "pc_admin_auth_failed"


def test_upstream_down(env: Env) -> None:
    from typing import cast

    from panel.adapters.pc_admin import PcAdminAdapter

    client, _, _, _ = env

    def boom(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("нет связи", request=request)

    login(client, "testadmin", "example-password")
    app = cast(Any, client.app)
    app.state.pc_admin = PcAdminAdapter(
        "http://pc-admin:8087",
        PC_TOKEN,
        client=httpx.Client(transport=httpx.MockTransport(boom), base_url="http://pc-admin:8087"),
    )
    resp = send(client, "get", "/routers")
    assert resp.status_code == 502 and resp.json()["code"] == "upstream_unavailable"


# --- аудит панели -------------------------------------------------------------------------------------------
def test_audit_has_actions_and_ids_without_values(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "ivan.petrov", "example-pcadmin-password")
    upstream.responses[("POST", "/v1/routers")] = httpx.Response(201, json={"id": ROUTER_ID})
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/check")] = httpx.Response(
        200, json={"outcome": "failed", "error_code": "auth_failed", "state": "paused"}
    )
    upstream.responses[("POST", "/v1/routers/check")] = httpx.Response(
        202, json={"accepted": 2, "skipped_paused": 0, "skipped_no_password": 0, "skipped_too_soon": 0}
    )
    send(
        client,
        "post",
        "/routers",
        {"name": ROUTER_NAME, "host": ROUTER_HOST, "username": ROUTER_USER, "password": ROUTER_PW},
    )
    send(client, "patch", f"/routers/{ROUTER_ID}", {"name": ROUTER_NAME, "host": ROUTER_HOST})
    send(client, "put", f"/routers/{ROUTER_ID}/credentials", {"username": ROUTER_USER, "password": ROUTER_PW})
    send(client, "post", f"/routers/{ROUTER_ID}/check")
    send(client, "post", f"/routers/{ROUTER_ID}/host-key/accept", {"fingerprint": FP})
    send(client, "post", "/routers/check", {"ids": [ROUTER_ID, OTHER_ID]})
    send(client, "delete", f"/routers/{ROUTER_ID}")
    send(client, "get", "/routers")
    rows = store.db.execute(
        "SELECT user_login, action, resource_id, details FROM audit_log WHERE action LIKE 'pcadmin_router%' ORDER BY id"
    ).fetchall()
    assert [r[1] for r in rows] == [
        "pcadmin_router_create",
        "pcadmin_router_update",
        "pcadmin_router_credentials",
        "pcadmin_router_check",
        "pcadmin_router_host_key_accept",
        "pcadmin_routers_check_bulk",
        "pcadmin_router_delete",
    ]
    assert all(r[0] == "ivan.petrov" for r in rows)
    assert [r[2] for r in rows[:5]] == [ROUTER_ID] * 5 and rows[6][2] == ROUTER_ID
    assert rows[3][3] == "итог auth_failed" and rows[5][3] == "выбрано 2, принято 2"
    blob = " ".join(str(c) for r in rows for c in r)
    for secret in (ROUTER_PW, ROUTER_NAME, ROUTER_HOST, ROUTER_USER, FP, PC_TOKEN):
        assert secret not in blob, secret


def test_audit_records_refusals(env: Env) -> None:
    client, store, upstream, _ = env
    login(client, "testadmin", "example-password")
    upstream.responses[("POST", f"/v1/routers/{ROUTER_ID}/check")] = prob(409, "router_paused")
    upstream.responses[("POST", "/v1/routers")] = prob(409, "duplicate_router")
    send(client, "post", f"/routers/{ROUTER_ID}/check")
    send(client, "post", "/routers", {"name": ROUTER_NAME, "host": ROUTER_HOST})
    found = store.db.execute(
        "SELECT action, details FROM audit_log WHERE action LIKE 'pcadmin_router%' ORDER BY id"
    ).fetchall()
    rows = [(r[0], r[1]) for r in found]
    assert rows == [
        ("pcadmin_router_check", "отказ router_paused"),
        ("pcadmin_router_create", "отказ duplicate_router"),
    ]


def test_token_not_in_responses(env: Env) -> None:
    client, _, _, _ = env
    login(client, "testadmin", "example-password")
    for path in ("/routers", f"/routers/{ROUTER_ID}", "/routers/check"):
        assert PC_TOKEN not in client.get("/api/v1/pcadmin" + path).text


# --- интерфейс ----------------------------------------------------------------------------------------------------
def _ui() -> str:
    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_routers_tab() -> None:
    ui = _ui()
    for needle in (
        'data-pv="prouters"',
        'id="v-prouters"',
        "Микротики",
        "Неверный пароль может заблокировать адрес на роутере. Проверяйте по одному",
        "/api/v1/pcadmin/routers",
        "/api/v1/pcadmin/routers/import",
        "/api/v1/pcadmin/routers/check",
        "/host-key/accept",
        "/credentials",
        'id="pc-rt-pass-input"',
        'id="pc-rt-q"',
        'id="pc-rt-state"',
        "Импорт CSV / Excel",
        ".xlsx",
        "rtDecodeCsv",
        "RT_XLSX_TYPE",
        "Проверить выбранные",
        "Принять ключ",
        "Пробный прогон",
    ):
        assert needle in ui, needle


def test_ui_router_password_field_is_masked_and_not_autofilled() -> None:
    ui = _ui()
    m = re.search(r"<input[^>]*id=\"pc-rt-pass-input\"[^>]*>", ui)
    assert m, "нет поля пароля роутера"
    tag = m.group(0)
    assert 'type="password"' in tag and 'autocomplete="off"' in tag
    # Поле пароля при создании роутера — тоже скрытое.
    m2 = re.search(r"<input[^>]*id=\"pc-rt-edit-pass\"[^>]*>", ui)
    assert m2 and 'type="password"' in m2.group(0) and 'autocomplete="off"' in m2.group(0)


def test_ui_router_values_are_rendered_as_text() -> None:
    """Данные роутеров (название, адрес, сведения об устройстве) попадают в страницу только через textContent."""
    ui = _ui()
    block = ui[ui.index("// --- Микротики") : ui.index("// --- конец Микротики")]
    assert "innerHTML" not in block and "outerHTML" not in block and "insertAdjacentHTML" not in block
    # Обработчики вешаются через addEventListener: значения из ответа API не попадают в атрибуты событий.
    assert 'onclick="' not in block and "onclick=" not in block
    # Пароль не оседает в браузере и не читается из ответов.
    assert "localStorage" not in block and "sessionStorage" not in block
    assert "pass.value" not in block
    # Поля пароля очищаются сразу после чтения.
    assert block.count(".value=''") >= 2
