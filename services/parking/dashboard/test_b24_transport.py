#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
test_b24_transport.py — переключатель B24_TRANSPORT и адаптер bitrix-gateway (scripts/b24_gateway.py).

Шлюз подменяется httpx.MockTransport; данные выдуманные (номера с 000, токены с example).
Тесты адаптера пропускаются, если не установлены httpx и attrs (зависимости клиента).

Запуск:
    python -m unittest services/parking/dashboard/test_b24_transport.py
"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
from typing import Any
from urllib.parse import parse_qs, urlsplit

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
SCRIPTS_DIR = os.path.abspath(os.path.join(HERE, "..", "scripts"))
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

import b24_client  # noqa: E402
from b24_client import B24Client, B24Error  # noqa: E402
from domain import F, parse_deal  # noqa: E402
from store import Store  # noqa: E402

try:
    import httpx

    import b24_gateway

    b24_gateway._load_generated()
    HAS_CLIENT = True
except Exception:  # noqa: BLE001 — нет httpx/attrs: тесты адаптера пропускаются
    HAS_CLIENT = False

ENV_KEYS = ("B24_TRANSPORT", "PARKING_BITRIX_GW_URL", "PARKING_BITRIX_GW_TOKEN",
            "PARKING_BITRIX_GW_TIMEOUT", "PARKING_B24_RATE", "B24_WRITE_WHITELIST")

DEAL_ID = 999001

# Сырые поля сделки, как их отдаёт портал (crm.item.list, useOriginalUfNames=Y).
RAW_ITEM: dict[str, Any] = {
    "id": DEAL_ID,
    "title": "Тестовая заявка",
    "categoryId": 1,
    "stageId": "C1:NEW",
    "createdTime": "2026-11-01T10:00:00+03:00",
    "contactId": 990001,
    "contactIds": [990001],
    F["add"]: ["A000AA00", "в000ко 86"],
    F["remove"]: [],
    F["place"]: "12",
    F["park"]: "51",
}


def gateway_deal(item: dict[str, Any]) -> dict[str, Any]:
    """Сделка в формате контракта bitrix-gateway (Deal)."""
    return {
        "id": item["id"], "title": item["title"], "category_id": item["categoryId"],
        "stage_id": item["stageId"], "created_at": "2026-11-01T07:00:00Z",
        "contact_ids": item["contactIds"], "files": [], "fields": dict(item),
    }


def problem(status: int, code: str, title: str = "ошибка") -> Any:
    return httpx.Response(status, json={"type": "about:blank", "title": title, "status": status, "code": code},
                          headers={"Content-Type": "application/problem+json"})


class EnvMixin(unittest.TestCase):
    def setUp(self) -> None:
        self._saved = {k: os.environ.get(k) for k in ENV_KEYS}
        for k in ENV_KEYS:
            os.environ.pop(k, None)

    def tearDown(self) -> None:
        for k, v in self._saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v


class TestTransportSwitch(EnvMixin):

    def test_default_is_direct(self) -> None:
        self.assertEqual(b24_client.transport(), "direct")
        self.assertIsInstance(b24_client.make_client(), B24Client)

    def test_unknown_transport_is_startup_error(self) -> None:
        os.environ["B24_TRANSPORT"] = "webhook"
        errors, _ = b24_client.check_transport(probe=False)
        self.assertEqual(len(errors), 1)
        self.assertIn("B24_TRANSPORT", errors[0])

    def test_direct_rate_default_and_bounds(self) -> None:
        self.assertEqual(b24_client.direct_rate(), 1.0)
        os.environ["PARKING_B24_RATE"] = "2"
        self.assertEqual(b24_client.direct_rate(), 2.0)
        for bad in ("3", "0", "abc"):
            os.environ["PARKING_B24_RATE"] = bad
            with self.assertRaises(ValueError):
                b24_client.direct_rate()
            errors, _ = b24_client.check_transport(probe=False)
            self.assertTrue(errors)

    def test_direct_list_deal_items_one_page_and_errors(self) -> None:
        cli = B24Client("https://example.bitrix24.ru/rest/1/example/")
        seen: list[dict] = []

        def fake_call(method: str, params: dict | None = None) -> dict:
            seen.append({"method": method, **(params or {})})
            return {"result": {"items": [{"id": i} for i in range(50, 0, -1)]}}

        cli.call = fake_call  # type: ignore[method-assign]
        items = cli.list_deal_items(1, ["C1:NEW"], 20)
        self.assertEqual(len(items), 20)
        self.assertEqual(seen[0]["filter"], {"categoryId": 1, "@stageId": ["C1:NEW"]})
        cli.call = lambda method, params=None: {"_conn_error": "timed out"}  # type: ignore[method-assign]
        with self.assertRaises(B24Error):
            cli.list_deal_items(1, None, 20)


