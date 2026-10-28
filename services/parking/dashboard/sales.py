#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
sales.py — статистика продаж по услугам из Битрикс24 (только чтение).

Услуга берётся из товарных позиций сделки (crm.deal.productrows.get):
PRODUCT_NAME, PRICE, QUANTITY. «Продажа» = сделка на успешной стадии
(stageId содержит WON). Итог = сумма opportunity по товарной позиции.

Модуль возвращает агрегаты:
  - по каждой услуге: число продаж, количество, выручка;
  - по услуге в разрезе месяцев (для подробной динамики);
  - общий итог и разбивка по воронкам.

Только stdlib. Веб-хук — из b24_client.load_webhook().
"""

from __future__ import annotations

import datetime
import os
import sys
from typing import Any

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

import b24_client as b  # noqa: E402


def _is_won(stage: str) -> bool:
    return "WON" in (stage or "").upper()


def _parse_dt(val: object) -> datetime.datetime | None:
    """Дата сделки: ISO-строка '2026-10-27T06:58:59+03:00' или unixtime."""
    if val is None or val == "":
        return None
    if isinstance(val, (int, float)):
        try:
            return datetime.datetime.fromtimestamp(int(val))
        except (ValueError, OSError, OverflowError):
            return None
    s = str(val).strip()
    if not s:
        return None
    # универсальный разбор ISO с часовым поясом
    try:
        return datetime.datetime.fromisoformat(s)
    except ValueError:
        pass
    for fmt in ("%Y-%m-%dT%H:%M:%S%z", "%Y-%m-%dT%H:%M:%S",
                "%Y-%m-%d %H:%M:%S", "%Y-%m-%d"):
        try:
            return datetime.datetime.strptime(s, fmt)
        except ValueError:
            continue
    return None


def _month(val: object) -> str:
    """Месяц 'YYYY-MM' из даты сделки (ISO-строка или unixtime)."""
    dt = _parse_dt(val)
    return dt.strftime("%Y-%m") if dt else ""


def _iter_deals(cli, category: int, hard_limit: int = 20000) -> list[dict]:
    """Все сделки воронки с постраничной выборкой (crm.item.list)."""
    out: list[dict] = []
    start = 0
    while len(out) < hard_limit:
        res = cli.call("crm.item.list", {
            "entityTypeId": 2, "select": ["id", "stageId", "opportunity",
                                          "createdTime", "categoryId"],
            "filter": {"categoryId": category},
            "order": {"id": "DESC"}, "start": start,
        })
        items = (res.get("result", {}) or {}).get("items", []) or []
        if not items:
            break
        out.extend(items)
        nxt = res.get("next")
        if nxt is None:
            break
        start = int(nxt)
    return out


def collect(webhook: str = "", categories: list[int] | None = None,
            months: int = 0, only_won: bool = True,
            max_deals: int = 2000) -> dict[str, Any]:
    """Собирает статистику продаж по услугам.

    months>0 — ограничить последними N месяцами (по createdTime).
    Возвращает {services:[...], months:[...], rows:[...], totals:{...}}.
    """
    hook = webhook or b.load_webhook(os.path.join(HERE, "..", ".env"))
    if not hook:
        return {"error": "не найден B24_WEBHOOK_URL"}
    cli = b.B24Client(hook)

    if categories is None:
        cats = cli.categories()
        items = (cats.get("result", {}) or {}).get("categories", []) or []
        categories = [int(c.get("id")) for c in items]
        if 0 not in categories:
            categories.insert(0, 0)

    since: datetime.datetime | None = None
    if months > 0:
        now = datetime.datetime.now()
        y, m = now.year, now.month - (months - 1)
        while m <= 0:
            m += 12
            y -= 1
        since = datetime.datetime(y, m, 1)

    services: dict[str, dict] = {}
    by_month: dict[str, dict] = {}
    cat_totals: dict[int, float] = {}
    rows: list[dict] = []
    deals_seen = 0
    errors: list[str] = []

    for cat in categories:
        deals = _iter_deals(cli, cat)
        for d in deals:
            if deals_seen >= max_deals:
                break
            deals_seen += 1
            stage = str(d.get("stageId") or "")
            if only_won and not _is_won(stage):
                continue
            ct = d.get("createdTime")
            if since is not None:
                dt = _parse_dt(ct)
                if dt is None:
                    continue
                # сравнение без учёта часового пояса
                if dt.replace(tzinfo=None) < since:
                    continue

            did = int(d.get("id"))
            pr = cli.call("crm.deal.productrows.get", {"id": did})
            prows = pr.get("result", []) or []
            if not prows:
                continue
            mon = _month(ct)
            for p in prows:
                name = (p.get("PRODUCT_NAME") or "—").strip()
                price = float(p.get("PRICE") or 0)
                qty = float(p.get("QUANTITY") or 0)
                amount = price * qty
                s = services.setdefault(name, {"service": name, "count": 0,
                                               "qty": 0.0, "amount": 0.0})
                s["count"] += 1
                s["qty"] += qty
                s["amount"] += amount
                cat_totals[cat] = cat_totals.get(cat, 0.0) + amount
                if mon:
                    bm = by_month.setdefault(mon, {})
                    bm[name] = bm.get(name, 0.0) + amount
                rows.append({"deal_id": did, "category": cat, "stage": stage,
                             "month": mon, "service": name, "qty": qty,
                             "price": price, "amount": amount})

    svc_list = sorted(services.values(), key=lambda x: x["amount"], reverse=True)
    total_amount = sum(s["amount"] for s in svc_list)
    total_count = sum(s["count"] for s in svc_list)
    mon_list = sorted(by_month.keys())

    return {
        "ok": True,
        "services": svc_list,
        "months": mon_list,
        "by_month": by_month,
        "rows": rows,
        "totals": {"amount": total_amount, "count": total_count,
                   "services": len(svc_list)},
        "categories": categories,
        "by_category": [{"category": c, "amount": a}
                        for c, a in sorted(cat_totals.items())],
        "deals_scanned": deals_seen,
        "errors": errors,
        "generated": datetime.datetime.now().strftime("%d.%m.%Y %H:%M"),
    }


def main() -> None:
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    months = 0
    if len(sys.argv) > 1:
        try:
            months = int(sys.argv[1])
        except ValueError:
            months = 0
    res = collect(months=months, max_deals=400)
    if res.get("error"):
        print("Ошибка:", res["error"])
        return
    print(f"Услуг: {res['totals']['services']} · продаж: {res['totals']['count']} · "
          f"выручка: {res['totals']['amount']:.0f} ₽")
    print(f"Сделок просканировано: {res['deals_scanned']}")
    for s in res["services"]:
        print(f"  {s['count']:>4}  {s['amount']:>12.0f} ₽  {s['service'][:70]}")


if __name__ == "__main__":
    main()
