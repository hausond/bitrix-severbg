"""
diagnostics.py — самодиагностика перед включением автодобавления.

Проверяет всё необходимое и возвращает список результатов (ok/warn/error):
  1. БД: доступность, таблицы, права записи;
  2. Битрикс24: права (crm), чтение воронки, очередь C1:NEW, право записи стадии —
     напрямую по вебхуку или через bitrix-gateway (B24_TRANSPORT);
  3. Камеры: пинг, HTTP API, логин, чтение номеров по каждой;
  4. Правила: сопоставление адреса паркинга → камеры;
  5. Теневой режим.

Ничего не изменяет — только читает. Возвращает отчёт для показа в панели.
"""

from __future__ import annotations

import sys
import time
from typing import Any

from parking.adapters.cameras import check_camera
from parking.domain.registry import CAMERAS


def _res(name: str, ok: bool, detail: str, level: str | None = None) -> dict[str, Any]:
    lvl = level or ("ok" if ok else "error")
    return {"check": name, "ok": ok, "level": lvl, "detail": detail}


def _bitrix_checks(client: Any = None) -> list[dict[str, Any]]:
    """Проверки Битрикс24 текущим транспортом (только чтение)."""
    from parking.adapters import b24_client as b

    if client is None:
        if b.transport() == "direct" and not b.load_webhook():
            return [_res("Битрикс24 (вебхук)", False, "не задан B24_WEBHOOK_URL")]
        client = b.make_client()
    checks: list[dict[str, Any]] = []
    has_crm, detail = client.crm_access()
    checks.append(_res("Битрикс24: права crm", has_crm, detail))

    cats = client.deal_categories()
    park = [c for c in cats if c["id"] == 1]
    checks.append(_res("Битрикс24: воронка «ПАРКИНГ»", bool(park), f"воронок всего: {len(cats)}"))

    n = client.count_stage(1, "C1:NEW")
    checks.append(_res("Битрикс24: чтение очереди C1:NEW", True, f"заявок в очереди: {n}"))

    # право записи: поле стадии доступно для записи
    can_write = client.stage_writable()
    checks.append(
        _res(
            "Битрикс24: право записи стадии",
            bool(can_write),
            "stageId доступен для записи" if can_write else "стадия только для чтения",
        )
    )
    return checks


def run_diagnostics(db_path: str, client: Any = None) -> dict[str, Any]:
    """Полная самодиагностика. Возвращает {ok, errors, total, duration_ms, checks[]}."""
    checks: list[dict[str, Any]] = []
    t0 = time.time()

    # 1. База данных
    try:
        from parking.store import Store

        st = Store(db_path)
        st.set_setting("__diag_probe", "1")
        st.get_setting("__diag_probe")
        tables = {r["name"] for r in st.db.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()}
        need = {"camera_check", "request_log", "deals", "settings", "app_log", "plate_details_cache"}
        missing = need - tables
        checks.append(
            _res("База данных", not missing, f"таблиц: {len(tables)}" + (f", нет: {missing}" if missing else ""))
        )
    except Exception as exc:
        checks.append(_res("База данных", False, str(exc)))
        return _finish(checks, t0)

    # 2. Битрикс24
    try:
        checks.extend(_bitrix_checks(client))
    except Exception as exc:
        checks.append(_res("Битрикс24", False, str(exc)))

    # 3. Камеры
    for cam in CAMERAS:
        try:
            r = check_camera(cam, with_plates=True)
            online = r["tcp_ok"] and r["http_ok"]
            auth_ok = r.get("plates_count") is not None
            if online and auth_ok:
                checks.append(
                    _res(
                        f"Камера {cam['name']}",
                        True,
                        f"{cam['host']}: номеров {r['plates_count']}, {r['site_version'] or ''}",
                    )
                )
            elif online:
                checks.append(
                    _res(
                        f"Камера {cam['name']}",
                        False,
                        f"{cam['host']}: в сети, но не удалось войти/прочитать "
                        f"({r.get('error') or 'нет учётных данных'})",
                    )
                )
            else:
                checks.append(
                    _res(f"Камера {cam['name']}", False, f"{cam['host']}: недоступна ({r.get('error') or 'нет связи'})")
                )
        except Exception as exc:
            checks.append(_res(f"Камера {cam['name']}", False, str(exc)))

    # 4. Правила: сопоставление паркинга и камеры
    try:
        from parking.domain.rules import parking_by_address

        mapping = {"51": "Строение 1", "53": "Сооружение 2/1", "55": "Строение 11б"}
        for val, name in mapping.items():
            found = parking_by_address(val)
            checks.append(
                _res(
                    f"Правило паркинга {name}",
                    bool(found),
                    f"адрес {val} → {found['id'] if found else 'НЕ сопоставлен'}",
                )
            )
    except Exception as exc:
        checks.append(_res("Правила паркинга", False, str(exc)))

    # 5. Теневой режим (безопасность)
    dry = st.get_setting("autosync_dry_run", "1")
    checks.append(
        _res(
            "Теневой режим",
            dry == "1",
            "включён (по умолчанию безопасно)" if dry == "1" else "ВЫКЛЮЧЕН — операции будут реальными",
            "warn" if dry != "1" else "ok",
        )
    )

    st.log("info", "diag", f"диагностика: {sum(1 for c in checks if c['ok'])}/{len(checks)} успешно")
    st.close()
    return _finish(checks, t0)


def _finish(checks: list[dict[str, Any]], t0: float) -> dict[str, Any]:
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

    from parking.config import load_settings

    for s in (sys.stdout, sys.stderr):
        s.reconfigure(encoding="utf-8")  # type: ignore[union-attr]
    print(json.dumps(run_diagnostics(str(load_settings().database)), ensure_ascii=False, indent=2))  # noqa: T201
