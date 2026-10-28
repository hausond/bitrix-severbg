#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
backup.py — полный бэкап групп и номеров камеры Redline (ANPR/LPR).

Сохраняет:
  * один JSON со всеми группами и номерами + метаданными (дата, устройство, хеш);
  * читаемый TXT-дамп по группам;
  * файл .sha256 с контрольной суммой JSON.

Использование:
    py -3 scripts/backup.py 11.100.24.18 -U admin -P <пароль> --out ../backups

Только stdlib.
"""

from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from redline_api import RedlineClient  # noqa: E402


def setup_console() -> None:
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
        except Exception:  # noqa: BLE001
            pass


def main() -> None:
    setup_console()
    parser = argparse.ArgumentParser(description="Полный бэкап групп и номеров камеры Redline.")
    parser.add_argument("host")
    parser.add_argument("-U", "--user", required=True)
    parser.add_argument("-P", "--password", required=True)
    parser.add_argument("--port", type=int, default=None)
    parser.add_argument("--https", action="store_true")
    here = os.path.dirname(os.path.abspath(__file__))
    default_out = os.environ.get("BACKUP_DIR") or os.path.abspath(os.path.join(here, "..", "backups"))
    default_session = os.environ.get("SESSION_FILE") or os.path.abspath(os.path.join(here, "..", ".session_cookie"))
    parser.add_argument("--out", default=default_out,
                        help="Папка для бэкапов (по умолчанию BACKUP_DIR или backups)")
    parser.add_argument("--session", default=default_session,
                        help="Файл сессии (cookie+token) для повторного использования.")
    args = parser.parse_args()

    port = args.port if args.port is not None else (443 if args.https else 80)
    client = RedlineClient(args.host, port, args.https, timeout=30.0,
                           session_path=args.session)

    if not client.ensure_auth(args.user, args.password):
        print("Не удалось авторизоваться (возможно, блок лимита логинов ~180 c).")
        sys.exit(1)

    # 1) устройство (для метаданных)
    dev = client.post("Login/DeviceInfo/Get", {}).json().get("data", {})

    # 2) группы
    groups_raw = client.plate_groups().json().get("data", {}).get("Group", [])

    # 3) номера по группам
    groups: list[dict] = []
    for grp in groups_raw:
        gid = grp.get("Id")
        res_g = client.plates_get_id([gid]).json().get("data", {})
        plates = res_g.get("PlatesId", [])
        groups.append({
            "Id": gid,
            "Name": grp.get("Name"),
            "Policy": grp.get("Policy"),
            "CanDel": grp.get("CanDel"),
            "Count": len(plates),
            "Plates": plates,
        })
        print(f"Группа {gid} ({grp.get('Name')}): {len(plates)} номеров")

    total = sum(g["Count"] for g in groups)
    now = dt.datetime.now(dt.timezone.utc)

    backup = {
        "meta": {
            "created_utc": now.isoformat(),
            "host": args.host,
            "device_type": dev.get("device_type"),
            "manufacturer": dev.get("manufacturer"),
            "mac_addr": dev.get("mac_addr"),
            "groups_total": len(groups),
            "plates_total": total,
        },
        "groups": groups,
    }

    os.makedirs(args.out, exist_ok=True)
    stamp = now.strftime("%Y%m%d_%H%M%S")
    base = os.path.join(args.out, f"plates_backup_{args.host.replace('.', '_')}_{stamp}")

    json_path = base + ".json"
    txt_path = base + ".txt"
    sha_path = base + ".sha256"

    payload = json.dumps(backup, ensure_ascii=False, indent=2)
    with open(json_path, "w", encoding="utf-8") as fh:
        fh.write(payload)
    digest = hashlib.sha256(payload.encode("utf-8")).hexdigest()
    with open(sha_path, "w", encoding="utf-8") as fh:
        fh.write(f"{digest}  {os.path.basename(json_path)}\n")

    # читаемый текстовый дамп
    with open(txt_path, "w", encoding="utf-8") as fh:
        fh.write(f"# Бэкап номеров камеры Redline\n")
        fh.write(f"# Хост: {args.host}   Модель: {dev.get('device_type')}\n")
        fh.write(f"# Создан (UTC): {now.isoformat()}\n")
        fh.write(f"# Групп: {len(groups)}   Всего номеров: {total}\n")
        fh.write(f"# SHA-256 (JSON): {digest}\n\n")
        for g in groups:
            fh.write(f"== Группа {g['Id']} — {g['Name']} "
                     f"(Policy={g['Policy']}, CanDel={g['CanDel']}): {g['Count']}\n")
            for i, p in enumerate(g["Plates"], 1):
                fh.write(f"{i:>4}. {p}\n")
            fh.write("\n")

    print("\n=== БЭКАП ГОТОВ ===")
    print(f"JSON : {json_path}")
    print(f"TXT  : {txt_path}")
    print(f"SHA  : {sha_path}")
    print(f"Всего номеров: {total} в {len(groups)} группах")
    print(f"SHA-256: {digest}")


if __name__ == "__main__":
    main()
