#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
mifare.py — метки Mifare панелей Beward (Настройки → Метки Mifare → Основные).

Раздел веб-интерфейса: список прописанных ключей/карт (до 177 меток) и кнопки
Export/Import (файл CSV). Панель отдаёт/принимает их так:

  action=list   GET /cgi-bin/mifare_cgi?action=list
                → KeyN, TypeN, ProtectedModeN, CipherIndexN, CodeN, SectorN,
                  ApartmentN, OwnerN, AutoPersonalizeN, ServiceN, IndexN (N=1..177)
  action=get    GET /cgi-bin/mifare_cgi?action=get   — настройки раздела
  Export        POST /webs/sysMifareEx (multipart, optype=4) → CSV (dks_mifare.csv)
  Import        POST /webs/sysMifareEx (multipart, optype=3, поле filename=CSV)

CSV-формат (без заголовка), 12 колонок, проверено на живой панели:
  UID,Type,ProtectedMode,CipherIndex,Code,Sector,Apartment,Owner,AutoPersonalize,Service,Index,?
  пример: 0000007340E074,1,0,0,0,0,0,1,0,,0,0

ЧТЕНИЕ и Export безопасны. Import (запись в панель) — только по явному действию.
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
from devices import all_devices, by_id, creds  # noqa: E402

MIFARE_CGI = "/cgi-bin/mifare_cgi"
SYS_MIFARE_EX = "/webs/sysMifareEx"
OP_EXPORT = "4"
OP_IMPORT = "3"

# Поля одной метки в ответе action=list.
CARD_FIELDS = ["Key", "Type", "ProtectedMode", "CipherIndex", "Code", "Sector",
               "Apartment", "Owner", "AutoPersonalize", "Service", "Index"]
# Верхняя граница на всякий случай (панель отдаёт переменное число меток,
# ранее жёстко читались только Key1..177 — из-за этого счёт «залипал» на 177).
MAX_CARDS = 2048


def _basic(user: str, pwd: str) -> str:
    return base64.b64encode(f"{user}:{pwd}".encode()).decode()


