"""
sales.py — статистика продаж по услугам из Битрикс24 (только чтение).

Услуга берётся из товарных позиций сделки (crm.deal.productrows.get):
PRODUCT_NAME, PRICE, QUANTITY. «Продажа» = сделка на успешной стадии
(stageId содержит WON). Итог = сумма PRICE × QUANTITY по товарной позиции.

Модуль возвращает агрегаты:
  - по каждой услуге: число продаж, количество, выручка;
  - по услуге в разрезе месяцев (для подробной динамики);
  - общий итог и разбивка по воронкам.

Транспорт — как у воронки 1 (B24_TRANSPORT): вебхук напрямую или bitrix-gateway
(listCategories, listDeals, listDealProductRows; чтение всех воронок — read_categories
политики вызывающего parking). Воронка, которую шлюз не разрешает, попадает в errors.
"""

from __future__ import annotations

import datetime
import sys
from typing import Any

from parking.adapters import b24_client as b

# Поля сделки для статистики (как в прежнем crm.item.list с select).
DEAL_FIELDS = ["id", "stageId", "opportunity", "createdTime", "categoryId"]


def _is_won(stage: str) -> bool:
    return "WON" in (stage or "").upper()


def _parse_dt(val: object) -> datetime.datetime | None:
    """Дата сделки: ISO-строка '2026-10-27T06:58:59+03:00' или unixtime."""
    if val is None or val == "":
        return None
    if isinstance(val, (int, float)):
        try:
            return datetime.datetime.fromtimestamp(int(val))  # noqa: DTZ006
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
    for fmt in ("%Y-%m-%dT%H:%M:%S%z", "%Y-%m-%dT%H:%M:%S", "%Y-%m-%d %H:%M:%S", "%Y-%m-%d"):
        try:
            return datetime.datetime.strptime(s, fmt)  # noqa: DTZ007
        except ValueError:
            continue
    return None


def _month(val: object) -> str:
    """Месяц 'YYYY-MM' из даты сделки (ISO-строка или unixtime)."""
    dt = _parse_dt(val)
    return dt.strftime("%Y-%m") if dt else ""


def collect(
    categories: list[int] | None = None,
    months: int = 0,
    only_won: bool = True,
    max_deals: int = 2000,
    max_won_deals: int = 0,
    client: Any = None,
) -> dict[str, Any]:
    """Собирает статистику продаж по услугам.

    months>0 — ограничить последними N месяцами (по createdTime).
    max_won_deals>0 — ограничить число выигранных сделок для запроса товарных позиций.
    client — клиент Битрикс24 (по умолчанию — b24_client.make_client()).
    Возвращает {services:[...], months:[...], rows:[...], totals:{...}} или {"error": ...},
    если нет вебхука (режим direct). Ошибка шлюза или портала — B24Error.
    """
    if client is None:
        if b.transport() == "direct" and not b.load_webhook():
            return {"error": "не найден B24_WEBHOOK_URL"}
        client = b.make_client()

    errors: list[str] = []
    if categories is None:
        categories = client.category_ids()

    since: datetime.datetime | None = None
    if months > 0:
        now = datetime.datetime.now()  # noqa: DTZ005
        y, m = now.year, now.month - (months - 1)
        while m <= 0:
            m += 12
            y -= 1
        since = datetime.datetime(y, m, 1)  # noqa: DTZ001

    services: dict[str, dict[str, Any]] = {}
    by_month: dict[str, dict[str, float]] = {}
    cat_totals: dict[int, float] = {}
    rows: list[dict[str, Any]] = []
    deals_seen = 0
    won_seen = 0

    for cat in categories:
        if 0 < max_won_deals <= won_seen or deals_seen >= max_deals:
            break
        try:
            # Читаем ровно столько, сколько ещё осталось обработать: сделки идут
            # новые сначала (id DESC), а движок всё равно остановится на max_deals.
            # Без этого в память тянулись бы все 20 000 сделок воронки.
            budget = max(1, max_deals - deals_seen)
            deals = client.category_deals(cat, DEAL_FIELDS, hard_limit=budget)
        except b.B24Forbidden as exc:
            errors.append(f"воронка {cat}: {exc}")
            continue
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

            if 0 < max_won_deals <= won_seen:
                break
            won_seen += 1

            did = int(d.get("id"))
            prows = client.deal_product_rows(did)
            if not prows:
                continue
            mon = _month(ct)
            for p in prows:
                name = (p.get("PRODUCT_NAME") or "—").strip()
                price = float(p.get("PRICE") or 0)
                qty = float(p.get("QUANTITY") or 0)
                amount = price * qty
                s = services.setdefault(name, {"service": name, "count": 0, "qty": 0.0, "amount": 0.0})
                s["count"] += 1
                s["qty"] += qty
                s["amount"] += amount
                cat_totals[cat] = cat_totals.get(cat, 0.0) + amount
                if mon:
                    bm = by_month.setdefault(mon, {})
                    bm[name] = bm.get(name, 0.0) + amount
                rows.append(
                    {
                        "deal_id": did,
                        "category": cat,
                        "stage": stage,
                        "month": mon,
                        "service": name,
                        "qty": qty,
                        "price": price,
                        "amount": amount,
                    }
                )
        if 0 < max_won_deals <= won_seen:
            break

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
        "totals": {"amount": total_amount, "count": total_count, "services": len(svc_list)},
        "categories": categories,
        "by_category": [{"category": c, "amount": a} for c, a in sorted(cat_totals.items())],
        "deals_scanned": deals_seen,
        "errors": errors,
        "generated": datetime.datetime.now().strftime("%d.%m.%Y %H:%M"),  # noqa: DTZ005
    }


def main() -> None:
    for s in (sys.stdout, sys.stderr):
        s.reconfigure(encoding="utf-8")  # type: ignore[union-attr]
    from parking.config import load_settings

    load_settings()
    months = 0
    if len(sys.argv) > 1:
        try:
            months = int(sys.argv[1])
        except ValueError:
            months = 0
    res = collect(months=months, max_deals=400)
    if res.get("error"):
        print("Ошибка:", res["error"])  # noqa: T201
        return
    print(  # noqa: T201
        f"Услуг: {res['totals']['services']} · продаж: {res['totals']['count']} · "
        f"выручка: {res['totals']['amount']:.0f} ₽"
    )
    print(f"Сделок просканировано: {res['deals_scanned']}")  # noqa: T201
    for s in res["services"]:
        print(f"  {s['count']:>4}  {s['amount']:>12.0f} ₽  {s['service'][:70]}")  # noqa: T201


if __name__ == "__main__":
    main()