@unittest.skipUnless(HAS_CLIENT, "нет httpx/attrs — клиент bitrix_gateway не загружается")
class TestGatewayAdapter(EnvMixin):

    def setUp(self) -> None:
        super().setUp()
        os.environ["B24_TRANSPORT"] = "gateway"
        os.environ["PARKING_BITRIX_GW_URL"] = "http://gw.example:8083"
        os.environ["PARKING_BITRIX_GW_TOKEN"] = "example-parking-token"
        self.requests: list[httpx.Request] = []
        self.routes: dict[tuple[str, str], Any] = {}

    def client(self) -> b24_gateway.B24GatewayClient:
        def handler(request: httpx.Request) -> httpx.Response:
            self.requests.append(request)
            route = self.routes.get((request.method, request.url.path))
            if route is None:
                return problem(404, "not_found")
            return route(request) if callable(route) else route

        cfg = b24_gateway.GatewayConfig.from_env()
        gen = b24_gateway._load_generated()
        http = gen.AuthenticatedClient(base_url=cfg.url, token=cfg.token)
        http.set_httpx_client(httpx.Client(
            base_url=cfg.url, transport=httpx.MockTransport(handler),
            headers={"Authorization": f"Bearer {cfg.token}"}))
        return b24_gateway.B24GatewayClient(cfg, http_client=http)

    def test_make_client_returns_gateway_adapter(self) -> None:
        self.assertIsInstance(b24_client.make_client(), b24_gateway.B24GatewayClient)

    def test_missing_token_is_clear_startup_error(self) -> None:
        os.environ.pop("PARKING_BITRIX_GW_TOKEN")
        errors, _ = b24_client.check_transport(probe=False)
        self.assertEqual(len(errors), 1)
        self.assertIn("PARKING_BITRIX_GW_TOKEN", errors[0])
        self.assertIn("BITRIX_GW_TOKEN_PARKING", errors[0])

    def test_list_deal_items_matches_direct_parse(self) -> None:
        self.routes[("GET", "/v1/deals")] = httpx.Response(200, json={"items": [gateway_deal(RAW_ITEM)]})
        items = self.client().list_deal_items(1, ["C1:NEW"], 20)
        self.assertEqual(len(items), 1)
        self.assertEqual(parse_deal(items[0]), parse_deal(RAW_ITEM))
        q = parse_qs(urlsplit(str(self.requests[0].url)).query)
        self.assertEqual(q["category_id"], ["1"])
        self.assertEqual(q["stage_id"], ["C1:NEW"])
        self.assertEqual(q["limit"], ["20"])
        self.assertEqual(q["order"], ["id_desc"])
        self.assertEqual(self.requests[0].headers["Authorization"], "Bearer example-parking-token")

    def test_request_id_is_forwarded(self) -> None:
        from structured_logger import generate_uuidv7, set_current_request_id

        rid = generate_uuidv7()
        set_current_request_id(rid)
        self.routes[("GET", "/v1/deals")] = httpx.Response(200, json={"items": []})
        self.client().list_deal_items(1, None, 20)
        self.assertEqual(self.requests[0].headers["X-Request-ID"], rid)
        set_current_request_id("ui-not-a-uuid")
        self.client().list_deal_items(1, None, 20)
        self.assertNotIn("X-Request-ID", self.requests[1].headers)

    def test_list_deal_items_reads_one_portal_page(self) -> None:
        self.routes[("GET", "/v1/deals")] = httpx.Response(200, json={"items": []})
        self.client().list_deal_items(1, None, 200)
        q = parse_qs(urlsplit(str(self.requests[0].url)).query)
        self.assertEqual(q["limit"], ["50"])
        self.assertNotIn("stage_id", q)

    def test_list_deal_items_error_raises(self) -> None:
        self.routes[("GET", "/v1/deals")] = problem(429, "upstream_rate_limited")
        with self.assertRaises(B24Error) as ctx:
            self.client().list_deal_items(1, None, 20)
        self.assertIn("upstream_rate_limited", str(ctx.exception))

    def test_get_deal_envelope_and_not_found(self) -> None:
        self.routes[("GET", f"/v1/deals/{DEAL_ID}")] = httpx.Response(200, json=gateway_deal(RAW_ITEM))
        cli = self.client()
        item = cli.get_deal(DEAL_ID)["result"]["item"]
        self.assertEqual(item["stageId"], "C1:NEW")
        res = cli.get_deal(DEAL_ID + 1)
        self.assertEqual(res["error"], "not_found")
        self.assertEqual(res["_http"], 404)

    def test_contact_info(self) -> None:
        self.routes[("GET", "/v1/contacts/990001")] = httpx.Response(200, json={
            "id": 990001, "last_name": "тестов", "name": "тест", "emails": [],
            "phones": [{"id": 1, "value": " +7 900 000-00-00 "}]})
        info = self.client().contact_info(990001)
        self.assertEqual(info, {"fio": "Тестов Тест", "phone": "+7 900 000-00-00", "contact_id": 990001})

    def _stage_route(self, status: int, body: dict | None = None, code: str = "") -> None:
        def route(request: httpx.Request) -> httpx.Response:
            if status == 200:
                return httpx.Response(200, json=body)
            return problem(status, code)
        self.routes[("PATCH", f"/v1/deals/{DEAL_ID}/stage")] = route

    def test_update_stage_ok_with_idempotency_key(self) -> None:
        self._stage_route(200, {"deal_id": DEAL_ID, "stage_id": "C1:WON", "verified_after_error": False})
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON", attempt=3)
        self.assertTrue(res["result"])
        self.assertFalse(res["idempotent_recovered"])
        req = self.requests[0]
        self.assertEqual(req.headers["Idempotency-Key"], f"parking:deal:{DEAL_ID}:move-stage-C1-WON:3")
        self.assertEqual(json.loads(req.content), {"stage_id": "C1:WON"})

    def test_whitelist_not_applied_in_gateway_mode(self) -> None:
        os.environ["B24_WRITE_WHITELIST"] = "1"
        self._stage_route(200, {"deal_id": DEAL_ID, "stage_id": "C1:WON", "verified_after_error": True})
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertTrue(res["result"])
        self.assertTrue(res["idempotent_recovered"])

    def test_guard_refusal_is_error(self) -> None:
        self._stage_route(403, code="forbidden_by_guard")
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertEqual(res["error"], "forbidden_by_guard")
        self.assertEqual(res["_http"], 403)
        self.assertEqual(len(self.requests), 1, "после отказа сделку не перечитываем и не повторяем")

    def test_outcome_unknown_verified_by_reading_stage(self) -> None:
        self._stage_route(504, code="outcome_unknown")
        self.routes[("GET", f"/v1/deals/{DEAL_ID}")] = httpx.Response(
            200, json=gateway_deal({**RAW_ITEM, "stageId": "C1:WON"}))
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertTrue(res["result"])
        self.assertTrue(res["idempotent_recovered"])
        self.assertEqual([r.method for r in self.requests], ["PATCH", "GET"], "запись не повторяется")

    def test_outcome_unknown_not_confirmed(self) -> None:
        self._stage_route(504, code="outcome_unknown")
        self.routes[("GET", f"/v1/deals/{DEAL_ID}")] = httpx.Response(200, json=gateway_deal(RAW_ITEM))
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertEqual(res["error"], "outcome_unknown")
        self.assertEqual([r.method for r in self.requests], ["PATCH", "GET"])

    def test_timeout_after_send_is_verified(self) -> None:
        def route(request: httpx.Request) -> httpx.Response:
            raise httpx.ReadTimeout("timed out", request=request)
        self.routes[("PATCH", f"/v1/deals/{DEAL_ID}/stage")] = route
        self.routes[("GET", f"/v1/deals/{DEAL_ID}")] = httpx.Response(
            200, json=gateway_deal({**RAW_ITEM, "stageId": "C1:WON"}))
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertTrue(res.get("idempotent_recovered"))

    def test_connect_error_is_not_ambiguous(self) -> None:
        def route(request: httpx.Request) -> httpx.Response:
            raise httpx.ConnectError("refused", request=request)
        self.routes[("PATCH", f"/v1/deals/{DEAL_ID}/stage")] = route
        res = self.client().update_deal_stage(DEAL_ID, "C1:WON")
        self.assertIn("_conn_error", res)
        self.assertEqual(len(self.requests), 1)

    def test_probe_rejected_token(self) -> None:
        self.routes[("GET", "/v1/categories")] = problem(401, "unauthorized")
        level, text = self.client().probe()
        self.assertEqual(level, "error")
        self.assertIn("BITRIX_GW_TOKEN_PARKING", text)
        self.assertNotIn("example-parking-token", text)

    def test_probe_ok_and_unreachable(self) -> None:
        self.routes[("GET", "/v1/categories")] = httpx.Response(200, json={"items": []})
        self.assertEqual(self.client().probe(), ("", ""))

        def route(request: httpx.Request) -> httpx.Response:
            raise httpx.ConnectError("refused", request=request)
        self.routes[("GET", "/v1/categories")] = route
        level, _ = self.client().probe()
        self.assertEqual(level, "warn")

    def test_check_config_warns_about_whitelist(self) -> None:
        os.environ["B24_WRITE_WHITELIST"] = "1"
        errors, warnings = b24_client.check_transport(probe=False)
        self.assertEqual(errors, [])
        self.assertTrue(any("B24_WRITE_WHITELIST" in w and "deal_ids" in w for w in warnings))


