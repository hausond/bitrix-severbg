#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
client.py — клиент панелей Beward (ТОЛЬКО ЧТЕНИЕ).

Читает системную информацию, сеть и SIP-настройки через CGI-API панели.
Никаких изменяющих запросов (только `action=get`).
"""
from __future__ import annotations

import base64
import os
import socket
import sys
import time
import urllib.error
import urllib.request
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from devices import creds, all_devices  # noqa: E402


def tcp_ok(host: str, port: int = 80, timeout: float = 1.5) -> tuple[bool, float | None]:
    t0 = time.time()
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True, round((time.time() - t0) * 1000, 1)
    except OSError:
        return False, None


def cgi_get(host: str, path: str, user: str, pwd: str,
            timeout: float = 6.0) -> dict[str, str]:
    """GET CGI, разбор в key=value (построчно). Пусто — при ошибке."""
    url = f"http://{host}{path}"
    tok = base64.b64encode(f"{user}:{pwd}".encode()).decode()
    req = urllib.request.Request(url, headers={
        "Authorization": "Basic " + tok, "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read(200_000).decode("utf-8", "replace")
    except Exception:  # noqa: BLE001
        return {}
    out: dict[str, str] = {}
    for line in raw.replace("\r", "\n").split("\n"):
        line = line.strip()
        if "=" in line:
            k, _, v = line.partition("=")
            out[k.strip()] = v.strip()
    return out


def _int(v: Any, default: int = 0) -> int:
    try:
        return int(str(v).strip())
    except (TypeError, ValueError):
        return default


def check_device(d: dict) -> dict[str, Any]:
    """Полная проверка одной панели (чтение)."""
    host = d["host"]
    user, pwd = creds(d)
    ok, ms = tcp_ok(host)
    res: dict[str, Any] = {
        "id": d["id"], "site": d["site"], "entrance": d["entrance"],
        "host": host, "online": False, "tcp_ms": ms,
        "model": "", "software": "", "web": "", "device_id": "",
        "mac": "", "hostname": "", "uptime": "",
        "error": "",
    }
    # ВАЖНО: SIP-параметры НЕ читаем и НЕ логируем (по требованию заказчика).
    if not ok:
        res["error"] = "нет связи"
        return res

    sysinfo = cgi_get(host, "/cgi-bin/systeminfo_cgi?action=get", user, pwd)
    if not sysinfo:
        res["error"] = "нет ответа CGI (проверьте пароль)"
        return res
    res["online"] = True
    res["model"] = sysinfo.get("DeviceModel", "")
    res["software"] = sysinfo.get("SoftwareVersion", "")
    res["web"] = sysinfo.get("WebVersion", "")
    res["device_id"] = sysinfo.get("DeviceID", "")
    res["uptime"] = sysinfo.get("UpTime", "")

    net = cgi_get(host, "/cgi-bin/network_cgi?action=get", user, pwd)
    res["mac"] = net.get("MACAddress", "")
    res["hostname"] = net.get("HostName", "")
    return res


def check_all() -> list[dict]:
    """Проверка всех панелей (последовательно — их немного)."""
    return [check_device(d) for d in all_devices()]


if __name__ == "__main__":
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    import json
    out = check_all()
    onl = sum(1 for x in out if x["online"])
    print(f"Панелей: {len(out)}, онлайн: {onl}")
    for x in out:
        st = "OK " if x["online"] else "нет"
        print(f"[{st}] {x['site']:32} {x['entrance']:10} {x['host']:15} "
              f"{x['model']:28} {x['uptime']:16} {x['error']}")
