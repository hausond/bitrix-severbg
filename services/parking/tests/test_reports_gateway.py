"""Статистика продаж и диагностика через bitrix-gateway (B24_TRANSPORT=gateway), данные выдуманные."""

from __future__ import annotations

from typing import Any
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest

from parking import diagnostics, sales
from parking.adapters import b24_gateway
from parking.adapters.b24_client import B24Error


def deal(did: int, cat: int, stage: str, created: str = "2026-10-01T10:00:00+03:00") -> dict[str, Any]:
    fields = {"id": did, "stageId": stage, "opportunity": 0, "createdTime": created, "categoryId": cat}
    return {
        "id": did,
        "title": "example",
        "category_id": cat,
        "stage_id": stage,
        "created_at": "2026-10-01T07:00:00Z",
        "contact_ids": [],
        "files": [],
        "fields": fields,
    }


def problem(status: int, code: str) -> httpx.Response:
    return httpx.Response(
        status,
        json={"type": "about:blank", "title": "отказ", "status": status, "code": code},
        headers={"Content-Type": "application/problem+json"},
    )


class Gateway:
    """Шлюз в памяти: воронки 0 и 1, воронка 7 запрещена политикой; страницы listDeals по 1 сделке."""

    def __init__(self) -> None:
        self.requests: list[httpx.Request] = []
        self.down = False
        self.deals = {
            0: [deal(11, 0, "WON"), deal(12, 0, "NEW")],
            1: [deal(21, 1, "C1:WON", "2025-01-05T10:00:00+03:00")],
        }

    def handler(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        if self.down:
            return problem(502, "upstream_unavailable")
        path, q = request.url.path, parse_qs(urlsplit(str(request.url)).query)
        if path == "/v1/categories":
            return httpx.Response(
                200,
                json={
                    "items": [
                        {"id": 1, "name": "ПАРКИНГ", "sort": 10, "is_default": False},
                        {"id": 7, "name": "Домофон", "sort": 20, "is_default": False},
                    ]
                },
            )
        if path == "/v1/deals":
            cat = int(q["category_id"][0])
            if cat == 7:
                return problem(403, "forbidden_by_guard")
            items = self.deals.get(cat, [])
            pos = int(q.get("cursor", ["0"])[0])
            body: dict[str, Any] = {"items": items[pos : pos + 1]}
            if pos + 1 < len(items):
                body["next_cursor"] = str(pos + 1)
            return httpx.Response(200, json=body)
        if path.endswith("/product-rows"):
            return httpx.Response(
                200,
                json={
                    "items": [{"product_name": "Пропуск example", "price": "1500.50", "currency": "RUB", "quantity": 2}]
                },
            )
        if path == "/v1/deal-fields":
            return httpx.Response(
                200,
                json={
                    "items": [
                        {
                            "code": "stageId",
                            "upper_name": "STAGE_ID",
                            "type": "crm_status",
                            "title": "Стадия",
                            "is_multiple": False,
                            "is_required": False,
                            "is_read_only": False,
                        }
                    ]
                },
            )
        return problem(404, "not_found")


@pytest.fixture
def gw() -> Gateway:
    return Gateway()


@pytest.fixture
def client(gw: Gateway) -> b24_gateway.B24GatewayClient:
    cfg = b24_gateway.GatewayConfig(url="http://gw.example:8083", token="example-parking-token", timeout=5)
    gen = b24_gateway._load_generated()
    http = gen.AuthenticatedClient(base_url=cfg.url, token=cfg.token)
    http.set_httpx_client(httpx.Client(base_url=cfg.url, transport=httpx.MockTransport(gw.handler)))
    return b24_gateway.B24GatewayClient(cfg, http_client=http)


def test_sales_through_gateway(gw: Gateway, client: b24_gateway.B24GatewayClient) -> None:
    res = sales.collect(client=client, max_deals=100)
    assert res["ok"] is True
    assert res["categories"] == [0, 1, 7]
    assert any("воронка 7" in e and "forbidden_by_guard" in e for e in res["errors"])
    assert res["deals_scanned"] == 3
    assert res["totals"] == {"amount": 6002.0, "count": 2, "services": 1}
    assert res["months"] == ["2025-01", "2026-10"]
    lists = [r for r in gw.requests if r.url.path == "/v1/deals"]
    q = parse_qs(urlsplit(str(lists[0].url)).query)
    assert q["select"] == [",".join(sales.DEAL_FIELDS)]
    assert q["limit"] == ["500"]
    assert any("cursor" in parse_qs(urlsplit(str(r.url)).query) for r in lists), "постраничный обход"
    assert all(r.method == "GET" for r in gw.requests), "только чтение"


def test_sales_months_filter(client: b24_gateway.B24GatewayClient) -> None:
    res = sales.collect(categories=[1], months=1, client=client)
    assert res["totals"]["count"] == 0, "сделка 2025 года за пределами последнего месяца"


def test_sales_gateway_unavailable_raises(client: b24_gateway.B24GatewayClient, gw: Gateway) -> None:
    gw.down = True
    with pytest.raises(B24Error):
        sales.collect(categories=[0], client=client)


def test_diagnostics_bitrix_checks_through_gateway(client: b24_gateway.B24GatewayClient) -> None:
    checks = {c["check"]: c for c in diagnostics._bitrix_checks(client)}
    assert checks["Битрикс24: права crm"]["ok"] is True
    assert "bitrix-gateway" in checks["Битрикс24: права crm"]["detail"]
    assert checks["Битрикс24: воронка «ПАРКИНГ»"]["ok"] is True
    assert checks["Битрикс24: чтение очереди C1:NEW"]["detail"] == "заявок в очереди: 1"
    assert checks["Битрикс24: право записи стадии"]["ok"] is True


def test_diagnostics_crm_check_fails_when_gateway_down(client: b24_gateway.B24GatewayClient, gw: Gateway) -> None:
    gw.down = True
    ok, detail = client.crm_access()
    assert ok is False and "502" in detail
