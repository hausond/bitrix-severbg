#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
diagnostics.py — самодиагностика перед включением автодобавления.

Проверяет всё необходимое и возвращает список результатов (ok/warn/error):
  1. БД: доступность, таблицы, права записи;
  2. Битрикс24: вебхук, права (crm), чтение воронки, контакт, право записи стадии;
  3. Камеры: пинг, HTTP API, логин, чтение номеров по каждой;
  4. Правила: сопоставление адреса паркинга → камеры;
  5. Заявки: чтение очереди C1:NEW.

Ничего не изменяет — только читает. Возвращает отчёт для показа в UI.
"""

from __future__ import annotations

import os
import sys
import time
from typing import Any

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

from cameras import CAMERAS, check_camera  # noqa: E402


def _res(name: str, ok: bool, detail: str, level: str | None = None) -> dict:
    lvl = level or ("ok" if ok else "error")
    return {"check": name, "ok": ok, "level": lvl, "detail": detail}


def run_diagnostics(db_path: str) -> dict:
    """Полная самодиагностика. Возвращает {ok, started, finished, checks[]}."""
    checks: list[dict] = []
    t0 = time.time()

    # 1. База данных
    try:
        from store import Store  # noqa: E402
        st = Store(db_path)
        st.set_setting("__diag_probe", "1")
        st.get_setting("__diag_probe")
        tables = {r["name"] for r in st.db.execute(
            "SELECT name FROM sqlite_master WHERE type='table'").fetchall()}
        need = {"camera_check", "request_log", "deals", "settings", "app_log",
                "plate_details_cache"}
        missing = need - tables
        checks.append(_res("База данных", not missing,
                           f"таблиц: {len(tables)}" + (f", нет: {missing}" if missing else "")))
    except Exception as exc:  # noqa: BLE001
        checks.append(_res("База данных", False, str(exc)))
        return _finish(checks, t0)

    # 2. Битрикс24
    try:
        from b24_client import B24Client, load_webhook  # noqa: E402
        hook = load_webhook()
        if not hook:
            checks.append(_res("Битрикс24 (вебхук)", False, "не задан B24_WEBHOOK_URL"))
        else:
            cli = B24Client(hook)
            scope = cli.call("scope").get("result", [])
            has_crm = "crm" in scope
            checks.append(_res("Битрикс24: права crm", has_crm,
                               "crm есть" if has_crm else "нет права crm (запись запрещена)"))

            cats = (cli.categories().get("result", {}) or {}).get("categories", [])
            park = [c for c in cats if str(c.get("id")) == "1"]
            checks.append(_res("Битрикс24: воронка «ПАРКИНГ»", bool(park),
                               f"воронок всего: {len(cats)}"))

            d = cli.call("crm.item.list", {
                "entityTypeId": 2, "select": ["*"],
                "filter": {"categoryId": 1, "stageId": "C1:NEW"},
                "order": {"id": "DESC"}, "useOriginalUfNames": "Y",
            })
            items = (d.get("result", {}) or {}).get("items", []) or []
            checks.append(_res("Битрикс24: чтение очереди C1:NEW", True,
                               f"заявок в очереди: {len(items)}"))

            # право записи: проверяем, что поле стадии доступно для записи
            fld = cli.call("crm.item.fields", {"entityTypeId": 2}) \
                .get("result", {}).get("fields", {}).get("stageId", {})
            can_write = fld and not fld.get("isReadOnly", True)
            checks.append(_res("Битрикс24: право записи стадии", bool(can_write),
                               "stageId доступен для записи" if can_write else "стадия только для чтения"))
    except Exception as exc:  # noqa: BLE001
        checks.append(_res("Битрикс24", False, str(exc)))

    # 3. Камеры
    for cam in CAMERAS:
        try:
            r = check_camera(cam, with_plates=True)
            online = r["tcp_ok"] and r["http_ok"]
            auth_ok = r.get("plates_count") is not None
            if online and auth_ok:
                checks.append(_res(f"Камера {cam['name']}", True,
                                   f"{cam['host']}: номеров {r['plates_count']}, "
                                   f"{r['site_version'] or ''}"))
            elif online:
                checks.append(_res(f"Камера {cam['name']}", False,
                                   f"{cam['host']}: в сети, но не удалось войти/прочитать "
                                   f"({r.get('error') or 'нет учётных данных'})"))
            else:
                checks.append(_res(f"Камера {cam['name']}", False,
                                   f"{cam['host']}: недоступна ({r.get('error') or 'нет связи'})"))
        except Exception as exc:  # noqa: BLE001
            checks.append(_res(f"Камера {cam['name']}", False, str(exc)))

    # 4. Правила: сопоставление паркинга и камеры
    try:
        from sync import parking_by_address  # noqa: E402
        mapping = {"51": "Строение 1", "53": "Сооружение 2/1", "55": "Строение 11б"}
        for val, name in mapping.items():
            cam = parking_by_address(val)
            checks.append(_res(f"Правило паркинга {name}", bool(cam),
                               f"адрес {val} → {cam['id'] if cam else 'НЕ сопоставлен'}"))
    except Exception as exc:  # noqa: BLE001
        checks.append(_res("Правила паркинга", False, str(exc)))

    # 5. Теневой режим (безопасность)
    dry = st.get_setting("autosync_dry_run", "1")
    checks.append(_res("Теневой режим", dry == "1",
                       "включён (по умолчанию безопасно)" if dry == "1"
                       else "ВЫКЛЮЧЕН — операции будут реальными", "warn" if dry != "1" else "ok"))

    st.log("info", "diag", f"диагностика: {sum(1 for c in checks if c['ok'])}/{len(checks)} успешно")
    st.close()
    return _finish(checks, t0)


def _finish(checks: list[dict], t0: float) -> dict:
    errors = [c for c in checks if c["level"] == "error"]
    return {
        "ok": not errors,
        "errors": len(errors),
        "total": len(checks),
        "duration_ms": int((time.time() - t0) * 1000),
        "checks": checks,
    }


if __name__ == "__main__":
    import json
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    db = os.path.join(HERE, "data", "dashboard.db")
    print(json.dumps(run_diagnostics(db), ensure_ascii=False, indent=2))
