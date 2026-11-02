#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
verify_ab.py — Скрипт A/B верификации чтения и dry-run: direct vs gateway (Шаг 10.6).

Запускает:
  1. Три сервера-заглушки камер Redline (FakeCameraServer).
  2. Отдельный процесс redline-gateway на порту 127.0.0.1.
  3. Прогон чтения (AddedPlates/GetId и AddedPlates/GetById) в двух режимах:
     - direct (прямой вызов через redline_manager)
     - gateway (через HTTP API шлюза и clients/python/redline_gateway)
  4. Прогон dry-run операций добавления, удаления и замены (apply_op / sync.py).
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import time
from typing import Any
from urllib.request import urlopen

HERE = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(HERE, "..", "..", ".."))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))
sys.path.insert(0, os.path.join(REPO_ROOT, "services", "redline-gateway", "tests"))

from actions import apply_op
from cameras import CAMERAS, api_plates, api_plates_details, camera_creds
from fake_camera import FakeCameraServer


def hash_plates(plates: list[str]) -> str:
    """Детерминированный SHA-256 отсортированного списка номеров."""
    sorted_plates = sorted(p.strip().upper() for p in plates if p.strip())
    content = "\n".join(sorted_plates).encode("utf-8")
    return hashlib.sha256(content).hexdigest()


def hash_details(details: list[dict[str, Any]]) -> str:
    """Детерминированный SHA-256 отсортированных данных деталей номеров."""
    canonical = []
    for d in details:
        canonical.append({
            "Id": d.get("Id", "").strip().upper(),
            "GrpId": int(d.get("GrpId", 1)),
            "PlateColor": int(d.get("PlateColor", 0)),
            "Owner": d.get("Owner", "").strip(),
            "Phone": d.get("Phone", "").strip(),
            "CarBrand": d.get("CarBrand", "").strip(),
            "CarType": d.get("CarType", "").strip(),
            "Remark": d.get("Remark", "").strip(),
        })
    canonical.sort(key=lambda x: str(x["Id"]))
    content = json.dumps(canonical, sort_keys=True, ensure_ascii=False).encode("utf-8")
    return hashlib.sha256(content).hexdigest()


def populate_camera(server: FakeCameraServer, prefix: str, count: int) -> None:
    for i in range(1, count + 1):
        plate = f"{prefix}000AA{i:02d}"
        server.plates[plate] = {
            "Id": plate,
            "GrpId": 1,
            "PlateColor": 5,
            "Sex": 0,
            "CarBrand": "LADA",
            "CarType": "Легковой",
            "Owner": f"Место {i} Жилец {i}",
            "IdCode": "",
            "Job": "",
            "Phone": f"+7 900 000-{i:02d}-00",
            "Domicile": "",
            "Remark": "Тестовая запись",
        }


