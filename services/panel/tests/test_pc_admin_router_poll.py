"""test_pc_admin_router_poll.py — опрос роутеров по расписанию, события и выгрузки CSV (шаг 10.18c): роли,
проксирование в pc-admin, проверка параметров до обращения к сервису, аудит без данных устройств."""

# ruff: noqa: F811
from __future__ import annotations

import json
from typing import Any

import httpx
import pytest
from fastapi.testclient import TestClient
from test_pc_admin import Upstream, env, login  # noqa: F401  (env — фикстура pytest)
from test_pc_admin_routers import OTHER_ID, ROUTER_ID, prob, send

from panel.auth import AuthManager
from panel.store.store import Store

Env = tuple[TestClient, Store, Upstream, AuthManager]

# Выдуманные данные устройств: в аудит панели попадать не должны.
DEV_MAC = "AA:BB:CC:00:00:01"
DEV_HOST = "ivanov-kv15-example"

ADMIN = ("testadmin", "example-password")
PCADMIN = ("ivan.petrov", "example-pcadmin-password")

# Просмотр доступен pc_admin и admin.
READ_CASES: list[tuple[str, str, str]] = [
    ("get", "/routers/summary", "/v1/routers/summary"),
    ("get", "/routers/poller", "/v1/routers/poller"),
    ("get", "/router-events", "/v1/router-events"),
    ("get", "/router-events/export.csv", "/v1/router-events/export.csv"),
    ("get", "/routers/export.csv", "/v1/routers/export.csv"),
    ("get", "/router-clients/export.csv", "/v1/router-clients/export.csv"),
    ("get", f"/routers/{ROUTER_ID}/clients/export.csv", f"/v1/routers/{ROUTER_ID}/clients/export.csv"),
    ("post", "/router-events/5/ack", "/v1/router-events/5/ack"),
]
# Включение и выключение опроса у роутеров (пачкой) — pc_admin и admin; operator — 403.
POLL_CASES: list[tuple[str, str, dict[str, Any] | None, str]] = [
    ("post", "/routers/poll/enable", {"ids": [ROUTER_ID], "confirm": True}, "/v1/routers/poll/enable"),
    ("post", "/routers/poll/disable", {"ids": [ROUTER_ID]}, "/v1/routers/poll/disable"),
]
# Управление самим планировщиком (возобновление после остановки предохранителем, рантайм-переключатель) — только admin.
ADMIN_CASES: list[tuple[str, str, dict[str, Any] | None, str]] = [
    ("post", "/routers/poller/resume", None, "/v1/routers/poller/resume"),
    ("post", "/routers/poller/enable", None, "/v1/routers/poller/enable"),
    ("post", "/routers/poller/disable", None, "/v1/routers/poller/disable"),
]


def csv_reply(upstream: Upstream, path: str, text: str = "﻿a;b\r\n1;2\r\n") -> None:
    upstream.responses[("GET", path)] = httpx.Response(
        200, content=text.encode("utf-8"), headers={"Content-Type": "text/csv"}
    )


# --- роли -------------------------------------------------------------------------------------------------
@pytest.mark.parametrize(("method", "path", "_up"), READ_CASES)
def test_read_requires_login(env: Env, method: str, path: str, _up: str) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path).status_code == 401
    assert upstream.requests == []


@pytest.mark.parametrize(("method", "path", "_up"), READ_CASES)
def test_read_forbidden_for_operator(env: Env, method: str, path: str, _up: str) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    assert send(client, method, path).status_code == 403
    assert upstream.requests == []


@pytest.mark.parametrize("who", [ADMIN, PCADMIN])
@pytest.mark.parametrize(("method", "path", "up_path"), READ_CASES)
def test_read_maps_to_pc_admin(env: Env, who: tuple[str, str], method: str, path: str, up_path: str) -> None:
    client, _, upstream, _ = env
    login(client, *who)
    resp = send(client, method, path)
    assert resp.status_code == 200, resp.text
    assert upstream.requests[-1].url.path == up_path


