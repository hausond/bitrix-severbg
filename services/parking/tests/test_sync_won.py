"""Перевод в C1:WON: стадию не удалось прочитать — заявка не выполнена и повторяется в следующем цикле."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import pytest

from parking import sync as S
from parking.store import Store

DEAL_ID = 999001

# Заявка воронки 1 (выдуманные данные): один номер добавить, паркинг 51 → cam-mkr17-1.
DEAL = {
    "deal_id": DEAL_ID,
    "op": "add",
    "camera_id": "cam-mkr17-1",
    "park": "51",
    "place": "12",
    "adds": ["A000AA00"],
    "dels": [],
    "junk": [],
    "fio": "",
    "phone": "",
}

READ_FAILURES = [
    {"_conn_error": "bitrix-gateway недоступен (ConnectError)"},
    {"error": "upstream_unavailable", "error_description": "портал недоступен", "_http": 502},
    {"error": "QUERY_LIMIT_EXCEEDED", "_http": 503},
    {"result": {"item": {"id": DEAL_ID}}},  # ответ без стадии
]


class FakeCli:
    def __init__(self, first_read: dict[str, Any]) -> None:
        self.reads = [first_read]
        self.updates: list[int] = []
        self.stage = S.NEW_STAGE

    def get_deal(self, did: int) -> dict[str, Any]:
        if self.reads:
            return self.reads.pop(0)
        return {"result": {"item": {"id": did, "stageId": self.stage}}}

    def update_deal_stage(self, did: int, stage: str, attempt: int = 1) -> dict[str, Any]:
        self.updates.append(attempt)
        self.stage = stage
        return {"result": True, "deal_id": did, "stage": stage}


@pytest.fixture
def engine(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> S.SyncEngine:
    store = Store(tmp_path / "parking.db")
    store.upsert_deal({"deal_id": DEAL_ID, "stage_id": S.NEW_STAGE, "category_id": 1, "status": "new"})
    eng = S.SyncEngine(store, dry_run=False)
    monkeypatch.setattr(
        S,
        "apply_op",
        lambda **kw: {
            "ok": True,
            "result": "ok",
            "message": "добавлен",
            "plate": kw["plate"],
            "camera_id": kw["cam_id"],
        },
    )
    return eng


@pytest.mark.parametrize("failure", READ_FAILURES, ids=["conn", "gateway_502", "portal_limit", "no_stage"])
def test_stage_read_failure_keeps_deal_queued(engine: S.SyncEngine, failure: dict[str, Any]) -> None:
    cli = FakeCli(failure)
    engine._client = lambda: cli  # type: ignore[method-assign]

    res = engine.process_deal(dict(DEAL))

    assert res["ok"] is False and res["result"] == "error"
    assert cli.updates == [], "без прочитанной стадии перевода быть не должно"
    row = engine.store.list_deals()[0]
    assert row["status"] == "error"
    assert row["queued"] == 1, "заявка остаётся в очереди и повторится"
    assert row["moved_won"] == 0
    assert not engine.stop.is_set(), "сбой чтения — не аварийная остановка"
    assert engine.store.halt_info()["reason"] == ""

    # Следующий цикл: стадия читается — заявка переводится и выполнена.
    res = engine.process_deal(dict(DEAL))
    assert res["ok"] is True
    assert cli.updates == [1]
    row = engine.store.list_deals()[0]
    assert (row["status"], row["queued"], row["moved_won"]) == ("done", 0, 1)


def test_stage_read_exception_keeps_deal_queued(engine: S.SyncEngine) -> None:
    class Boom(FakeCli):
        def get_deal(self, did: int) -> dict[str, Any]:
            raise TimeoutError("timed out")

    cli = Boom({})
    engine._client = lambda: cli  # type: ignore[method-assign]
    res = engine.process_deal(dict(DEAL))
    assert res["result"] == "error" and cli.updates == []
    row = engine.store.list_deals()[0]
    assert (row["status"], row["queued"], row["moved_won"]) == ("error", 1, 0)


def test_run_once_counts_read_failure_as_error(engine: S.SyncEngine, monkeypatch: pytest.MonkeyPatch) -> None:
    cli = FakeCli({"_conn_error": "нет связи"})
    engine._client = lambda: cli  # type: ignore[method-assign]
    monkeypatch.setattr(engine, "read_deals", lambda stages, limit: [dict(DEAL)])
    summary = engine.run_once(limit=20)
    assert (summary["done"], summary["error"], summary["halted"]) == (0, 1, "")


def test_gateway_read_failure_keeps_deal_queued(engine: S.SyncEngine) -> None:
    """Через адаптер bitrix-gateway: 502 шлюза на getDeal — та же защита."""
    httpx = pytest.importorskip("httpx")
    from parking.adapters import b24_gateway

    def handler(request: Any) -> Any:
        if request.method == "GET" and request.url.path == f"/v1/deals/{DEAL_ID}":
            return httpx.Response(
                502,
                json={
                    "type": "about:blank",
                    "title": "портал недоступен",
                    "status": 502,
                    "code": "upstream_unavailable",
                },
                headers={"Content-Type": "application/problem+json"},
            )
        raise AssertionError(f"неожиданный запрос {request.method} {request.url.path}")

    cfg = b24_gateway.GatewayConfig(url="http://gw.example:8083", token="example-parking-token", timeout=5)
    gen = b24_gateway._load_generated()
    http = gen.AuthenticatedClient(base_url=cfg.url, token=cfg.token)
    http.set_httpx_client(httpx.Client(base_url=cfg.url, transport=httpx.MockTransport(handler)))
    cli = b24_gateway.B24GatewayClient(cfg, http_client=http)
    engine._client = lambda: cli  # type: ignore[method-assign]

    res = engine.process_deal(dict(DEAL))
    assert res["result"] == "error"
    row = engine.store.list_deals()[0]
    assert (row["status"], row["queued"], row["moved_won"]) == ("error", 1, 0)