def run_ab() -> dict[str, Any]:
    print("=== Запуск A/B верификации redline-gateway (Шаг 10.6) ===")

    # 1. Запуск 3 серверов-заглушек
    fake_servers: list[FakeCameraServer] = []
    cam_yaml_entries = []
    mock_cameras = []

    cam_defs = [
        ("cam-mkr17-1", "Строение 1 (мкр. 17)", "A", 25),
        ("cam-soor2-1", "Сооружение 2/1", "B", 30),
        ("cam-mkr17-11b", "Строение 11б (мкр. 17)", "C", 20),
    ]

    for cid, name, pfx, count in cam_defs:
        srv = FakeCameraServer(host="127.0.0.1", port=0)
        populate_camera(srv, pfx, count)
        fake_servers.append(srv)
        port = srv.server_port

        cam_yaml_entries.append({
            "id": cid,
            "name": name,
            "park": "51",
            "addr": name,
            "host": "127.0.0.1",
            "port": port,
            "group": 1,
            "user_env": "",
            "pass_env": "",
        })
        mock_cameras.append({
            "id": cid,
            "name": name,
            "park": "51",
            "addr": name,
            "host": "127.0.0.1",
            "port": port,
            "group": 1,
            "user_env": "",
            "pass_env": "",
        })

    original_cameras = list(CAMERAS)
    CAMERAS.clear()
    CAMERAS.extend(mock_cameras)

    temp_dir = tempfile.mkdtemp(prefix="redline_ab_")
    yaml_path = os.path.join(temp_dir, "cameras.yaml")
    db_path = os.path.join(temp_dir, "idempotency.db")

    import yaml
    with open(yaml_path, "w", encoding="utf-8") as fh:
        yaml.safe_dump({"cameras": cam_yaml_entries}, fh)

    # 2. Запуск процесса redline-gateway
    gw_port = 8089
    env = os.environ.copy()
    env["PYTHONPATH"] = os.path.join(REPO_ROOT, "services", "redline-gateway", "src")
    env["REDLINE_GW_HOST"] = "127.0.0.1"
    env["REDLINE_GW_PORT"] = str(gw_port)
    env["REDLINE_GW_CAMERAS_PATH"] = yaml_path
    env["REDLINE_GW_DB_PATH"] = db_path
    env["REDLINE_GW_WRITE_MODE"] = "test_plates"
    env["REDLINE_GW_TEST_PLATES"] = ",".join(
        [f"{pfx}000AA{i:02d}" for _, _, pfx, count in cam_defs for i in range(1, count + 1)]
        + ["X000XX00", "Y000YY00"]
    )
    env["REDLINE_GW_TOKEN_PARKING"] = "example-ab-token"
    env["REDLINE_GW_LOG_LEVEL"] = "WARN"

    proc = subprocess.Popen(
        [sys.executable, "-m", "redline_gateway.main"],
        env=env,
        cwd=temp_dir,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )

    # Ждем старта шлюза
    started = False
    for _ in range(50):
        time.sleep(0.1)
        try:
            with urlopen(f"http://127.0.0.1:{gw_port}/healthz", timeout=1.0) as resp:
                if resp.status == 200:
                    started = True
                    break
        except Exception:
            pass

    if not started:
        proc.kill()
        out, err = proc.communicate(timeout=2.0)
        raise RuntimeError(f"redline-gateway failed to start: {err.decode('utf-8', errors='replace')}")

    os.environ["PARKING_REDLINE_GW_URL"] = f"http://127.0.0.1:{gw_port}"
    os.environ["PARKING_REDLINE_GW_TOKEN"] = "example-ab-token"

    results = []
    try:
        # 3. Сравнение чтения
        for cam in CAMERAS:
            cid = cam["id"]
            host = cam["host"]
            port = cam["port"]
            group = cam["group"]
            user, pwd, _ = camera_creds(cam)

            # Direct
            os.environ["REDLINE_TRANSPORT"] = "direct"
            direct_plates, direct_err = api_plates(host, port, group, user, pwd, camera_id=cid)
            assert direct_err == "", f"direct err: {direct_err}"
            assert direct_plates is not None
            d_p_hash = hash_plates(direct_plates)

            direct_details, direct_det_err = api_plates_details(
                host, port, group, direct_plates, user, pwd, camera_id=cid
            )
            assert direct_det_err == "", f"direct details err: {direct_det_err}"
            assert direct_details is not None
            d_d_hash = hash_details(direct_details)

            # Gateway
            os.environ["REDLINE_TRANSPORT"] = "gateway"
            gw_plates, gw_err = api_plates(host, port, group, user, pwd, camera_id=cid)
            assert gw_err == "", f"gateway err: {gw_err}"
            assert gw_plates is not None
            g_p_hash = hash_plates(gw_plates)

            gw_details, gw_det_err = api_plates_details(
                host, port, group, gw_plates, user, pwd, camera_id=cid
            )
            assert gw_det_err == "", f"gateway details err: {gw_det_err}"
            assert gw_details is not None
            g_d_hash = hash_details(gw_details)

            results.append({
                "camera_id": cid,
                "direct_count": len(direct_plates),
                "gw_count": len(gw_plates),
                "direct_plates_hash": d_p_hash,
                "gw_plates_hash": g_p_hash,
                "plates_match": (len(direct_plates) == len(gw_plates) and d_p_hash == g_p_hash),
                "direct_details_count": len(direct_details),
                "gw_details_count": len(gw_details),
                "direct_details_hash": d_d_hash,
                "gw_details_hash": g_d_hash,
                "details_match": (len(direct_details) == len(gw_details) and d_d_hash == g_d_hash),
            })

        # 4. Dry-run операции
        test_ops = [
            ("cam-mkr17-1", "add", "X000XX00", "", "10", "Иванов И.И.", "+7 900 000-00-01"),
            ("cam-soor2-1", "remove", "B000BB01", "", "", "", ""),
            ("cam-mkr17-11b", "change", "C000CC01", "Y000YY00", "15", "Петров П.П.", "+7 900 000-00-02"),
        ]

        direct_dry = []
        os.environ["REDLINE_TRANSPORT"] = "direct"
        for cid, op, p, np_, place, owner, phone in test_ops:
            res = apply_op(
                cam_id=cid, op=op, plate=p, new_plate=np_, place=place,
                owner=owner, phone=phone, dry_run=True,
            )
            direct_dry.append(res)

        gw_dry = []
        os.environ["REDLINE_TRANSPORT"] = "gateway"
        for cid, op, p, np_, place, owner, phone in test_ops:
            res = apply_op(
                cam_id=cid, op=op, plate=p, new_plate=np_, place=place,
                owner=owner, phone=phone, dry_run=True,
            )
            gw_dry.append(res)

        d_dry_hash = hashlib.sha256(json.dumps(direct_dry, sort_keys=True).encode()).hexdigest()
        g_dry_hash = hashlib.sha256(json.dumps(gw_dry, sort_keys=True).encode()).hexdigest()

        return {
            "cameras": results,
            "dry_run": {
                "direct_count": len(direct_dry),
                "gw_count": len(gw_dry),
                "direct_hash": d_dry_hash,
                "gw_hash": g_dry_hash,
                "match": (len(direct_dry) == len(gw_dry) and d_dry_hash == g_dry_hash),
            },
        }
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=2.0)
        except Exception:
            proc.kill()
        for srv in fake_servers:
            srv.shutdown_server()
        CAMERAS.clear()
        CAMERAS.extend(original_cameras)


