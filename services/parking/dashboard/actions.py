#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
actions.py — операции с номерами камеры: добавить / сменить / удалить.

Используется и вручную (из панели), и движком автодобавления (sync.py).
Каждая операция пишется в журнал (request_log) и в лог приложения (app_log).

Цвет всех новых/изменяемых записей — «Прочее» (5).
"""

from __future__ import annotations

import os
import re
import sys
from typing import Any

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "scripts"))

from domain import normalize_plate, valid_plate  # noqa: E402
from cameras import CAMERAS, camera_creds  # noqa: E402


def cam_by_id(cam_id: str) -> dict | None:
    for c in CAMERAS:
        if c["id"] == cam_id:
            return c
    return None


def _client(cam: dict):
    from redline_manager import get_redline_manager  # noqa: E402
    mgr = get_redline_manager()
    user, pwd, _ = camera_creds(cam)
    cli = mgr.get_client(cam, timeout=30.0)
    if user:
        # ensure_auth проверит кэш сессии в памяти и перелогинится, если она протухла.
        cli.ensure_auth(user, pwd)
    return cli, user, pwd


def _ai(cli, user: str, pwd: str, msg_type: str, data: dict):
    """AI-запрос с защитой от обрыва связи.

    Если камера разорвала соединение (протухла сессия/сеть) — перелогиниваемся
    и повторяем запрос РОВНО один раз. Возвращает HttpResult.
    """
    r = cli.ai(msg_type, data)
    if r.status is None and user:
        try:
            cli.login(user, pwd)
        except Exception:  # noqa: BLE001
            pass
        r = cli.ai(msg_type, data)
    return r


def _status_err(r) -> str:
    """Человекочитаемая причина, почему ответ камеры непригоден."""
    if r.status is None:
        text = r.body.decode("utf-8", errors="replace").strip()
        if "10054" in text or "10053" in text:
            return "камера разорвала соединение (проверьте питание/сеть камеры)"
        if "timed out" in text.lower() or "timeout" in text.lower():
            return "камера не ответила (таймаут)"
        return f"камера недоступна: {text[:120]}"
    if r.status == 401:
        return "неверные учётные данные камеры (401)"
    if r.status != 200:
        return f"камера вернула HTTP {r.status}"
    return ""


def apply_op(cam_id: str, op: str, plate: str, new_plate: str = "", place: str = "",
             owner: str = "", phone: str = "", mode: str = "manual",
             store: Any = None, deal_id: int | None = None, dry_run: bool = False) -> dict:
    """Выполняет операцию с номером. Возвращает {ok, result, message, ...}.

    op: add | remove | change. dry_run — ничего не менять (теневой режим).
    """
    cam = cam_by_id(cam_id)
    if not cam:
        return {"ok": False, "result": "error", "message": f"камера {cam_id} не найдена"}

    p = normalize_plate(plate)
    np_ = normalize_plate(new_plate) if op == "change" else ""
    park = cam.get("addr") or cam.get("name") or cam_id

    def finish(ok: bool, result: str, message: str) -> dict:
        if store is not None:
            store.add_request(deal_id, cam_id, park, op, p, np_, place, result, message,
                              mode, source=("manual" if mode == "manual" else "auto"))
            store.log("info" if ok else "error",
                      "manual" if mode == "manual" else "sync",
                      f"{op} {p}{('→'+np_) if np_ else ''} @ {cam_id}: {message}")
        return {"ok": ok, "result": result, "message": message,
                "plate": p, "new_plate": np_, "camera_id": cam_id}

    if op in ("add", "change") and not valid_plate(p):
        return finish(False, "error", f"некорректный номер: {plate}")
    if op == "change" and not valid_plate(np_):
        return finish(False, "error", f"некорректный новый номер: {new_plate}")
    if op == "remove" and not valid_plate(p):
        # удалять можно и «грязные» номера — как есть
        pass

    if dry_run:
        return finish(True, "ok", f"[теневой] {op}: ничего не изменено")

    from redline_gateway_adapter import is_gateway_mode, gateway_apply_op

    if is_gateway_mode():
        group = cam.get("group", 1)
        res = gateway_apply_op(
            cam_id=cam_id,
            op=op,
            plate=p,
            new_plate=np_,
            place=place,
            owner=owner,
            phone=phone,
            group=group,
            deal_id=deal_id,
        )
        return finish(res["ok"], res["result"], res["message"])

    from redline_manager import get_redline_manager  # noqa: E402
    mgr = get_redline_manager()
    host = cam["host"]

    in_cool, rem = mgr.is_in_cooldown(host)
    if in_cool:
        return finish(False, "error", f"камера {host} в защитном кулдауне ({rem} с) во избежание бана IP")

    # Сериализация вызовов к конкретной камере через мьютекс
    with mgr.lock_for(host):
        in_cool, rem = mgr.is_in_cooldown(host)
        if in_cool:
            return finish(False, "error", f"камера {host} в защитном кулдауне ({rem} с) во избежание бана IP")

        try:
            cli, user, pwd = _client(cam)
        except Exception as exc:  # noqa: BLE001
            return finish(False, "error", f"камера недоступна: {exc}")

        group = cam.get("group", 1)
        try:
            if op == "add":
                info = {"Id": p, "GrpId": group, "PlateColor": 5,
                        "Owner": _owner(place, owner), "Phone": phone}
                r = _ai(cli, user, pwd, "Plates/Add", {"MsgId": "", "PlateInfo": [info]})
                codes = _result_codes(r)
                if codes == [-2]:
                    # Номер уже есть, но у него могли быть пустые Owner/Phone
                    # (например, добавлен ранее без ФИО). Тогда ДОПОЛНЯЕМ данные.
                    if owner or phone:
                        rm = _ai(cli, user, pwd, "Plates/Modify",
                                 {"MsgId": "", "PlateInfo": [info]})
                        return _res(finish, rm, f"номер {p} уже есть — данные обновлены")
                    return finish(True, "ok", "номер уже есть (пропуск)")
                return _res(finish, r, f"добавлен {p}")

            if op == "remove":
                r = _ai(cli, user, pwd, "Plates/Remove", {"MsgId": "", "PlateInfo": [
                    {"Id": p, "GrpId": group}]})
                return _res(finish, r, f"удалён {p}")

            if op == "change":
                # старый → новый: удаляем старый, добавляем новый
                rr = _ai(cli, user, pwd, "Plates/Remove",
                         {"MsgId": "", "PlateInfo": [{"Id": p, "GrpId": group}]})
                if rr.status != 200:
                    return _res(finish, rr, f"заменён {p} → {np_}")
                r = _ai(cli, user, pwd, "Plates/Add", {"MsgId": "", "PlateInfo": [{
                    "Id": np_, "GrpId": group, "PlateColor": 5,
                    "Owner": _owner(place, owner), "Phone": phone}]})
                return _res(finish, r, f"заменён {p} → {np_}")

            return finish(False, "error", f"неизвестная операция: {op}")
        except Exception as exc:  # noqa: BLE001
            return finish(False, "error", f"сбой операции: {exc}")


def _owner(place: str, owner: str) -> str:
    place = (place or "").strip()
    owner = (owner or "").strip()
    return (place + " " + owner).strip()


def _result_codes(r) -> list:
    """Коды Result из ответа камеры ([] если ответ некорректен)."""
    if getattr(r, "status", None) != 200:
        return []
    try:
        data = r.json().get("data", {}) or {}
    except Exception:  # noqa: BLE001
        return []
    codes = data.get("Result")
    if codes is None:
        return []
    return codes if isinstance(codes, list) else [codes]


def _res(finish, r, ok_msg: str) -> dict:
    """Разбор ответа камеры с ОБЯЗАТЕЛЬНОЙ проверкой HTTP-статуса.

    Раньше при обрыве связи (status=None, в теле текст ошибки) функция не находила
    поле Result и молча возвращала УСПЕХ — из-за этого заявка закрывалась и уходило
    письмо, хотя номер в камеру не попал. Теперь любой не-200 ответ = ошибка.
    """
    err = _status_err(r)
    if err:
        return finish(False, "error", err)

    res = r.json()
    data = res.get("data", res) if isinstance(res, dict) else {}
    # Ответ вида {"data": {"result": "failed", "error_code": N}}
    if isinstance(data, dict) and data.get("result") == "failed":
        return finish(False, "error", f"камера: ошибка {data.get('error_code')}")
    codes = data.get("Result") if isinstance(data, dict) else None
    if codes is None:
        ec = res.get("error_code") if isinstance(res, dict) else None
        if ec:
            return finish(False, "error", f"камера: {ec}")
        # 200, но нет ни Result, ни понятного тела — не считаем успехом
        return finish(False, "error", "неожиданный ответ камеры (нет поля Result)")
    if isinstance(codes, int):
        codes = [codes]
    for code in codes:
        if code == 0:
            continue
        if code == -2:
            return finish(True, "ok", "номер уже есть (пропуск)")
        return finish(False, "error", f"код камеры {code}")
    return finish(True, "ok", ok_msg)
