"""
test_video_source.py — тесты адаптера к сервису video-access (panel.adapters.video_source).
"""

from __future__ import annotations

import httpx
import pytest

from panel.adapters.video_source import (
    VideoApiConfig,
    VideoApiSource,
    VideoSourceConfigError,
    cycle_idempotency_key,
)


def test_video_api_config_from_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("VIDEO_ACCESS_URL", "http://127.0.0.1:8082")
    monkeypatch.setenv("PANEL_VIDEO_ACCESS_TOKEN", "example_token")
    monkeypatch.setenv("PANEL_VIDEO_ACCESS_TIMEOUT", "15.5")

    cfg = VideoApiConfig.from_env()
    assert cfg.url == "http://127.0.0.1:8082"
    assert cfg.token == "example_token"
    assert cfg.timeout == 15.5


def test_video_api_config_missing_token(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("PANEL_VIDEO_ACCESS_TOKEN", raising=False)
    monkeypatch.delenv("VIDEO_ACCESS_TOKEN_PANEL", raising=False)
    with pytest.raises(VideoSourceConfigError):
        VideoApiConfig.from_env()


def test_cycle_idempotency_key() -> None:
    key1 = cycle_idempotency_key("req-12345")
    assert key1 == "panel:cycle:req-12345:start"

    # Special characters sanitization
    key2 = cycle_idempotency_key("req:123/bad#chars")
    assert key2.startswith("panel:cycle:req-123-bad-chars:start")


def test_video_api_source_status() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/status"
        return httpx.Response(
            200,
            json={
                "version": "1.0.0",
                "mode": "shadow",
                "state": "idle",
                "last_cycle": {"started_at": "2026-11-02T12:00:00Z"},
                "requests_by_status": {"done": 10, "waiting_documents": 2},
                "requests_by_verdict": {"PASS": 8, "REVIEW": 4},
                "dependencies": [{"name": "bitrix-gateway", "ok": True}],
                "uptime_seconds": 3600,
            },
        )

    transport = httpx.MockTransport(handler)
    from video_access import AuthenticatedClient

    mock_client = AuthenticatedClient(base_url="http://test-video:8082", token="example-token")
    mock_client._client = httpx.Client(transport=transport, base_url="http://test-video:8082")

    cfg = VideoApiConfig(url="http://test-video:8082", token="example-token", timeout=10.0)
    source = VideoApiSource(cfg, http_client=mock_client)
    st = source.status()

    assert st["stats"]["total"] == 12
    assert st["stats"]["pass"] == 8
    assert st["stats"]["review"] == 4
    assert st["mode"] == "shadow"


def test_video_api_source_trigger_conflict() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/cycles"
        return httpx.Response(
            409,
            headers={"content-type": "application/problem+json"},
            json={
                "type": "about:blank",
                "title": "Цикл уже выполняется",
                "status": 409,
                "code": "cycle_running",
                "detail": "Фоновый цикл сейчас выполняется",
            },
        )

    transport = httpx.MockTransport(handler)
    from video_access import AuthenticatedClient

    mock_client = AuthenticatedClient(base_url="http://test-video:8082", token="example-token")
    mock_client._client = httpx.Client(transport=transport, base_url="http://test-video:8082")

    cfg = VideoApiConfig(url="http://test-video:8082", token="example-token", timeout=10.0)
    source = VideoApiSource(cfg, http_client=mock_client)

    res = source.trigger_cycle("manual")
    assert res["ok"] is False
    assert res["status"] == 409
    assert res["code"] == "conflict"


def _request_item(deal_id: int) -> dict[str, object]:
    return {
        "deal_id": deal_id,
        "form_id": "ipeye_access",
        "status": "done",
        "mode": "shadow",
        "reasons": [],
        "attempts": 0,
        "created_at": "2026-11-02T12:00:00Z",
        "updated_at": "2026-11-02T12:00:00Z",
        "verdict": "PASS",
    }


def test_video_api_source_deals_stops_at_limit() -> None:
    """deals() не тянет всю таблицу: обход прекращается, набрав предел."""
    from video_access import AuthenticatedClient

    pages: list[int] = []

    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/v1/requests"
        size = int(request.url.params["limit"])
        pages.append(size)
        # Страница полна и обещает следующую — без предела обход был бы вечным.
        return httpx.Response(
            200,
            json={"items": [_request_item(i) for i in range(size)], "next_cursor": "c"},
        )

    transport = httpx.MockTransport(handler)
    mock_client = AuthenticatedClient(base_url="http://test-video:8082", token="example-token")
    mock_client._client = httpx.Client(transport=transport, base_url="http://test-video:8082")
    source = VideoApiSource(
        VideoApiConfig(url="http://test-video:8082", token="example-token", timeout=10.0),
        http_client=mock_client,
    )

    rows = source.deals(limit=15)
    assert len(rows) == 15
    # Всего одна страница: запрошено ровно столько, сколько нужно панели.
    assert pages == [15]