@pytest.mark.parametrize(("method", "path", "body", "_up"), ADMIN_CASES)
def test_control_requires_login(env: Env, method: str, path: str, body: dict[str, Any] | None, _up: str) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path, body).status_code == 401
    assert upstream.requests == []


@pytest.mark.parametrize("who", [PCADMIN, ("testoperator", "example-operator-password")])
@pytest.mark.parametrize(("method", "path", "body", "_up"), ADMIN_CASES)
def test_control_is_admin_only(
    env: Env, who: tuple[str, str], method: str, path: str, body: dict[str, Any] | None, _up: str
) -> None:
    client, _, upstream, _ = env
    login(client, *who)
    assert send(client, method, path, body).status_code == 403
    assert upstream.requests == []


@pytest.mark.parametrize("who", [ADMIN, PCADMIN])
@pytest.mark.parametrize(("method", "path", "body", "up_path"), POLL_CASES)
def test_poll_toggle_for_pc_admin_and_admin(
    env: Env, who: tuple[str, str], method: str, path: str, body: dict[str, Any] | None, up_path: str
) -> None:
    client, store, upstream, _ = env
    login(client, *who)
    resp = send(client, method, path, body)
    assert resp.status_code == 200, resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == ("POST", up_path)
    assert req.headers["x-actor"] == who[0]
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:router-poll")
    assert any(r["action"].startswith("pcadmin_router_poll") for r in store.list_audit())


@pytest.mark.parametrize(("method", "path", "body", "_up"), POLL_CASES)
def test_poll_toggle_requires_login_and_refuses_operator(
    env: Env, method: str, path: str, body: dict[str, Any] | None, _up: str
) -> None:
    client, _, upstream, _ = env
    assert send(client, method, path, body).status_code == 401
    login(client, "testoperator", "example-operator-password")
    assert send(client, method, path, body).status_code == 403
    assert upstream.requests == []


@pytest.mark.parametrize(("method", "path", "body", "up_path"), ADMIN_CASES)
def test_control_maps_to_pc_admin(env: Env, method: str, path: str, body: dict[str, Any] | None, up_path: str) -> None:
    client, store, upstream, _ = env
    login(client, *ADMIN)
    resp = send(client, method, path, body)
    assert resp.status_code == 200, resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == ("POST", up_path)
    assert req.headers["x-actor"] == "testadmin"
    assert req.headers["idempotency-key"].startswith("panel:pcadmin:router-poll")
    if body is not None:
        assert json.loads(req.content) == body
    assert any(r["action"].startswith("pcadmin_router_poll") for r in store.list_audit())


def test_routes_are_not_shadowed_by_router_id(env: Env) -> None:
    """Статические пути /routers/summary, /poller, /export.csv — не роутер с таким id."""
    client, _, upstream, _ = env
    login(client, *ADMIN)
    for path in ("/routers/summary", "/routers/poller", "/routers/export.csv"):
        send(client, "get", path)
        assert upstream.requests[-1].url.path == "/v1" + path


# --- включение опроса у роутеров ----------------------------------------------------------------------------------
def test_poll_enable_needs_confirm(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    for body in ({"ids": [ROUTER_ID]}, {"ids": [ROUTER_ID], "confirm": False}):
        resp = send(client, "post", "/routers/poll/enable", body)
        assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


@pytest.mark.parametrize("path", ["/routers/poll/enable", "/routers/poll/disable"])
@pytest.mark.parametrize(
    "body",
    [
        {"ids": [], "confirm": True},
        {"ids": ["not-a-uuid"], "confirm": True},
        {"ids": [ROUTER_ID, ROUTER_ID], "confirm": True},
        {"ids": [ROUTER_ID], "confirm": "yes"},
        {"ids": [ROUTER_ID], "confirm": True, "all": True},
    ],
)
def test_poll_toggle_validation(env: Env, path: str, body: dict[str, Any]) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    resp = send(client, "post", path, body)
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


def test_poll_toggle_audit_has_counts_only(env: Env) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", "/v1/routers/poll/enable")] = httpx.Response(
        200, json={"changed": 2, "unchanged": 0, "skipped_no_password": 0}
    )
    login(client, *ADMIN)
    send(client, "post", "/routers/poll/enable", {"ids": [ROUTER_ID, OTHER_ID], "confirm": True})
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_poll_enable"]
    assert len(rows) == 1 and rows[0]["details"] == "выбрано 2, изменено 2"
    assert ROUTER_ID not in json.dumps(rows[0], default=str)


