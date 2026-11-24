#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
logs.py — чтение и разбор логов домофонов Beward (ТОЛЬКО ЧТЕНИЕ).

Логи отдаются страницей `/log0.asp` в виде обычного текста, строки вида:
    2026-10-26 03:05:46 <INFO  > 0000000E74BCA0:Opening door by RFID 0000000E74BCA0

Показываются ВСЕ события лога домофона (включая SIP-ошибки регистрации),
КРОМЕ служебных запросов самой программы (`Request: /cgi-bin/...`) — они
скрываются, чтобы не засорять журнал жильцов.

ВАЖНО: это ТОЛЬКО чтение логов. Настроек/паролей SIP нигде нет — они
не читаются и не хранятся (по требованию заказчика).
"""
from __future__ import annotations

import base64
import os
import re
import sys
import urllib.error
import urllib.request
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from devices import all_devices, creds  # noqa: E402


def http_get(host: str, path: str, user: str, pwd: str, timeout: float = 15.0) -> tuple[int, str, dict[str, str]]:
    """Выполняет HTTP GET с Basic-авторизацией."""
    url = f"http://{host}{path}"
    tok = base64.b64encode(f"{user}:{pwd}".encode()).decode()
    req = urllib.request.Request(
        url,
        headers={"Authorization": f"Basic {tok}", "User-Agent": "parking-integration"},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read(1_000_000).decode("utf-8", "replace")
            return resp.status, body, dict(resp.headers)
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace") if exc.fp else ""
        return exc.code, body, dict(exc.headers or {})
    except Exception:
        return 0, "", {}

# Строка лога: "2026-10-26 03:05:46 <INFO  > текст" (пробелы в теге переменные).
_LINE_RE = re.compile(r"^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\s+<(\w+)\s*>\s*(.*)$")

# Служебные записи — это НАШИ СОБСТВЕННЫЕ запросы к панели (CGI-опрос для
# мониторинга и чтение лога). В логе жильцов они не нужны, поэтому скрываются.
_OWN_RE = re.compile(
    r"^\s*Request:\s*/?(?:cgi-bin|webs|ISAPI|log0\.asp)", re.IGNORECASE)

LOG_PATH = "/log0.asp"

# Категории событий (по тексту). Порядок важен: SIP проверяется ПЕРВЫМ,
# чтобы SIP-строки (в т.ч. «SIP registration failed») не попадали в error.
CATEGORIES = [
    ("sip", ("sip registration", "sip ", " sip", "invite", "register")),  # отдельная категория
    ("door", ("opening door", "door opened", "open door", "unlock",
              "door opened by", "door button", "door open", "door opened")),
    ("call", ("call", "dial", "ring", "visit", "calling apartment")),
    ("error", ("error", "fail", "warning", "denied", "invalid", "refuse",
               "timeout", "unable")),
]


def _categorize(text: str) -> str:
    t = text.lower()
    for cat, keys in CATEGORIES:
        if any(k in t for k in keys):
            return cat
    return "other"


def parse_log(raw: str, skip_sip: bool = False,
              skip_own: bool = True) -> list[dict[str, Any]]:
    """Разбор текста лога в список записей {ts, level, category, text}.

    skip_sip — не показывать SIP-строки (по умолчанию False: показываем всё).
    skip_own — не показывать НАШИ служебные CGI-запросы (по умолчанию True).
    """
    out: list[dict[str, Any]] = []
    for line in raw.replace("\r", "\n").split("\n"):
        line = line.strip()
        if not line:
            continue
        m = _LINE_RE.match(line)
        if not m:
            # многострочные сообщения (например OpenVPN переносит строку)
            if out and not line.startswith("20"):
                out[-1]["text"] += " " + line
            continue
        ts, level, text = m.group(1), m.group(2), m.group(3).strip()
        if skip_own and _OWN_RE.search(text):
            continue
        cat = _categorize(text)
        if skip_sip and cat == "sip":
            continue
        out.append({"ts": ts, "level": level, "category": cat, "text": text})
    return out


def read_log(host: str, user: str, pwd: str, skip_sip: bool = False,
             skip_own: bool = True) -> list[dict[str, Any]]:
    """Читает и разбирает лог панели (по умолчанию — все события, кроме наших)."""
    st, body, _ = http_get(host, LOG_PATH, user, pwd, timeout=15.0)
    if st != 200:
        return []
    return parse_log(body, skip_sip=skip_sip, skip_own=skip_own)


def read_device_log(dev: dict, skip_sip: bool = False,
                    skip_own: bool = True) -> list[dict[str, Any]]:
    user, pwd = creds(dev)
    return read_log(dev["host"], user, pwd, skip_sip=skip_sip, skip_own=skip_own)


def read_panel_time(host: str, user: str, pwd: str) -> dict[str, Any]:
    """Читает время панели (date_cgi): год..секунда, часовой пояс, NTP."""
    st, body, _ = http_get(host, "/cgi-bin/date_cgi?action=get", user, pwd, timeout=15.0)
    if st != 200 or not body:
        return {"ok": False, "status": st}
    out: dict[str, Any] = {"ok": True}
    for key in ("year", "month", "day", "hour", "minute", "second", "timezone",
                "ntpEnable", "ntpHost"):
        m = re.search(rf"^{key}=(.+)$", body, re.M)
        if m:
            out[key] = m.group(1).strip()
    return out


# Индекс часового пояса Екатеринбурга (UTC+5) в CGI BEWARD.
# ВАЖНО: значение `timezone` влияет только на режим NTP — панель синхронизирует
# часы как UTC + смещение(timezone). При timezone=21 NTP выставляет московское
# время (UTC+3) => -2ч от Екб; при timezone=25 — корректное Екб (UTC+5).
# Ручная запись времени (action=set с hour/minute/...) сохраняет значения как есть,
# независимо от timezone.
PANEL_TZ_EKB = "25"


def set_panel_time(host: str, user: str, pwd: str, *, year: int, month: int, day: int,
                   hour: int, minute: int, second: int, timezone: str = PANEL_TZ_EKB,
                   enable_ntp: bool = False) -> dict[str, Any]:
    """Записывает время в панель (кнопка «Синхронизировать время»).

    Формат: date_cgi?action=set&year=..&month=..&day=..&hour=..&minute=..&second=..
    timezone по умолчанию — PANEL_TZ_EKB (Екатеринбург). Если enable_ntp=True,
    после установки времени включается NTP (с прежним/дефолтным ntpHost) — тогда
    часы держатся сами и не «уезжают». Прежние настройки NTP читаются заранее.
    """
    before = read_panel_time(host, user, pwd)
    q = (f"/cgi-bin/date_cgi?action=set&year={year}&month={month}&day={day}"
         f"&hour={hour}&minute={minute}&second={second}")
    if timezone:
        q += f"&timezone={timezone}"
    st, body, _ = http_get(host, q, user, pwd, timeout=15.0)
    text = (body or "").strip()
    ok = st == 200 and "error" not in text.lower()
    # Включаем NTP: либо по запросу (enable_ntp), либо если он был включён до записи.
    want_ntp = bool(ok and (enable_ntp or str(before.get("ntpEnable", "")).lower() == "open"))
    if want_ntp:
        host_ntp = str(before.get("ntpHost", "")).strip() or "time.nist.gov"
        ntp_q = f"/cgi-bin/date_cgi?action=set&ntpEnable=open&ntpHost={host_ntp}"
        http_get(host, ntp_q, user, pwd, timeout=15.0)
    return {"ok": ok, "status": st, "resp": text[:200], "timezone": timezone,
            "ntp_enabled": want_ntp}


def rows_to_txt(dev: dict, rows: list[dict[str, Any]]) -> str:
    """Формирует TXT-содержимое лога (для скачивания)."""
    head = [
        f"# Лог домофона Beward",
        f"# Объект:   {dev.get('site', '')}",
        f"# Подъезд:  {dev.get('entrance', '')}",
        f"# Адрес:    {dev.get('host', '')}",
        f"# Записей:  {len(rows)}",
        f"# Выгружено: {__import__('datetime').datetime.now().isoformat(timespec='seconds')}",
        "",
    ]
    body = [f"{r['ts']}\t{r['category']}\t{r['level']}\t{r['text']}" for r in rows]
    return "\n".join(head + body) + "\n"


if __name__ == "__main__":
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass

    host = sys.argv[1] if len(sys.argv) > 1 else "11.100.10.127"
    d = next((x for x in all_devices() if x["host"] == host), None)
    if not d:
        print("устройство не найдено")
        raise SystemExit(1)
    rows = read_device_log(d)
    print(f"Лог {d['site']} / {d['entrance']} ({host}): {len(rows)} записей\n")
    for r in rows[-40:]:
        print(f"  {r['ts']} [{r['category']:5} {r['level']:6}] {r['text'][:90]}")

    from collections import Counter
    print("\nПо категориям:", dict(Counter(r["category"] for r in rows)))
