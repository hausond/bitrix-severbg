"""sales_report.py — генерация HTML-отчёта по продажам услуг для One Dashboard."""

from __future__ import annotations

import time
from typing import Any


def format_sales_report_html(res: dict[str, Any], months: int = 0) -> str:
    """HTML-отчёт по продажам услуг (для печати/скачивания)."""
    if res.get("error"):
        return f"<html><body><h2>Ошибка: {res['error']}</h2></body></html>"

    def esc(s: Any) -> str:
        return str(s or "").replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")

    def money(v: float) -> str:
        return f"{v:,.0f}".replace(",", " ") + " ₽"

    period = f"последние {months} мес." if months else "всё время"
    parts = [
        "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
        "<title>Статистика продаж по услугам</title>",
        "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
        "h1{font-size:20px}h2{font-size:16px;margin-top:24px}",
        "table{border-collapse:collapse;width:100%;margin-top:8px}",
        "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left}",
        "th{background:#f2f4f7}.r{text-align:right}.num{font-variant-numeric:tabular-nums}",
        ".mut{color:#666}@media print{button{display:none}}</style></head><body>",
        f"<h1>Отчёт по продажам услуг ({period})</h1>",
        f"<p class='mut'>Сделок в выборке: {res.get('deals_scanned', 0)} · "
        f"Услуг: {res.get('totals', {}).get('services', 0)} · "
        f"Продаж: {res.get('totals', {}).get('count', 0)} · "
        f"Выручка: {money(res.get('totals', {}).get('amount', 0))}</p>",
        "<h2>Сводка по услугам</h2>",
        "<table><thead><tr><th>Услуга</th><th>Воронка</th><th class='r'>Продаж</th><th class='r'>Выручка</th></tr></thead><tbody>",
    ]
    for s in res.get("services", []):
        parts.append(
            f"<tr><td><b>{esc(s.get('name'))}</b></td><td>{esc(s.get('category'))}</td>"
            f"<td class='r num'>{s.get('count', 0)}</td>"
            f"<td class='r num'><b>{money(s.get('amount', 0))}</b></td></tr>"
        )
    parts.append("</tbody></table>")

    if res.get("monthly"):
        parts.append(
            "<h2>По месяцам</h2><table><thead><tr><th>Месяц</th><th class='r'>Сделок</th><th class='r'>Выручка</th></tr></thead><tbody>"
        )
        for m in res["monthly"]:
            parts.append(
                f"<tr><td>{esc(m.get('month'))}</td><td class='r num'>{m.get('deals', 0)}</td>"
                f"<td class='r num'><b>{money(m.get('amount', 0))}</b></td></tr>"
            )
        parts.append("</tbody></table>")

    ts = time.strftime("%d.%m.%Y %H:%M")
    parts.append(f"<p class='mut' style='margin-top:24px'>Сформировано: {ts}</p></body></html>")
    return "".join(parts)
