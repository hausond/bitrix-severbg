#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
srvcodes.py — сервисные коды панелей домофонов Beward (DKS20211).

Раздел веб-интерфейса «Настройки → Домофон → Сервисные коды» — 7 служебных
операций, каждая со своим кодом и паролем (нужны для восстановления панели
после сброса/замены). Панель отдаёт/принимает их через CGI:

  GET  /cgi-bin/srvcodes_cgi?action=get
       → RfidScanActive/Code/Password, NetInfo..., StaticIp..., NetReset...,
         AdminReset..., FullReset..., DoorCodeAdd... (плюс SaveNetCfgActive,
         SaveAptCfgActive — флаги без кода/пароля)
  GET  /cgi-bin/srvcodes_cgi?action=set&<поля>  — запись (проверено no-op: 200 OK)

ЧТЕНИЕ безопасно. ЗАПИСЬ выполняется только по явному действию из панели.
Секреты (Code/Password) наружу не логируются.
"""
from __future__ import annotations

import base64
import os
import secrets
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from devices import all_devices, by_id, creds  # noqa: E402

SRVCODES_CGI = "/cgi-bin/srvcodes_cgi"

# 7 сервисных операций: ключ панели → русская подпись.
# Порядок — как в веб-интерфейсе панели.
OPERATIONS: list[tuple[str, str]] = [
    ("RfidScan", "Добавление ключей"),
    ("NetInfo", "Сетевая информация на дисплее"),
    ("StaticIp", "Задать статический IP-адрес"),
    ("NetReset", "Сброс настроек сети"),
    ("AdminReset", "Сброс пароля администратора"),
    ("FullReset", "Сброс всех настроек по умолчанию"),
    ("DoorCodeAdd", "Добавление кодов открытия двери"),
]
OP_KEYS = [k for k, _ in OPERATIONS]
OP_LABELS = dict(OPERATIONS)
# Дополнительные флаги панели без кода/пароля.
FLAG_KEYS = ["SaveNetCfg", "SaveAptCfg"]


def _basic(user: str, pwd: str) -> str:
    return base64.b64encode(f"{user}:{pwd}".encode()).decode()


def _get(host: str, path: str, user: str, pwd: str,
         timeout: float = 12.0) -> tuple[int | None, bytes]:
    req = urllib.request.Request(f"http://{host}{path}", headers={
        "Authorization": "Basic " + _basic(user, pwd),
        "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(100_000)
    except urllib.error.HTTPError as e:
        return e.code, e.read(20_000)
    except Exception:  # noqa: BLE001
        return None, b""


def _parse_kv(raw: bytes) -> dict[str, str]:
    """Разбор ответа CGI вида key=value (построчно)."""
    out: dict[str, str] = {}
    for line in raw.decode("utf-8", "replace").replace("\r", "\n").split("\n"):
        line = line.strip()
        if "=" in line:
            k, _, v = line.partition("=")
            out[k.strip()] = v.strip()
    return out


def generate_codes(current: dict[str, dict[str, str]] | None = None, digits: int = 6) -> dict[str, dict[str, str]]:
    """Генерирует новые Code и Password для всех 7 операций (по 6 цифр).

    Состояние Active берётся из current (если задано), иначе 'open'.
    Результат — тот же формат, что read_service_codes().codes.
    """
    cur = current or {}
    low = 10 ** (digits - 1)
    span = 9 * low  # диапазон [10^(d-1), 10^d)

    def new_pin() -> str:
        return str(secrets.randbelow(span) + low)

    out: dict[str, dict[str, str]] = {}
    for key in OP_KEYS:
        active = str((cur.get(key) or {}).get("active", "") or "open")
        out[key] = {"active": active, "code": new_pin(), "password": new_pin()}
    return out


def read_service_codes(host: str, user: str, pwd: str) -> dict[str, Any]:
    """Читает сервисные коды панели. Возвращает {"ok":bool, "codes": {...}, ...}.

    Формат codes — по операциям:
      {"RfidScan": {"active": "open", "code": "158369", "password": "example-965487"}, ...}
    """
    st, raw = _get(host, f"{SRVCODES_CGI}?action=get", user, pwd)
    if st != 200:
        return {"ok": False, "status": st, "error": "нет ответа CGI сервисных кодов", "codes": {}}
    kv = _parse_kv(raw)
    if not kv:
        return {"ok": False, "status": st, "error": "пустой ответ панели", "codes": {}}
    codes: dict[str, dict[str, str]] = {}
    for key in OP_KEYS:
        codes[key] = {
            "active": kv.get(f"{key}Active", ""),
            "code": kv.get(f"{key}Code", ""),
            "password": kv.get(f"{key}Password", ""),
        }
    flags = {fk: kv.get(f"{fk}Active", "") for fk in FLAG_KEYS}
    return {"ok": True, "status": st, "codes": codes, "flags": flags}


def write_service_codes(host: str, user: str, pwd: str,
                        codes: dict[str, dict[str, str]]) -> dict[str, Any]:
    """Пишет сервисные коды в панель (action=set).

    codes — те же операции, что возвращает read_service_codes. Неизвестные ключи
    игнорируются. Пустые значения не отправляются (панель требует непустой Code/Password).
    """
    params: list[tuple[str, str]] = []
    for key in OP_KEYS:
        item = codes.get(key) or {}
        active = str(item.get("active", "") or "").strip()
        code = str(item.get("code", "") or "").strip()
        password = str(item.get("password", "") or "").strip()
        if active:
            params.append((f"{key}Active", active))
        if code:
            params.append((f"{key}Code", code))
        if password:
            params.append((f"{key}Password", password))
    if not params:
        return {"ok": False, "error": "нечего записывать: пустой набор кодов"}
    qs = urllib.parse.urlencode(params)
    st, raw = _get(host, f"{SRVCODES_CGI}?action=set&{qs}", user, pwd)
    text = raw.decode("utf-8", "replace").strip()
    # Панель на успех отвечает 200 со «страницей» без сообщения (проверено на живой
    # панели: action=set → 200 OK). Требовать в теле «ok»/«success» нельзя — тело пустое
    # или это HTML, и успешная запись помечалась бы ошибкой (как в mifare.import_csv).
    return {"ok": st == 200, "status": st, "resp": text[:200]}


def read_for_devices(devs: list[dict[str, Any]] | None = None) -> list[dict[str, Any]]:
    """Читает сервисные коды со всех панелей (или указанных). Возвращает список по панелям."""
    result = []
    for dev in (devs if devs is not None else all_devices()):
        user, pwd = creds(dev)
        data = read_service_codes(dev["host"], user, pwd)
        result.append({
            "id": dev.get("id"),
            "site": dev.get("site"),
            "entrance": dev.get("entrance"),
            "host": dev.get("host"),
            "ok": data.get("ok", False),
            "error": data.get("error", ""),
            "codes": data.get("codes", {}),
            "flags": data.get("flags", {}),
        })
    return result


def read_one(dev_id: str) -> dict[str, Any]:
    """Читает сервисные коды одной панели по её id."""
    dev = by_id(dev_id)
    if not dev:
        return {"ok": False, "error": "панель не найдена", "codes": {}}
    user, pwd = creds(dev)
    data = read_service_codes(dev["host"], user, pwd)
    data["id"] = dev.get("id")
    data["site"] = dev.get("site")
    data["entrance"] = dev.get("entrance")
    data["host"] = dev.get("host")
    return data
