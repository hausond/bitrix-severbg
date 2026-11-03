#!/usr/bin/env python3
"""Проверка доступности и ответов всех API One Dashboard в Docker (эталон / черновик)

и сравнение с боевой панелью на 0.0.0.0:8080.

Использование:
    python deploy/check-panel.py [port] [folder]
Пример:
    python deploy/check-panel.py 8543 bitrix-auto-stage
    python deploy/check-panel.py 8443 bitrix-auto
"""

from __future__ import annotations

import collections
import json
import re
import ssl
import subprocess
import sys
import urllib.request
from pathlib import Path


def main() -> int:
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8543
    folder = sys.argv[2] if len(sys.argv) > 2 else "bitrix-auto-stage"

    env_path = Path.home() / folder / "services" / "panel" / ".env"
    if not env_path.is_file():
        env_path = Path(folder) / "services" / "panel" / ".env"

    if not env_path.is_file():
        print(f"ОШИБКА: Не найден файл {env_path}", file=sys.stderr)
        return 1

    content = env_path.read_text(encoding="utf-8")
    env = dict(re.findall(r"^([A-Z0-9_]+)=(.*)$", content, re.M))

    login = env.get("PANEL_ADMIN_LOGIN", "admin")
    password = env.get("PANEL_ADMIN_PASSWORD", "")

    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE

    base_url = f"https://127.0.0.1:{port}"

    # 1. Login Docker stack
    login_data = json.dumps({"login": login, "password": password}).encode("utf-8")
    login_req = urllib.request.Request(
        f"{base_url}/api/v1/auth/login",
        data=login_data,
        headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(login_req, context=ctx, timeout=15) as resp:
            raw_cookie = resp.headers.get("Set-Cookie", "")
            cookie = raw_cookie.split(";")[0] if raw_cookie else ""
            print(f"[OK] Вход в Docker-панель (порт {port}) успешен (status={resp.status})")
    except Exception as exc:
        print(f"[FAIL] Ошибка входа в Docker-панель: {exc}", file=sys.stderr)
        return 1

    headers = {"Cookie": cookie} if cookie else {}

    paths = [
        # Auth
        "/api/v1/auth/me",
        # System & Audit
        "/api/v1/system/status",
        "/api/v1/system/audit",
        "/api/v1/system/log",
        # Video
        "/api/v1/video/status",
        "/api/v1/video/deals",
        "/api/v1/video/journal",
        # Parking
        "/api/v1/parking/cameras",
        "/api/v1/parking/status",
        "/api/v1/parking/cameras/check",
        "/api/v1/parking/log",
        "/api/v1/parking/plates",
        "/api/v1/parking/details",
        "/api/v1/parking/deals",
        "/api/v1/parking/requests",
        "/api/v1/parking/operations",
        "/api/v1/parking/stats",
        "/api/v1/parking/autosync",
        "/api/v1/parking/backups",
        "/api/v1/parking/backup",
        "/api/v1/parking/backup-imports",
        "/api/v1/parking/diagnostics",
        "/api/v1/parking/sales/stats",
        # Intercom
        "/api/v1/intercom/devices",
        "/api/v1/intercom/status",
        "/api/v1/intercom/logs",
        "/api/v1/intercom/logfiles",
        "/api/v1/intercom/faces",
        "/api/v1/intercom/faces-reports",
        "/api/v1/intercom/ic-deals",
        "/api/v1/intercom/ic-state",
    ]

    print("\n" + "=" * 80)
    print(f"{'Путь':36} | Код | Результат")
    print("-" * 80)

    has_errors = False
    endpoint_data: dict[str, object] = {}
    for p in paths:
        req = urllib.request.Request(f"{base_url}{p}", headers=headers)
        try:
            with urllib.request.urlopen(req, context=ctx, timeout=90) as resp:
                status = resp.status
                body = resp.read().decode("utf-8", errors="replace")
                try:
                    data = json.loads(body)
                    endpoint_data[p] = data
                    if isinstance(data, dict):
                        keys = list(data.keys())
                        summary = f"dict({len(keys)}): {keys[:3]}"
                    elif isinstance(data, list):
                        summary = f"list({len(data)} items)"
                    else:
                        summary = str(data)[:30]
                except Exception:
                    summary = f"text({len(body)} chars)"
                print(f"{p:36} | {status} | {summary}")
        except urllib.error.HTTPError as exc:
            has_errors = True
            print(f"{p:36} | {exc.code} | HTTPError: {exc.reason}")
        except Exception as exc:
            has_errors = True
            print(f"{p:36} | ERR | {exc}")

    print("=" * 80 + "\n")

    # 2. Сравнение с боевой панелью на 127.0.0.1:8080 (только чтение!)
    print("=" * 80)
    print("СРАВНЕНИЕ С БОЕВОЙ ПАНЕЛЬЮ (http://127.0.0.1:8080) [ТОЛЬКО ЧТЕНИЕ]")
    print("=" * 80)

    battle_cookie = ""
    creds_list = [
        (env.get("PANEL_ADMIN_LOGIN", "admin"), env.get("PANEL_ADMIN_PASSWORD", "")),
        (env.get("PANEL_OPERATOR_LOGIN", "operator"), env.get("PANEL_OPERATOR_PASSWORD", "")),
    ]

    for u_login, u_pass in creds_list:
        if battle_cookie:
            break
        b_data = json.dumps({"login": u_login, "password": u_pass}).encode("utf-8")
        for auth_path in ["/api/v1/auth/login", "/api/auth/login"]:
            try:
                b_req = urllib.request.Request(
                    f"http://127.0.0.1:8080{auth_path}",
                    data=b_data,
                    headers={"Content-Type": "application/json"},
                )
                with urllib.request.urlopen(b_req, timeout=10) as b_resp:
                    rc = b_resp.headers.get("Set-Cookie", "")
                    battle_cookie = rc.split(";")[0] if rc else ""
                    print(f"[OK] Вход в боевую панель через {auth_path} под {u_login} успешен (status={b_resp.status})")
                    break
            except urllib.error.HTTPError as exc:
                err_body = exc.read().decode("utf-8", errors="replace")
                print(f"[INFO] Вход в боевую панель под {u_login}: HTTP {exc.code} {err_body}")
            except Exception as exc:
                print(f"[INFO] Вход в боевую панель под {u_login}: {exc}")

    # Пробуем также Bearer-токен панели (PANEL_PARKING_TOKEN) для прямого API парковок
    panel_token = env.get("PANEL_PARKING_TOKEN", "")
    battle_headers = {"Cookie": battle_cookie} if battle_cookie else {}
    if not battle_cookie and panel_token:
        battle_headers = {"Authorization": f"Bearer {panel_token}"}

    # Получаем данные с боевой панели
    battle_cameras: list[dict] = []
    battle_deals: list[dict] = []
    for c_path in ["/v1/cameras", "/api/cameras", "/cameras"]:
        try:
            b_cam_req = urllib.request.Request(f"http://127.0.0.1:8080{c_path}", headers=battle_headers)
            with urllib.request.urlopen(b_cam_req, timeout=15) as r:
                res_json = json.loads(r.read().decode())
                battle_cameras = res_json if isinstance(res_json, list) else res_json.get("items", [])
                print(f"[OK] Чтение камер с боевой панели через {c_path} успешно ({len(battle_cameras)} камер)")
                break
        except Exception as exc:
            pass

    for d_path in ["/v1/deals?limit=300", "/api/deals", "/deals"]:
        try:
            b_deals_req = urllib.request.Request(f"http://127.0.0.1:8080{d_path}", headers=battle_headers)
            with urllib.request.urlopen(b_deals_req, timeout=15) as r:
                res_json = json.loads(r.read().decode())
                battle_deals = res_json if isinstance(res_json, list) else res_json.get("items", [])
                print(f"[OK] Чтение сделок с боевой панели через {d_path} успешно ({len(battle_deals)} сделок)")
                break
        except Exception as exc:
            pass

    # Сравнение камер
    docker_cams = endpoint_data.get("/api/v1/parking/cameras", [])
    if isinstance(docker_cams, list):
        print(f"\nКамеры онлайн:")
        d_online = sum(1 for c in docker_cams if isinstance(c, dict) and (c.get("ping_ok") or c.get("http_ok")))
        b_online = sum(1 for c in battle_cameras if isinstance(c, dict) and (c.get("ping_ok") or c.get("http_ok")))
        print(f"  Docker: {d_online} из {len(docker_cams)} онлайн")
        print(f"  Боевая: {b_online} из {len(battle_cameras)} онлайн")

        print(f"\nНомера по камерам (кэш/срез):")
        for cam in docker_cams:
            if isinstance(cam, dict):
                cid = cam.get("id")
                d_plates = cam.get("plates_count")
                b_match = next((bc for bc in battle_cameras if bc.get("id") == cid), {})
                b_plates = b_match.get("plates_count")
                print(f"  {cid:15}: Docker = {d_plates}, Боевая = {b_plates}")

    # Сравнение сделок
    docker_deals = endpoint_data.get("/api/v1/parking/deals", [])
    if isinstance(docker_deals, list):
        d_by_stage = collections.Counter(d.get("stage_id", d.get("stageId", "?")) for d in docker_deals if isinstance(d, dict))
        b_by_stage = collections.Counter(d.get("stage_id", d.get("stageId", "?")) for d in battle_deals if isinstance(d, dict))
        print(f"\nЗаявки по статусам:")
        all_stages = sorted(set(list(d_by_stage.keys()) + list(b_by_stage.keys())))
        for st in all_stages:
            print(f"  {st:15}: Docker = {d_by_stage.get(st, 0)}, Боевая = {b_by_stage.get(st, 0)}")

    print("\n" + "=" * 80)
    print("ПРОВЕРКА МЕТРИК БЕЗОПАСНОСТИ (0 ЗАПИСЕЙ)")
    print("=" * 80)

    # Проверка redline-gateway
    rgw_port = 8186 if folder == "bitrix-auto-stage" else 8086
    bgw_port = 8183 if folder == "bitrix-auto-stage" else 8083

    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{rgw_port}/metrics", timeout=5) as r:
            rmetrics = r.read().decode()
            range_reqs = sum(float(m.group(1)) for m in re.finditer(r'redline_gw_camera_requests_total\{[^}]*operation="range"[^}]*\}\s+(\d+(?:\.\d+)?)', rmetrics))
            write_reqs = sum(float(m.group(1)) for m in re.finditer(r'redline_gw_camera_requests_total\{[^}]*operation="write"[^}]*\}\s+(\d+(?:\.\d+)?)', rmetrics))
            print(f"redline-gateway (порт {rgw_port}):")
            print(f"  Запросы range (монитор): {range_reqs}")
            print(f"  Запросы write (мутации): {write_reqs} (ДОЛЖНО БЫТЬ 0)")
    except Exception as exc:
        print(f"redline-gateway metrics: {exc}")

    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{bgw_port}/metrics", timeout=5) as r:
            bmetrics = r.read().decode()
            # Поиск любых записей в портал
            write_ops = sum(float(m.group(1)) for m in re.finditer(r'bitrix_gw_requests_total\{[^}]*(?:write|mutate|update)[^}]*\}\s+(\d+(?:\.\d+)?)', bmetrics))
            print(f"bitrix-gateway (порт {bgw_port}):")
            print(f"  Мутации в портал Битрикс24: {write_ops} (ДОЛЖНО БЫТЬ 0)")
    except Exception as exc:
        print(f"bitrix-gateway metrics: {exc}")

    return 1 if has_errors else 0


if __name__ == "__main__":
    sys.exit(main())
