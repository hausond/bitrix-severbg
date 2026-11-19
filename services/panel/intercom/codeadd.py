#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
codeadd.py — движок «проведения заявок» домофонии по КОДАМ КТО-ТАМ (Битрикс → письмо жильцу).

Аналог autoadd.py (лица), но для кода активации приложения «КТО-ТАМ»:
  * читает заявки воронок домофонии (id=7 «регистрация», id=3 «беспл. регистрация»);
  * по адресу заявки (город/улица/дом/подъезд) находит устройство в КТО-ТАМ;
  * берёт код активации квартиры — поле `activation_password` (8 hex);
  * формирует письмо жильцу;
  * в БОЕВОМ режиме: отправляет письмо и переводит заявку в «Исполнено».

Режимы: теневой (по умолчанию — только лог, ничего не отправляем) и боевой.

SIP не трогаем. Коды — секрет: в лог панели пишем факт, без значения.
Идемпотентность: код на квартиру не пересоздаётся; письмо на заявку — один раз.

Запуск отдельно:
    py -3 intercom/codeadd.py --once --limit 5 [--dry-run|--live]
"""

from __future__ import annotations

import json
import os
import re
import sys
import threading
import time
from typing import Any

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

import ktotam as ic_ktotam          # noqa: E402
from autoadd import (CITY, F, MICRO, NEW_BY_CATEGORY, STREET,  # noqa: E402
                     WON_BY_CATEGORY, _enum_name, _num)

# Воронки домофонии (как в autoadd.py). Они СМЕШАННЫЕ: в одной воронке идут
# и наши заявки (КТО-ТАМ/BEWARD), и автомаршалы (MARSHAL). Различаем по УСЛУГЕ
# (товарной позиции сделки): «...KtoTam...BEWARD» — наш, «...MARSHAL» — чужой.
CATEGORIES = [7, 3]

# Подстроки названия услуги: наши (обрабатываем) и чужие (пропускаем).
OUR_SERVICE_HINTS = ("ktotam", "beward")
FOREIGN_SERVICE_HINTS = ("marshal",)

SETTING_AUTORUN = "ic_code_autoadd_enabled"
SETTING_DRYRUN = "ic_code_autoadd_dry_run"
SETTING_INTERVAL = "ic_code_autoadd_interval"

# Тема и тело письма — как в существующих письмах домофонии (проверено на портале).
EMAIL_SUBJECT = "Пароль от приложения Kto-tam.com и инструкция"
EMAIL_BODY_TPL = (
    "Добрый день.<br><br>"
    "Ваш код активации: <b>{code}</b><br><br>"
    "С уважением,<br>ООО УК «Северный берег»"
)


def _digits(v: str) -> str:
    m = re.findall(r"\d+", str(v or ""))
    return m[0] if m else ""


def _num_eq(a: str, b: str) -> bool:
    """Сравнивает числовые подстроки (''  равно только ''; «03» == «3»)."""
    da, db = _digits(a), _digits(b)
    if not da and not db:
        return True
    if not da or not db:
        return False
    return int(da) == int(db)


def match_ktotam_device(devices: list[dict], city: str, street: str,
                        house: str, entrance: str) -> list[dict]:
    """Устройства КТО-ТАМ, подходящие под адрес заявки (улица/дом/подъезд).

    Адрес КТО-ТАМ в дереве: street="Белый яр ул Фадеева", house="30", entrance="П03".
    """
    out: list[dict] = []
    st = (street or "").strip().lower()
    hh = _num(house).lower()
    ent = _digits(entrance)
    for d in devices:
        addr = (str(d.get("street", "")) + " " + str(d.get("house", ""))).lower()
        if st and st not in addr:
            continue
        # дом: сравнение по числу (11/1, 11/2 — тоже числа)
        if hh and hh.replace(" ", "") not in addr.replace(" ", ""):
            continue
        # подъезд: «П03» и «3» — одно и то же (сравниваем числа, без ведущих нулей)
        if ent and not _num_eq(d.get("entrance", ""), entrance):
            continue
        out.append(d)
    return out


# ---------- движок ----------
class IntercomCodeAdd:
    def __init__(self, store, ktotam: Any = None, dry_run: bool = True,
                 interval: int = 300) -> None:
        self.store = store
        self.ktotam = ktotam
        self.dry_run = dry_run
        self.interval = interval
        self.stop = threading.Event()
        self.thread: threading.Thread | None = None
        self.store.set_setting(SETTING_DRYRUN, "1" if dry_run else "0")
        self.store.set_setting(SETTING_INTERVAL, str(interval))

    def available(self) -> bool:
        return (ic_ktotam is not None and self.ktotam is not None
                and getattr(self.ktotam, "configured", False))

    # --- Битрикс ---
    def _client(self):
        from b24_client import B24Client, load_webhook  # noqa: E402
        env = os.path.abspath(os.path.join(HERE, "..", ".env"))
        return B24Client(load_webhook(env))

    def _product_names(self, cli, deal_id) -> list[str]:
        """Названия услуг (товарных позиций) сделки."""
        try:
            pr = cli.call("crm.item.productrow.list",
                          {"filter": {"=ownerType": "D", "=ownerId": deal_id}})
        except Exception:  # noqa: BLE001
            return []
        res = pr.get("result", {}) or {}
        rows = res.get("productRows") or res.get("items") or []
        return [str(r.get("productName") or "").strip() for r in rows if r.get("productName")]

    @staticmethod
    def service_is_ours(names: list[str]) -> bool:
        """Наша услуга? True для KtoTam/BEWARD, False для MARSHAL, None-подобно при пустом."""
        low = " ".join(names).lower()
        if any(h in low for h in FOREIGN_SERVICE_HINTS):
            return False
        return any(h in low for h in OUR_SERVICE_HINTS)

    def read_deals(self, categories: list[int], stages: list[str] | None,
                   limit: int) -> list[dict]:
        cli = self._client()
        out: list[dict] = []
        for cat in categories:
            filter_: dict = {"categoryId": cat}
            if stages:
                filter_["@stageId"] = stages
            res = cli.call("crm.item.list", {
                "entityTypeId": 2, "select": ["*"], "filter": filter_,
                "order": {"id": "DESC"}, "useOriginalUfNames": "Y",
            })
            items = (res.get("result", {}) or {}).get("items", []) or []
            for it in items:
                p = self._parse(it, cat)
                names = self._product_names(cli, p["deal_id"])
                p["services"] = names
                p["ours"] = self.service_is_ours(names)
                fio, phone, email = self._contact_meta(cli, p.get("contact_id"))
                p["fio"], p["phone"], p["email"] = fio, phone, email
                self.store.upsert_ic_deal(p)
                out.append(p)
            if limit and len(out) >= limit:
                break
        if limit:
            out = out[:limit]
        self.store.log("info", "intercom", f"прочитано заявок (коды): {len(out)}")
        return out

    def _parse(self, item: dict, cat: int) -> dict:
        city = _enum_name(CITY, item.get(F["city"]))
        street = _enum_name(STREET, item.get(F["street"]))
        micro = _enum_name(MICRO, item.get(F["micro"]))
        house = _num(item.get(F["house"]))
        entrance = _num(item.get(F["entrance"]))
        flat = _num(item.get(F["flat"]))
        stage = item.get("stageId") or ""
        status = "new" if stage == NEW_BY_CATEGORY.get(cat) else "processing"
        return {
            "deal_id": item.get("id"),
            "stage_id": stage,
            "category_id": cat,
            "city": city, "street": street, "micro": micro,
            "house": house, "entrance": entrance, "flat": flat,
            "address": " ".join(x for x in [city, street, house] if x),
            "title": item.get("title", ""),
            "status": status,
            "contact_id": item.get("contactId") or item.get("CONTACT_ID")
                          or (item.get("contactIds") or [None])[0],
        }

    def _contact_meta(self, cli, contact_id) -> tuple[str, str, str]:
        if not contact_id:
            return "", "", ""
        try:
            info = cli.contact_info(int(contact_id))
        except Exception:  # noqa: BLE001
            return "", "", ""
        return info.get("fio", ""), info.get("phone", ""), info.get("email", "")

    # --- КТО-ТАМ: код квартиры по адресу ---
    def find_code(self, d: dict) -> tuple[str, str, dict]:
        """Возвращает (код, ошибка, устройство). Код = activation_password квартиры."""
        if not self.available():
            return "", "КТО-ТАМ не настроен", {}
        try:
            tree = self.ktotam.tree()
            devices = ic_ktotam.flatten_tree(tree)
        except Exception as exc:  # noqa: BLE001
            return "", f"КТО-ТАМ недоступен: {exc}", {}
        cands = match_ktotam_device(devices, d.get("city", ""), d.get("street", ""),
                                    d.get("house", ""), d.get("entrance", ""))
        if not cands:
            return "", "дом/подъезд не найден в КТО-ТАМ", {}
        if self.store is not None:
            pass
        dev = cands[0]
        did = dev.get("device_idi")
        try:
            apts = self.ktotam.apartments(device_id=did, offset=0, limit=1000)
        except Exception as exc:  # noqa: BLE001
            return "", f"квартиры не прочитаны: {exc}", dev
        flat = _num(d.get("flat"))
        apt = next((a for a in apts if _num(a.get("apartment_number")) == flat), None)
        if not apt:
            return "", f"квартира {flat} не найдена", dev
        code = str(apt.get("activation_password") or "").strip()
        if not code:
            return "", f"у квартиры {flat} нет кода активации", dev
        return code, "", dev

    # --- проведение заявки ---
    def process_deal(self, d: dict) -> dict:
        if not d.get("flat"):
            self.store.set_ic_deal_status(d["deal_id"], "review")
            self.store.log("warn", "intercom", f"заявка {d['deal_id']}: нет квартиры")
            return {"ok": False, "result": "review", "message": "нет квартиры"}

        code, err, dev = self.find_code(d)
        if err:
            self.store.set_ic_deal_status(d["deal_id"], "review")
            self.store.log("warn", "intercom", f"заявка {d['deal_id']}: {err}")
            return {"ok": False, "result": "review", "message": err}

        # Идемпотентность: письмо по заявке уже отправлено?
        flags = self.store.ic_deal_flags(d["deal_id"])
        if flags.get("code_sent"):
            self.store.log("info", "intercom",
                           f"заявка {d['deal_id']}: код уже отправлен ранее")
            if not self.dry_run:
                self._move_to_won(d)
            return {"ok": True, "result": "done", "message": "код уже отправлен"}

        if self.dry_run:
            self.store.log("info", "intercom",
                           f"заявка {d['deal_id']}: [теневой] письмо с кодом на "
                           f"{d.get('address')}, кв.{d.get('flat')} → "
                           f"{d.get('email') or 'нет email'}")
            return {"ok": True, "result": "done",
                    "message": f"[теневой] код для кв.{d.get('flat')} → "
                               f"{d.get('email') or 'нет email'}"}

        # Боевой: отправляем письмо и переводим в «Исполнено».
        to = d.get("email") or ""
        if not to:
            self.store.set_ic_deal_status(d["deal_id"], "review")
            self._halt(d["deal_id"], "нет email получателя")
            return {"ok": False, "result": "error", "message": "нет email"}
        body = EMAIL_BODY_TPL.format(code=code)
        cli = self._client()
        r = cli.add_email_activity(d["deal_id"], EMAIL_SUBJECT, body, to)
        if r.get("error") or r.get("_http") or r.get("_conn_error"):
            self.store.set_ic_deal_status(d["deal_id"], "error")
            self._halt(d["deal_id"], f"письмо не отправлено: {r.get('error') or r}")
            return {"ok": False, "result": "error",
                    "message": str(r.get("error") or r)}
        self.store.log("info", "intercom",
                       f"заявка {d['deal_id']}: код отправлен на {to} (письмо)")
        self.store.set_ic_deal_processed(d["deal_id"], "done", code_sent=True)
        self._move_to_won(d)
        return {"ok": True, "result": "done", "message": f"код отправлен на {to}"}

    # --- статусы/перевод стадии ---
    def _halt(self, deal_id: int, reason: str) -> None:
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.set_halt(f"домофония (коды), заявка {deal_id}: {reason}")

    def _move_to_won(self, d: dict) -> None:
        cat = d.get("category_id")
        won = WON_BY_CATEGORY.get(cat)
        if not won:
            return
        if self.store.ic_deal_flags(d["deal_id"]).get("moved_won"):
            return
        cli = self._client()
        g = cli.get_deal(d["deal_id"])
        item = (g.get("result", {}) or {}).get("item", {}) or {}
        cur = item.get("stageId") or item.get("STAGE_ID") or ""
        if cur and cur != NEW_BY_CATEGORY.get(cat):
            self.store.log("warn", "b24",
                           f"заявка {d['deal_id']}: стадия {cur} (не новая) — "
                           f"перевод в {won} пропущен")
            self.store.set_ic_deal_processed(d["deal_id"], "done",
                                             moved_won=(cur == won))
            return
        r = cli.update_deal_stage(d["deal_id"], won)
        if r.get("error"):
            self._halt(d["deal_id"], f"стадия не переведена: {r.get('error')}")
            return
        self.store.set_ic_deal_processed(d["deal_id"], "done", moved_won=True)
        self.store.log("info", "b24", f"заявка {d['deal_id']}: переведена в {won}")

    # --- цикл ---
    def run_once(self, limit: int = 20) -> dict:
        deals = self.read_deals(CATEGORIES, None, limit)
        done = err = rev = skip = 0
        for d in deals:
            if self.stop.is_set():
                break
            if d.get("status") != "new":
                continue
            # Услуга не наша (автомаршал MARSHAL и прочее) — чужой домофон, пропускаем.
            if not d.get("ours"):
                self.store.set_ic_deal_status(d["deal_id"], "skip")
                skip += 1
                continue
            if not (_num(d.get("flat")) and d.get("entrance") and d.get("street")):
                self.store.set_ic_deal_status(d["deal_id"], "skip")
                skip += 1
                continue
            r = self.process_deal(d)
            if r["ok"]:
                done += 1
            elif r["result"] == "review":
                rev += 1
            else:
                err += 1
        summary = {"read": len(deals), "done": done, "error": err,
                   "review": rev, "skipped": skip,
                   "dry_run": self.dry_run,
                   "halted": self.store.halt_info().get("reason", "")}
        self.store.log("info", "intercom",
                       f"цикл домофонии (коды): {json.dumps(summary, ensure_ascii=False)}")
        return summary

    def _loop(self) -> None:
        while not self.stop.is_set():
            try:
                self.run_once(limit=30)
            except Exception as exc:  # noqa: BLE001
                if not self.dry_run:
                    self._halt(0, f"сбой цикла: {exc}")
                self.store.log("error", "intercom", f"сбой цикла (коды): {exc}")
            if self.stop.is_set():
                break
            self.stop.wait(self.interval)

    def start(self) -> None:
        if self.thread and self.thread.is_alive():
            return
        self.store.clear_halt()
        self.stop.clear()
        self.store.set_setting(SETTING_AUTORUN, "1")
        self.thread = threading.Thread(target=self._loop, daemon=True)
        self.thread.start()
        self.store.log("info", "intercom",
                       f"проведение заявок (коды) ВКЛЮЧЕНО "
                       f"({'теневой' if self.dry_run else 'БОЕВОЙ'} режим)")

    def pause(self, reason: str = "") -> None:
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.log("info", "intercom",
                       "проведение заявок (коды) ВЫКЛЮЧЕНО"
                       + (f": {reason}" if reason else ""))

    def is_running(self) -> bool:
        return bool(self.thread and self.thread.is_alive())


def main() -> None:
    import argparse
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    ap = argparse.ArgumentParser(description="Проведение заявок домофонии по кодам КТО-ТАМ.")
    ap.add_argument("--db", default=os.environ.get("PANEL_DB_PATH", "panel.db"))
    ap.add_argument("--once", action="store_true")
    ap.add_argument("--live", action="store_true")
    ap.add_argument("--limit", type=int, default=10)
    args = ap.parse_args()

    from panel.store import Store  # type: ignore[import-not-found]  # noqa: E402

    store = Store(os.path.abspath(args.db))
    client = ic_ktotam.KtoTamClient(
        os.environ.get("PANEL_KTOTAM_URL", "https://kto-tam.com"),
        os.environ.get("PANEL_KTOTAM_LOGIN", ""),
        os.environ.get("PANEL_KTOTAM_PASSWORD", ""),
    )
    eng = IntercomCodeAdd(store, ktotam=client, dry_run=not args.live)
    if args.once:
        print(json.dumps(eng.run_once(limit=args.limit), ensure_ascii=False, indent=2))
    else:
        print("Проведение заявок (коды) запущено (Ctrl+C — стоп).")
        eng.start()
        try:
            while True:
                time.sleep(1)
        except KeyboardInterrupt:
            eng.pause()


if __name__ == "__main__":
    main()