def _get(host: str, path: str, user: str, pwd: str,
         timeout: float = 20.0) -> tuple[int | None, bytes]:
    req = urllib.request.Request(f"http://{host}{path}", headers={
        "Authorization": "Basic " + _basic(user, pwd),
        "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(4_000_000)
    except urllib.error.HTTPError as e:
        return e.code, e.read(100_000)
    except Exception:  # noqa: BLE001
        return None, b""


def read_settings(host: str, user: str, pwd: str) -> dict[str, str]:
    """Настройки раздела «Основные» (ScanCode, AutoCollectKeys, KeyAddCompare и др.)."""
    st, raw = _get(host, f"{MIFARE_CGI}?action=get", user, pwd)
    if st != 200:
        return {}
    out: dict[str, str] = {}
    for line in raw.decode("utf-8", "replace").replace("\r", "\n").split("\n"):
        line = line.strip()
        if "=" in line:
            k, _, v = line.partition("=")
            out[k.strip()] = v.strip()
    return out


def list_cards_checked(host: str, user: str, pwd: str) -> tuple[bool, list[dict[str, Any]]]:
    """Список меток панели с признаком успеха: (ok, cards).

    ok=False — панель не ответила (нет сети, 401, таймаут): это НЕ значит «меток нет».
    Разделяет «пусто» и «ошибка чтения» — вызывающий не должен затирать сохранённый
    резерв ключей пустым списком при недоступной панели.
    """
    st, raw = _get(host, f"{MIFARE_CGI}?action=list", user, pwd)
    if st != 200:
        return False, []
    kv: dict[str, str] = {}
    max_n = 0
    for line in raw.decode("utf-8", "replace").replace("\r", "\n").split("\n"):
        line = line.strip()
        if "=" in line:
            k, _, v = line.partition("=")
            k = k.strip()
            kv[k] = v.strip()
            m = re.fullmatch(r"Key(\d+)", k)
            if m:
                max_n = max(max_n, int(m.group(1)))
    # Реальное число блоков — по данным панели (раньше был жёсткий предел 177,
    # из-за чего счёт обрезался). MAX_CARDS — только верхняя страховка.
    upper = min(max_n, MAX_CARDS)
    cards: list[dict[str, Any]] = []
    for i in range(1, upper + 1):
        key = kv.get(f"Key{i}", "")
        apt = kv.get(f"Apartment{i}", "0")
        code = kv.get(f"Code{i}", "00000000")
        cipher = kv.get(f"CipherIndex{i}", "0")
        # метка непустая, если есть ключ (UID), квартира, код или свой шифр
        if not key and apt in ("", "0") and code in ("", "00000000") and cipher in ("", "0"):
            continue
        item = {f.lower(): kv.get(f"{f}{i}", "") for f in CARD_FIELDS}
        item["index"] = kv.get(f"Index{i}", str(i))
        cards.append(item)
    return True, cards


def list_cards(host: str, user: str, pwd: str) -> list[dict[str, Any]]:
    """Список меток панели (только непустые). Ошибка чтения — пустой список.

    Для случаев, где нужно отличить «меток нет» от «панель недоступна», есть
    list_cards_checked().
    """
    return list_cards_checked(host, user, pwd)[1]


def _multi(fields: dict[str, str], filename: str = "", file_bytes: bytes = b"",
           file_field: str = "filename") -> tuple[bytes, str]:
    """Собирает multipart/form-data (при необходимости — с файлом)."""
    boundary = "----parkingMifareBoundary7MA4YWxkTrZu0gW"
    parts: list[bytes] = []
    for k, v in fields.items():
        parts.append(f"--{boundary}\r\nContent-Disposition: form-data; name=\"{k}\"\r\n\r\n{v}\r\n".encode("utf-8"))
    if file_bytes:
        parts.append(
            f"--{boundary}\r\nContent-Disposition: form-data; name=\"{file_field}\"; "
            f"filename=\"{filename}\"\r\nContent-Type: text/csv\r\n\r\n".encode("utf-8")
        )
        parts.append(file_bytes)
        parts.append(b"\r\n")
    parts.append(f"--{boundary}--\r\n".encode("utf-8"))
    return b"".join(parts), boundary


def _post(host: str, path: str, user: str, pwd: str, body: bytes, boundary: str,
          timeout: float = 60.0) -> tuple[int | None, bytes, dict[str, str]]:
    req = urllib.request.Request(f"http://{host}{path}", data=body, method="POST", headers={
        "Authorization": "Basic " + _basic(user, pwd),
        "Content-Type": f"multipart/form-data; boundary={boundary}",
        "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(4_000_000), dict(r.headers)
    except urllib.error.HTTPError as e:
        return e.code, e.read(100_000), dict(e.headers or {})
    except Exception:  # noqa: BLE001
        return None, b"", {}


def export_csv(host: str, user: str, pwd: str) -> dict[str, Any]:
    """Выгружает метки из панели в CSV (только чтение на стороне панели)."""
    body, boundary = _multi({"optype": OP_EXPORT, "curpage": "1", "maxcipher": "1",
                             "person": "0", "scan": "0", "isextcode": "0"})
    st, data, headers = _post(host, SYS_MIFARE_EX, user, pwd, body, boundary)
    if st != 200 or not data:
        return {"ok": False, "status": st, "error": "панель не отдала CSV"}
    name = "dks_mifare.csv"
    cd = headers.get("Content-Disposition", "")
    if "filename=" in cd:
        name = cd.split("filename=")[-1].strip().strip('"')
    return {"ok": True, "status": st, "filename": name, "csv": data.decode("utf-8", "replace")}


def import_csv(host: str, user: str, pwd: str, csv_bytes: bytes,
               filename: str = "dks_mifare.csv") -> dict[str, Any]:
    """Загружает CSV меток в панель (Import, optype=3). Только по явному действию."""
    body, boundary = _multi({"optype": OP_IMPORT, "maxcipher": "1", "scan": "0",
                             "person": "0", "isextcode": "0", "seldir": "0"},
                            filename=filename, file_bytes=csv_bytes)
    st, data, _ = _post(host, SYS_MIFARE_EX, user, pwd, body, boundary)
    text = data.decode("utf-8", "replace").strip()
    # панель на успех отвечает страницей без сообщения об ошибке; считаем успех при 200
    return {"ok": st == 200, "status": st, "resp": text[:200]}


def scan_set(host: str, user: str, pwd: str, on: bool) -> dict[str, Any]:
    """Включает/выключает режим чтения («Сканировать»): action=set&ScanModeActive=on|off.

    В этом режиме панель записывает ключ, который к ней подносят (по одному).
    """
    val = "on" if on else "off"
    st, raw = _get(host, f"{MIFARE_CGI}?action=set&ScanModeActive={val}", user, pwd)
    text = raw.decode("utf-8", "replace").strip()
    return {"ok": st == 200, "status": st, "scan_mode": val, "resp": text[:200]}


def scan_status(host: str, user: str, pwd: str) -> dict[str, Any]:
    """Текущее состояние режима чтения и число меток (для отслеживания новой записи)."""
    cfg = read_settings(host, user, pwd)
    cards = list_cards(host, user, pwd)
    return {
        "ok": bool(cfg),
        "scan_mode": cfg.get("ScanModeActive", "off"),
        "count": len(cards),
    }


def read_for_devices(devs: list[dict[str, Any]] | None = None) -> list[dict[str, Any]]:
    """Читает метки со всех панелей (или указанных).

    ok=True только если панель ответила; при недоступной панели ok=False и cards
    пусты — сохранённый резерв ключей затирать нельзя.
    """
    result = []
    for dev in (devs if devs is not None else all_devices()):
        user, pwd = creds(dev)
        ok, cards = list_cards_checked(dev["host"], user, pwd)
        result.append({
            "id": dev.get("id"),
            "site": dev.get("site"),
            "entrance": dev.get("entrance"),
            "host": dev.get("host"),
            "ok": ok,
            "count": len(cards) if ok else 0,
            "cards": cards,
        })
    return result


def read_one(dev_id: str) -> dict[str, Any]:
    """Метки одной панели по её id."""
    dev = by_id(dev_id)
    if not dev:
        return {"ok": False, "error": "панель не найдена", "cards": []}
    user, pwd = creds(dev)
    ok, cards = list_cards_checked(dev["host"], user, pwd)
    return {"ok": ok, "id": dev.get("id"), "site": dev.get("site"),
            "entrance": dev.get("entrance"), "host": dev.get("host"),
            "count": len(cards) if ok else 0, "cards": cards,
            "error": "" if ok else "панель не ответила на чтение меток"}
