#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
devices.py — справочник домофонов Beward (панели вызова по подъездам).

Данные (адрес, подъезд, IP, пароль) читаются из переменной окружения
INTERCOM_DEVICES (JSON-список). Пароли и адреса не хранятся в коде.

Режим по умолчанию — ТОЛЬКО ЧТЕНИЕ.
"""

from __future__ import annotations

import json
import os


def _find_env_value(key: str) -> str:
    val = os.environ.get(key, "").strip()
    if val:
        return val
    here = os.path.dirname(os.path.abspath(__file__))
    candidates = [
        os.path.join(os.getcwd(), ".env"),
        os.path.abspath(os.path.join(here, "..", ".env")),
        os.path.abspath(os.path.join(here, "..", "..", ".env")),
    ]
    for env_path in candidates:
        if os.path.isfile(env_path):
            try:
                with open(env_path, "r", encoding="utf-8", errors="replace") as fh:
                    for line in fh:
                        line = line.strip()
                        if line.startswith(f"{key}="):
                            v = line[len(f"{key}="):].strip()
                            if (v.startswith("'") and v.endswith("'")) or (v.startswith('"') and v.endswith('"')):
                                v = v[1:-1]
                            return v
            except Exception:
                pass
    return ""


def _load_from_env() -> list[dict]:
    """Панели из переменной окружения INTERCOM_DEVICES."""
    raw = _find_env_value("INTERCOM_DEVICES")
    if not raw:
        return []
    try:
        data = json.loads(raw)
        if isinstance(data, list):
            return data
    except Exception:
        pass
    return []


def _load_from_db() -> list[dict]:
    """Панели, добавленные через панель управления (таблица intercom_devices)."""
    import os
    import sqlite3

    path = os.environ.get("PANEL_DB_PATH", "").strip()
    if not path:
        cand = os.path.join(os.getcwd(), "data", "panel.db")
        path = cand if os.path.isfile(cand) else ""
    if not path or not os.path.isfile(path):
        return []
    try:
        con = sqlite3.connect(path)
        con.row_factory = sqlite3.Row
        try:
            rows = con.execute(
                "SELECT site, entrance, host, user, password, ktotam_idi, kind FROM intercom_devices"
            ).fetchall()
        except sqlite3.OperationalError:
            rows = []
        con.close()
    except Exception:  # noqa: BLE001
        return []
    out = []
    for r in rows:
        out.append({
            "site": r["site"], "entrance": r["entrance"], "host": r["host"],
            "user": r["user"] or "admin", "password": r["password"] or "",
            "ktotam_idi": r["ktotam_idi"] or "", "kind": r["kind"] or "beward",
            "source": "db",
        })
    return out


def load_devices() -> list[dict]:
    """Список панелей: из БД (добавленные через UI) + из окружения INTERCOM_DEVICES.

    При совпадении host запись из БД имеет приоритет (её можно править в панели).
    """
    merged: dict[str, dict] = {}
    for d in _load_from_env():
        d = {**d, "source": d.get("source", "env")}
        merged[d.get("host", "")] = d
    for d in _load_from_db():
        merged[d.get("host", "")] = d  # БД перекрывает env
    return [d for h, d in merged.items() if h]


DEVICES: list[dict] = load_devices()


def device_id(d: dict) -> str:
    """Стабильный id устройства: host без точек."""
    host = d.get("host", "")
    return "iw-" + host.replace(".", "-")


def creds(d: dict) -> tuple[str, str]:
    """(логин, пароль) устройства без значений по умолчанию для паролей."""
    return d.get("user", "admin"), d.get("password", "")


def all_devices() -> list[dict]:
    """Список устройств с добавленным id."""
    return [{**d, "id": device_id(d)} for d in load_devices()]


def by_id(dev_id: str) -> dict | None:
    for d in all_devices():
        if d.get("id") == dev_id:
            return d
    return None


def sites() -> list[str]:
    seen: list[str] = []
    for d in load_devices():
        s = d.get("site")
        if s and s not in seen:
            seen.append(s)
    return seen


if __name__ == "__main__":
    ds = all_devices()
    print(f"Домофонов: {len(ds)} | объектов: {len(sites())}")
    for s in sites():
        n = sum(1 for d in ds if d.get("site") == s)
        print(f"  {s}: {n} подъездов")