def main() -> None:
    data = run_ab()

    print("\n--- Результаты A/B верификации чтения номеров и деталей ---")
    print(f"{'Камера':<16} | {'Номеров':<8} | {'SHA256 списка':<16} | {'Деталей':<8} | {'SHA256 деталей':<16} | {'Совпадение'}")
    print("-" * 90)
    for c in data["cameras"]:
        match_str = "OK (100% совпало)" if (c["plates_match"] and c["details_match"]) else "FAIL"
        hash_short = c["direct_plates_hash"][:12] + "..."
        det_short = c["direct_details_hash"][:12] + "..."
        print(
            f"{c['camera_id']:<16} | {c['direct_count']:<8} | {hash_short:<16} | "
            f"{c['direct_details_count']:<8} | {det_short:<16} | {match_str}"
        )

    dry = data["dry_run"]
    print("\n--- Результаты A/B верификации dry-run планирования операций ---")
    print(f"Запланировано операций: {dry['direct_count']} (direct) vs {dry['gw_count']} (gateway)")
    print(f"SHA-256 direct : {dry['direct_hash']}")
    print(f"SHA-256 gateway: {dry['gw_hash']}")
    print(f"Итог: {'OK (100% совпало)' if dry['match'] else 'FAIL'}\n")


if __name__ == "__main__":
    main()