def test_poller_conflict_is_passed_through_and_audited(env: Env) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", "/v1/routers/poller/resume")] = prob(409, "poller_not_halted")
    login(client, *ADMIN)
    resp = send(client, "post", "/routers/poller/resume")
    assert resp.status_code == 409 and resp.json()["code"] == "poller_not_halted"
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_poller_resume"]
    assert rows and rows[-1]["details"] == "отказ poller_not_halted"


# --- события -----------------------------------------------------------------------------------------------------
def test_events_params_are_forwarded(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, *PCADMIN)
    send(
        client,
        "get",
        f"/router-events?router_id={ROUTER_ID}&kind=device_appeared&severity=warn&open=true&acked=false"
        "&from=2026-11-01T00:00:00Z&to=2026-11-13T00:00:00%2B03:00&limit=50&cursor=abc",
    )
    assert dict(upstream.requests[-1].url.params) == {
        "router_id": ROUTER_ID,
        "kind": "device_appeared",
        "severity": "warn",
        "open": "true",
        "acked": "false",
        "from": "2026-11-01T00:00:00Z",
        "to": "2026-11-13T00:00:00+03:00",
        "limit": "50",
        "cursor": "abc",
    }
    send(client, "get", "/router-events?limit=99999")
    assert dict(upstream.requests[-1].url.params) == {"limit": "500"}


@pytest.mark.parametrize(
    "query",
    [
        "kind=nonsense",
        "severity=fatal",
        "router_id=not-a-uuid",
        "from=yesterday",
        "to=2026-11-13",
    ],
)
@pytest.mark.parametrize("base", ["/router-events", "/router-events/export.csv"])
def test_events_invalid_query_does_not_reach_pc_admin(env: Env, base: str, query: str) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    resp = send(client, "get", f"{base}?{query}")
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


def test_event_ack_single_and_batch(env: Env) -> None:
    client, store, upstream, _ = env
    upstream.responses[("POST", "/v1/router-events/ack")] = httpx.Response(200, json={"acked": 2, "skipped": 1})
    login(client, *PCADMIN)
    assert send(client, "post", "/router-events/7/ack").status_code == 200
    req = upstream.requests[-1]
    assert req.headers["x-actor"] == "ivan.petrov" and req.headers["idempotency-key"].startswith(
        "panel:pcadmin:router-event-ack:"
    )
    assert send(client, "post", "/router-events/ack", {"ids": [1, 2, 3]}).status_code == 200
    assert json.loads(upstream.requests[-1].content) == {"ids": [1, 2, 3]}
    details = [r["details"] for r in store.list_audit() if r["action"] == "pcadmin_router_event_ack"]
    assert "выбрано 3, подтверждено 2" in details


@pytest.mark.parametrize(
    ("path", "body"),
    [
        ("/router-events/0/ack", None),
        ("/router-events/-3/ack", None),
        ("/router-events/ack", {"ids": []}),
        ("/router-events/ack", {"ids": [0]}),
        ("/router-events/ack", {"ids": list(range(1, 202))}),
        ("/router-events/ack", {"ids": [1], "all": True}),
    ],
)
def test_event_ack_validation(env: Env, path: str, body: dict[str, Any] | None) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    resp = send(client, "post", path, body)
    assert resp.status_code in (400, 404, 422) and upstream.requests == [], resp.text


