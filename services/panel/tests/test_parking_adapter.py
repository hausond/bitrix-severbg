"""
test_parking_adapter.py — тесты адаптера панели к сервису parking (panel.adapters.parking).
"""

from __future__ import annotations

from typing import Any

import httpx
import pytest

from panel.adapters.parking import ParkingAdapter, ParkingAPIError


def make_mock_transport(handler: Any) -> httpx.Client:
    transport = httpx.MockTransport(handler)
    return httpx.Client(transport=transport, base_url="http://test-parking:8081")


def test_get_cameras() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/cameras"
        return httpx.Response(200, json={"items": [{"id": "cam1", "name": "Шлагбаум 1"}]})

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    cameras = adapter.get_cameras()
    assert len(cameras) == 1
    assert cameras[0]["id"] == "cam1"


def test_get_deals() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/deals"
        assert request.url.params["limit"] == "50"
        return httpx.Response(200, json={"items": [{"deal_id": 101, "title": "Заявка 101"}]})

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    deals = adapter.get_deals(limit=50)
    assert len(deals) == 1
    assert deals[0]["deal_id"] == 101


def test_rfc9457_error_handling() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(
            404,
            headers={"content-type": "application/problem+json"},
            json={
                "type": "about:blank",
                "title": "Камера не найдена",
                "status": 404,
                "code": "camera_not_found",
                "detail": "Камера cam999 не существует",
            },
        )

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    with pytest.raises(ParkingAPIError) as exc_info:
        adapter.get_plates("cam999")

    assert exc_info.value.status == 404
    assert exc_info.value.code == "camera_not_found"
    assert "cam999" in exc_info.value.detail


def test_upstream_unavailable() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("Connection refused")

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    with pytest.raises(ParkingAPIError) as exc_info:
        adapter.get_cameras()

    assert exc_info.value.status == 502
    assert exc_info.value.code == "upstream_unavailable"


def test_get_reconcile() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/reconcile"
        return httpx.Response(200, json={"days": 30, "last": None})

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    assert adapter.get_reconcile() == {"days": 30, "last": None}


def test_run_reconcile_sends_options_and_key() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/reconcile"
        assert request.headers.get("Idempotency-Key", "").startswith("panel:reconcile:run:")
        return httpx.Response(200, json={"days": 14, "total": 1, "items": []})

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    assert adapter.run_reconcile(days=14, camera_id="cam1")["days"] == 14


def test_set_reconcile_days() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/reconcile-set"
        return httpx.Response(200, json={"days": 7, "last": None})

    client = make_mock_transport(handler)
    adapter = ParkingAdapter(base_url="http://test-parking:8081", token="example-token", client=client)
    assert adapter.set_reconcile_days(7)["days"] == 7
