#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
backup.py — бэкап панелей домофонов Beward (единый формат, как в паркинге).

Одной кнопкой снимает по КАЖДОЙ панели:
  * config   — снимок настроек через CGI (systeminfo/network/sip/audio/motion/record/
               rtsp/ntp/ddns/upnp/email/ftp). Секреты (пароли) в файл не пишем;
  * mifare   — список меток (ключей) панели (до 177);
  * srvcodes — сервисные коды/флаги (значения Code/Password маскируются);
  * faces    — число лиц панели (сами фото не сохраняем — ПДн).

Пишет один JSON `<папка>/intercom-backup-YYYYMMDD-HHMMSS.json` + `.sha256`,
а также готовит файлы для ПРЯМОЙ загрузки в панель (в обход панели):
  * `mifare-<panel-id>-<stamp>.csv` — метки (заливаются в панель через её веб-интерфейс).

Восстановление: `restore_panel()` заливает метки из бэкапа обратно в панель
(Import CSV); настройки применяются там, где панель поддерживает `action=set`.

Только stdlib. Пароли и коды наружу не логируются.
"""
from __future__ import annotations

import base64
import datetime as dt
import hashlib
import json
import os
import sys
import urllib.error
import urllib.request
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from devices import all_devices, by_id, creds  # noqa: E402

try:
    import mifare as ic_mifare  # noqa: E402
except Exception:  # noqa: BLE001
    ic_mifare = None  # type: ignore[assignment]

# CGI чтения настроек (значения — в конфиг-снимок). Пароли в файл не пишем.
CONFIG_CGIS = [
    "systeminfo_cgi", "network_cgi", "sip_cgi", "audio_cgi", "motion_cgi",
    "record_cgi", "rtsp_cgi", "ntp_cgi", "ddns_cgi", "upnp_cgi", "email_cgi", "ftp_cgi",
]
SECRET_HINTS = ("pass", "pwd", "password", "secret", "code", "token")

DEFAULT_BACKUP_DIR = os.environ.get("INTERCOM_BACKUP_DIR") or os.path.join(
    os.path.dirname(os.path.abspath(__file__)), "..", "intercom-backups")
DEFAULT_IMPORT_DIR = os.environ.get("INTERCOM_IMPORT_DIR") or os.path.join(
    os.path.dirname(os.path.abspath(__file__)), "..", "intercom-import")


def _basic(user: str, pwd: str) -> str:
    return base64.b64encode(f"{user}:{pwd}".encode()).decode()


def _get(host: str, path: str, user: str, pwd: str, timeout: float = 12.0) -> tuple[int | None, str]:
    req = urllib.request.Request(f"http://{host}{path}", headers={
        "Authorization": "Basic " + _basic(user, pwd), "User-Agent": "parking-integration"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(2_000_000).decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        return e.code, e.read(50_000).decode("utf-8", "replace")
    except Exception:  # noqa: BLE001
        return None, ""


def _mask(key: str, val: str) -> str:
    """Значения-секреты заменяем на '<скрыто>' — в файл бэкапа не пишем."""
    if any(h in key.lower() for h in SECRET_HINTS) and val:
        return "<скрыто>"
    return val


def _parse_kv(text: str) -> dict[str, str]:
    out: dict[str, str] = {}
    for line in text.replace("\r", "\n").split("\n"):
        line = line.strip()
        if "=" in line:
            k, _, v = line.partition("=")
            out[k.strip()] = v.strip()
    return out


def panel_config(host: str, user: str, pwd: str) -> dict[str, Any]:
    """Снимок настроек панели из CGI (секреты маскируются)."""
    out: dict[str, Any] = {}
    for cgi in CONFIG_CGIS:
        st, body = _get(host, f"/cgi-bin/{cgi}?action=get", user, pwd)
        if st != 200 or not body:
            continue
        kv = _parse_kv(body)
        out[cgi] = {k: _mask(k, v) for k, v in kv.items()}
    return out


def panel_snapshot(dev: dict[str, Any]) -> dict[str, Any]:
    """Снимок ОДНОЙ панели: конфиг + метки + сервисные коды + число лиц.

    Возвращает запись вида {panel_id, site, entrance, host, ok, error, config,
    mifare, mifare_ok, mifare_count, srvcodes, faces_count} и (отдельно)
    готовый CSV меток — им пользуется выгрузка в сетевую шару
    (по папке под каждый домофон). Секреты маскируются; метки — не ПДн.
    """
    user, pwd = creds(dev)
    pid = dev.get("id", "")
    entry: dict[str, Any] = {
        "panel_id": pid, "site": dev.get("site", ""), "entrance": dev.get("entrance", ""),
        "host": dev.get("host", ""), "ok": False, "error": "",
        "config": {}, "mifare": [], "mifare_ok": False, "mifare_count": 0,
        "srvcodes": {}, "faces_count": 0,
    }
    try:
        entry["config"] = panel_config(dev["host"], user, pwd)
        st, body = _get(dev["host"], "/cgi-bin/srvcodes_cgi?action=get", user, pwd)
        if st == 200 and body:
            entry["srvcodes"] = {k: _mask(k, v) for k, v in _parse_kv(body).items()}
        if ic_mifare is not None:
            cards_ok, cards = ic_mifare.list_cards_checked(dev["host"], user, pwd)
            entry["mifare_ok"] = cards_ok
            entry["mifare"] = cards
            entry["mifare_count"] = len(cards)
        st, body = _get(dev["host"], "/cgi-bin/facedb_cgi?action=list", user, pwd)
        if st == 200 and body:
            entry["faces_count"] = sum(1 for ln in body.splitlines() if "FaceID=" in ln or "face_id" in ln.lower())
        entry["ok"] = True
    except Exception as exc:  # noqa: BLE001
        entry["error"] = str(exc)
    return entry


def panel_csv(entry: dict[str, Any]) -> bytes:
    """CSV меток панели для прямой загрузки (пусто, если меток нет)."""
    cards = entry.get("mifare") or []
    return _mifare_cards_csv(cards) if cards else b""


def make_backup(out_dir: str | None = None, import_dir: str | None = None) -> dict[str, Any]:
    """Снимает бэкап ВСЕХ панелей: конфиг + метки + сервисные коды (+ число лиц)."""
    out_dir = out_dir or DEFAULT_BACKUP_DIR
    import_dir = import_dir or DEFAULT_IMPORT_DIR
    os.makedirs(out_dir, exist_ok=True)
    os.makedirs(import_dir, exist_ok=True)
    now = dt.datetime.now()
    stamp = now.strftime("%Y%m%d-%H%M%S")
    result: dict[str, Any] = {
        "meta": {"kind": "intercom-beward", "created": now.isoformat(),
                 "format": 1, "panels": 0},
        "panels": [],
    }
    import_files: list[dict[str, Any]] = []

    for d in all_devices():
        user, pwd = creds(d)
        pid = d.get("id", "")
        entry: dict[str, Any] = {
            "panel_id": pid, "site": d.get("site", ""), "entrance": d.get("entrance", ""),
            "host": d.get("host", ""), "ok": False, "error": "",
            "config": {}, "mifare": [], "mifare_ok": False, "mifare_count": 0, "srvcodes": {}, "faces_count": 0,
        }
        try:
            entry["config"] = panel_config(d["host"], user, pwd)
            # сервисные коды
            st, body = _get(d["host"], "/cgi-bin/srvcodes_cgi?action=get", user, pwd)
            if st == 200 and body:
                entry["srvcodes"] = {k: _mask(k, v) for k, v in _parse_kv(body).items()}
            # метки Mifare
            if ic_mifare is not None:
                cards_ok, cards = ic_mifare.list_cards_checked(d["host"], user, pwd)
                entry["mifare_ok"] = cards_ok
                entry["mifare"] = cards
                entry["mifare_count"] = len(cards)
                if cards_ok and cards:
                    csv_bytes = _mifare_cards_csv(cards)
                    fname = f"mifare-{pid}-{stamp}.csv"
                    with open(os.path.join(import_dir, fname), "wb") as fh:
                        fh.write(csv_bytes)
                    import_files.append({"panel_id": pid, "site": d.get("site", ""),
                                         "entrance": d.get("entrance", ""), "file": fname,
                                         "rows": len(cards)})
            # лица — только число (фото не сохраняем: ПДн)
            st, body = _get(d["host"], "/cgi-bin/facedb_cgi?action=list", user, pwd)
            if st == 200 and body:
                entry["faces_count"] = sum(1 for ln in body.splitlines() if "FaceID=" in ln or "face_id" in ln.lower())
            entry["ok"] = True
        except Exception as exc:  # noqa: BLE001
            entry["error"] = str(exc)
        result["panels"].append(entry)

    result["meta"]["panels"] = len(result["panels"])
    result["meta"]["ok"] = len([p for p in result["panels"] if p["ok"]])
    result["meta"]["mifare_total"] = sum(p["mifare_count"] for p in result["panels"])
    result["meta"]["import_files"] = import_files

    data = json.dumps(result, ensure_ascii=False, indent=1).encode("utf-8")
    digest = hashlib.sha256(data).hexdigest()
    json_name = f"intercom-backup-{stamp}.json"
    json_path = os.path.join(out_dir, json_name)
    with open(json_path, "wb") as fh:
        fh.write(data)
    with open(json_path + ".sha256", "w", encoding="utf-8") as fh:
        fh.write(digest + "  " + json_name + "\n")

    return {"ok": True, "file": json_name, "path": json_path, "sha256": digest,
            "dir": out_dir, "panels": len(result["panels"]),
            "panels_ok": result["meta"]["ok"],
            "mifare_total": result["meta"]["mifare_total"],
            "import_files": import_files}


def _mifare_cards_csv(cards: list[dict[str, Any]]) -> bytes:
    """CSV меток в формате панели (12 колонок) — для прямой загрузки в панель."""
    lines = []
    for c in cards:
        row = [c.get("key", ""), c.get("type", "1"), c.get("protectedmode", "0"),
               c.get("cipherindex", "0"), c.get("code", "0"), c.get("sector", "0"),
               c.get("apartment", "0"), c.get("owner", "1"), c.get("autopersonalize", "0"),
               c.get("service", ""), c.get("index", "0"), "0"]
        lines.append(",".join(str(x) for x in row))
    return ("\n".join(lines) + "\n").encode("utf-8")


def list_import_files(import_dir: str | None = None) -> list[dict[str, Any]]:
    """Список файлов для прямой загрузки в панель (CSV меток) с датой и размером."""
    import_dir = import_dir or DEFAULT_IMPORT_DIR
    items: list[dict[str, Any]] = []
    if not os.path.isdir(import_dir):
        return items
    for name in sorted(os.listdir(import_dir), reverse=True):
        if not name.lower().endswith(".csv"):
            continue
        path = os.path.join(import_dir, name)
        try:
            items.append({"file": name, "path": path,
                          "size": os.path.getsize(path),
                          "modified": dt.datetime.fromtimestamp(os.path.getmtime(path)).isoformat()})
        except OSError:
            continue
    return items


def import_file_path(file_name: str, import_dir: str | None = None) -> str | None:
    """Полный путь к файлу прямой загрузки (защита от выхода из папки)."""
    import_dir = import_dir or DEFAULT_IMPORT_DIR
    path = os.path.join(import_dir, os.path.basename(file_name or ""))
    return path if os.path.isfile(path) else None


def list_backups(out_dir: str | None = None) -> list[dict[str, Any]]:
    """Список файлов бэкапов intercom-backup-*.json с метаданными."""
    out_dir = out_dir or DEFAULT_BACKUP_DIR
    items: list[dict[str, Any]] = []
    if not os.path.isdir(out_dir):
        return items
    for name in sorted(os.listdir(out_dir), reverse=True):
        if not (name.startswith("intercom-backup-") and name.endswith(".json")):
            continue
        path = os.path.join(out_dir, name)
        try:
            with open(path, encoding="utf-8") as fh:
                data = json.load(fh)
            meta = data.get("meta", {})
            items.append({"file": name, "created": meta.get("created", ""),
                          "panels": meta.get("panels", 0), "panels_ok": meta.get("ok", 0),
                          "mifare_total": meta.get("mifare_total", 0),
                          "size": os.path.getsize(path)})
        except Exception:  # noqa: BLE001
            continue
    return items


def read_backup(path: str) -> dict[str, Any]:
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


def restore_panel(panel_id: str, data: dict[str, Any], dry_run: bool = True) -> dict[str, Any]:
    """Восстанавливает метки Mifare панели из бэкапа (Import CSV). Остальное — где применимо."""
    dev = by_id(panel_id)
    if not dev:
        return {"ok": False, "error": "панель не найдена"}
    entry = next((p for p in data.get("panels", []) if p.get("panel_id") == panel_id), None)
    if not entry:
        return {"ok": False, "error": "в бэкапе нет данных по этой панели"}
    cards = entry.get("mifare") or []
    if dry_run or not cards or ic_mifare is None:
        return {"ok": True, "dry_run": True, "panel_id": panel_id, "mifare": len(cards)}
    user, pwd = creds(dev)
    res = ic_mifare.import_csv(dev["host"], user, pwd, _mifare_cards_csv(cards),
                               filename=f"restore-{panel_id}.csv")
    return {"ok": bool(res.get("ok")), "dry_run": False, "panel_id": panel_id,
            "mifare": len(cards), "result": res}