# --- выгрузки CSV ------------------------------------------------------------------------------------------------
def test_csv_download_headers_and_body(env: Env) -> None:
    client, store, upstream, _ = env
    csv_reply(upstream, "/v1/router-events/export.csv")
    login(client, *PCADMIN)
    resp = send(client, "get", "/router-events/export.csv?open=true")
    assert resp.status_code == 200
    assert resp.headers["content-type"].startswith("text/csv")
    assert resp.headers["content-disposition"].startswith('attachment; filename="router-events-')
    assert resp.headers["cache-control"] == "no-store"
    assert resp.content.startswith(b"\xef\xbb\xbf") and resp.content.endswith(b"1;2\r\n")
    assert upstream.requests[-1].headers["x-actor"] == "ivan.petrov"
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_export"]
    assert rows and rows[-1]["resource_id"] == "router-events"


def test_client_export_params_and_audit_have_no_values(env: Env) -> None:
    client, store, upstream, _ = env
    csv_reply(upstream, "/v1/router-clients/export.csv")
    login(client, *ADMIN)
    send(
        client,
        "get",
        f"/router-clients/export.csv?q={DEV_HOST}&router_id={ROUTER_ID}&source=dhcp&active=true&present=any"
        "&include_hostname=true&include_comment=true",
    )
    assert dict(upstream.requests[-1].url.params) == {
        "q": DEV_HOST,
        "router_id": ROUTER_ID,
        "source": "dhcp",
        "active": "true",
        "present": "any",
        "include_hostname": "true",
        "include_comment": "true",
    }
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_export"]
    assert rows[-1]["details"] == "колонки: имя хоста, комментарий"
    assert DEV_HOST not in json.dumps(rows, default=str)


def test_client_export_optional_columns_are_off_by_default(env: Env) -> None:
    client, store, upstream, _ = env
    csv_reply(upstream, "/v1/router-clients/export.csv")
    login(client, *ADMIN)
    send(client, "get", "/router-clients/export.csv")
    params = dict(upstream.requests[-1].url.params)
    assert "include_hostname" not in params and "include_comment" not in params and "limit" not in params
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_export"]
    assert rows[-1]["details"] == "выполнено"


def test_router_clients_export_of_router(env: Env) -> None:
    client, _, upstream, _ = env
    csv_reply(upstream, f"/v1/routers/{ROUTER_ID}/clients/export.csv")
    login(client, *ADMIN)
    resp = send(
        client,
        "get",
        f"/routers/{ROUTER_ID}/clients/export.csv?interface=ether3&include_router_interfaces=true&present=false",
    )
    assert resp.status_code == 200
    assert dict(upstream.requests[-1].url.params) == {
        "interface": "ether3",
        "include_router_interfaces": "true",
        "present": "false",
    }


@pytest.mark.parametrize(
    "path",
    [
        "/router-clients/export.csv?present=maybe",
        "/router-clients/export.csv?source=wifi",
        "/router-clients/export.csv?router_id=not-a-uuid",
        "/routers/export.csv?state=broken",
        "/routers/not-a-uuid/clients/export.csv",
        f"/routers/{ROUTER_ID}/clients/export.csv?present=maybe",
        f"/routers/{ROUTER_ID}/clients?present=maybe",
        "/router-clients?q=aabb&present=maybe",
    ],
)
def test_export_validation(env: Env, path: str) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    resp = send(client, "get", path)
    assert resp.status_code == 400 and resp.json()["code"] == "validation_failed"
    assert upstream.requests == []


def test_export_too_large_is_passed_through_and_audited(env: Env) -> None:
    client, store, upstream, _ = env
    upstream.responses[("GET", "/v1/router-clients/export.csv")] = prob(422, "export_too_large")
    login(client, *ADMIN)
    resp = send(client, "get", "/router-clients/export.csv")
    assert resp.status_code == 422 and resp.json()["code"] == "export_too_large"
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_export"]
    assert rows[-1]["details"] == "отказ export_too_large"


def test_present_filter_is_forwarded_to_lists(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, *ADMIN)
    send(client, "get", f"/routers/{ROUTER_ID}/clients?present=any")
    assert upstream.requests[-1].url.params["present"] == "any"
    send(client, "get", "/router-clients?q=aabb&present=false")
    assert upstream.requests[-1].url.params["present"] == "false"
    send(client, "get", f"/routers/{ROUTER_ID}/clients")
    assert "present" not in upstream.requests[-1].url.params