class TestSyncOutcomeUnknownAttempt(EnvMixin):

    def test_outcome_unknown_bumps_attempt_and_halts(self) -> None:
        import sync as S

        fd, db_path = tempfile.mkstemp(suffix=".db")
        os.close(fd)
        store = Store(db_path)
        try:
            eng = S.SyncEngine(store, dry_run=False)
            calls: list[int] = []

            class FakeCli:
                def get_deal(self, did: int) -> dict:
                    return {"result": {"item": {"id": did, "stageId": S.NEW_STAGE}}}

                def update_deal_stage(self, did: int, stage: str, attempt: int = 1) -> dict:
                    calls.append(attempt)
                    return {"error": "outcome_unknown", "_http": 504, "error_description": "неизвестно"}

            eng._client = lambda: FakeCli()  # type: ignore[method-assign]
            eng._move_to_won({"deal_id": DEAL_ID}, [])
            self.assertEqual(calls, [1])
            self.assertTrue(eng.stop.is_set(), "неизвестный исход — аварийная остановка")
            self.assertEqual(store.deal_flags(DEAL_ID)["won_attempt"], 2)
            self.assertEqual(store.deal_flags(DEAL_ID)["moved_won"], 0)
        finally:
            store.close()
            os.remove(db_path)


if __name__ == "__main__":
    unittest.main()
