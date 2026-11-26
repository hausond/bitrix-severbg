"""
test_sales.py — экономия памяти в статистике продаж (parking.sales.collect).

Движок всё равно останавливается на max_deals, поэтому у воронки запрашивается
столько сделок, сколько ещё осталось обработать, а не весь hard_limit (20 000).
"""

from __future__ import annotations

from typing import Any

from parking.sales import collect


class FakeSalesClient:
    """Клиент Битрикс24 для collect: помнит запрошенные пределы воронки."""

    def __init__(self, deals_per_category: int = 100) -> None:
        self.limits: list[int] = []
        self._deals_per_category = deals_per_category

    def category_ids(self) -> list[int]:
        return [1]

    def category_deals(self, category: int, select: list[str], hard_limit: int = 20000) -> list[dict]:
        self.limits.append(hard_limit)
        return [
            {"id": i, "stageId": "C1:WON", "createdTime": "2026-11-01T10:00:00+03:00"}
            for i in range(self._deals_per_category)
        ]

    def deal_product_rows(self, deal_id: int) -> list[dict[str, Any]]:
        return [{"PRODUCT_NAME": "Парковка", "PRICE": 100.0, "QUANTITY": 1.0}]


def test_collect_requests_only_budget() -> None:
    """Запрашивается ровно max_deals сделок, а не весь предел воронки."""
    client = FakeSalesClient(deals_per_category=1000)
    res = collect(categories=[1], max_deals=5, client=client)

    assert res["ok"] is True
    assert client.limits == [5]
    assert res["deals_scanned"] == 5


def test_collect_splits_budget_across_categories() -> None:
    """Остаток предела распределяется между воронками, суммарно не больше max_deals."""
    client = FakeSalesClient(deals_per_category=1000)
    res = collect(categories=[1, 2, 3], max_deals=6, client=client)

    assert res["ok"] is True
    assert sum(client.limits) <= 6
    assert res["deals_scanned"] == 6