# --- потоковая выгрузка ---------------------------------------------------------------------------------------------
class CountingStream(httpx.SyncByteStream):
    """Тело ответа pc-admin по кускам: считает, сколько кусков прочитано."""

    def __init__(self, chunks: list[bytes]) -> None:
        self.chunks = chunks
        self.read = 0
        self.closed = False

    def __iter__(self) -> Any:
        for chunk in self.chunks:
            self.read += 1
            yield chunk

    def close(self) -> None:
        self.closed = True


def test_adapter_stream_does_not_read_body_until_iterated() -> None:
    """open_stream отдаёт заголовки, не читая тело; тело читается по кускам и закрывается после последнего."""
    from panel.adapters.pc_admin import PcAdminAdapter

    body = CountingStream([b"a;b\r\n", b"1;2\r\n", b"3;4\r\n"])
    client = httpx.Client(
        transport=httpx.MockTransport(lambda r: httpx.Response(200, headers={"Content-Type": "text/csv"}, stream=body)),
        base_url="http://pc-admin:8087",
    )
    pc = PcAdminAdapter("http://pc-admin:8087", "example-token", client=client)
    stream = pc.open_stream("GET", "/v1/router-events/export.csv", actor="ivan.petrov")
    assert body.read == 0
    chunks = list(stream.iter_bytes())
    assert b"".join(chunks) == b"a;b\r\n1;2\r\n3;4\r\n"
    assert body.read == 3 and body.closed


def test_csv_download_keeps_upstream_filename_and_streams(env: Env) -> None:
    client, _, upstream, _ = env
    upstream.responses[("GET", "/v1/router-clients/export.csv")] = httpx.Response(
        200,
        headers={
            "Content-Type": "text/csv; charset=utf-8",
            "Content-Disposition": 'attachment; filename="router-clients-2026-11-17.csv"',
        },
        stream=CountingStream([b"\xef\xbb\xbfa;b\r\n", b"1;2\r\n"]),
    )
    login(client, *PCADMIN)
    resp = send(client, "get", "/router-clients/export.csv")
    assert resp.status_code == 200
    assert resp.content == b"\xef\xbb\xbfa;b\r\n1;2\r\n"
    assert resp.headers["content-disposition"] == 'attachment; filename="router-clients-2026-11-17.csv"'
    assert resp.headers["cache-control"] == "no-store"


def test_csv_unsafe_upstream_filename_is_replaced(env: Env) -> None:
    """Имя файла из ответа pc-admin принимается, только если оно безопасно; иначе — имя по виду выгрузки и дате."""
    client, _, upstream, _ = env
    upstream.responses[("GET", "/v1/routers/export.csv")] = httpx.Response(
        200, headers={"Content-Disposition": 'attachment; filename="router-198.51.100.7.csv"; x=1'}, content=b"a\r\n"
    )
    login(client, *PCADMIN)
    resp = send(client, "get", "/routers/export.csv")
    disposition = resp.headers["content-disposition"]
    assert disposition.startswith('attachment; filename="routers-') and "198.51" not in disposition


def test_csv_content_never_reaches_panel_logs_or_audit(env: Env, capsys: pytest.CaptureFixture[str]) -> None:
    client, store, upstream, _ = env
    upstream.responses[("GET", "/v1/router-clients/export.csv")] = httpx.Response(
        200, content=f"MAC;Имя\r\n{DEV_MAC};{DEV_HOST}\r\n".encode(), headers={"Content-Type": "text/csv"}
    )
    login(client, *PCADMIN)
    assert send(client, "get", "/router-clients/export.csv?include_hostname=true").status_code == 200
    out = capsys.readouterr().out
    assert DEV_MAC not in out and DEV_HOST not in out
    audit = json.dumps(store.list_audit(), ensure_ascii=False, default=str)
    assert DEV_MAC not in audit and DEV_HOST not in audit
    rows = [r for r in store.list_audit() if r["action"] == "pcadmin_router_export"]
    assert len(rows) == 1 and "имя хоста" in rows[0]["details"] and rows[0]["resource_id"] == "router-clients"


# --- опрос через PATCH роутера ----------------------------------------------------------------------------------------
@pytest.mark.parametrize("who", [ADMIN, PCADMIN])
@pytest.mark.parametrize(
    ("flag", "action"), [(True, "pcadmin_router_poll_enable"), (False, "pcadmin_router_poll_disable")]
)
def test_patch_poll_enabled_for_pc_admin_and_admin(env: Env, who: tuple[str, str], flag: bool, action: str) -> None:
    client, store, upstream, _ = env
    login(client, *who)
    resp = send(client, "patch", f"/routers/{ROUTER_ID}", {"poll_enabled": flag})
    assert resp.status_code == 200, resp.text
    req = upstream.requests[-1]
    assert (req.method, req.url.path) == ("PATCH", f"/v1/routers/{ROUTER_ID}")
    assert json.loads(req.content) == {"poll_enabled": flag}
    assert req.headers["x-actor"] == who[0] and req.headers["idempotency-key"].startswith("panel:pcadmin:router-update")
    assert any(r["action"] == action and r["resource_id"] == ROUTER_ID for r in store.list_audit())


def test_patch_poll_enabled_forbidden_for_operator(env: Env) -> None:
    client, _, upstream, _ = env
    login(client, "testoperator", "example-operator-password")
    assert send(client, "patch", f"/routers/{ROUTER_ID}", {"poll_enabled": True}).status_code == 403
    assert upstream.requests == []


# --- интерфейс (ui.html) -------------------------------------------------------------------------------------------
def _ui() -> str:
    from pathlib import Path

    from panel import main as panel_main

    return (Path(panel_main.__file__).parent / "ui.html").read_text(encoding="utf-8")


def test_ui_has_summary_events_view_and_badge() -> None:
    ui = _ui()
    for needle in (
        'id="pc-rp-sum-panel"',
        'id="pc-rp-tiles"',
        'id="pc-rp-navbadge"',
        'id="pc-rp-nav-events"',
        'id="pc-rp-view-events"',
        'id="pc-rp-router"',
        'id="pc-rp-from"',
        'id="pc-rp-to"',
        'id="pc-rp-unacked"',
        "Подтвердить выбранные",
        "Подтвердить показанные",
        'id="pc-rp-resume"',
        "/api/v1/pcadmin/routers/summary",
        "/api/v1/pcadmin/router-events/ack",
        "/api/v1/pcadmin/routers/poll/",
    ):
        assert needle in ui, needle
    # Включение и выключение опроса у выбранных — не только для администратора.
    for button in ('id="pc-rp-on-sel"', 'id="pc-rp-off-sel"'):
        line = next(line for line in ui.splitlines() if button in line)
        assert "admin-only" not in line, button


def test_ui_devices_columns_and_export_dialog() -> None:
    ui = _ui()
    for needle in (
        "'Впервые у нас','Пропал'",
        "только пропавшие",
        'id="pc-rt-devpres"',
        "pc-rp-x-host",
        "pc-rp-x-comment",
        "include_hostname",
        "include_comment",
        "могут содержать личные данные",
    ):
        assert needle in ui, needle
    # Колонки имени хоста и комментария по умолчанию выключены: в разметке нет предотмеченных галочек.
    assert 'id="pc-rp-x-host" checked' not in ui and 'id="pc-rp-x-comment" checked' not in ui


def test_ui_events_are_rendered_without_innerhtml() -> None:
    """Значения событий (MAC, IP, порт, названия) попадают в страницу только через textContent."""
    ui = _ui()
    start = ui.index("function rpEventRow(e){")
    end = ui.index("async function rpEvents(reset){")
    assert "innerHTML" not in ui[start:end]
    assert "innerHTML" not in ui[ui.index("function rpTile(") : ui.index("function rpSetBadge(")]
