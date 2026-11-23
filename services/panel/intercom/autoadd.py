#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
autoadd.py — движок автодобавления ЛИЦ по заявкам домофонии (Битрикс → Beward).

Аналог парковочного dashboard/sync.py, но для лиц:
  * читает заявки двух воронок домофонии (id=7 и id=3);
  * разбирает адрес (город/улица/дом/подъезд) → панель Beward (site+entrance);
  * берёт ФИО из контакта, фото — из поля «Фото в анфас»;
  * заливает лицо в панель (faces.add_face: upload + add);
  * переводит заявку в «Исполнено» (в боевом режиме) — письмо с кодом
    отправляет автоматизация Битрикса.

Режимы: теневой (по умолчанию) и боевой. Аварийный стоп при ошибке в боевом.

Запуск отдельно:
    py -3 intercom/autoadd.py --once --limit 5 [--dry-run|--live]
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
sys.path.insert(0, os.path.join(HERE, "..", "dashboard"))

import faces as ic_faces          # noqa: E402
from devices import all_devices, by_id, creds  # noqa: E402

# ---------- Поля заявки домофонии ----------
F = {
    "city": "UF_CRM_DEAL_1710915072604",      # Город/населённый пункт (enum)
    "micro": "UF_CRM_DEAL_1710915231307",     # Микрорайон (enum)
    "street": "UF_CRM_DEAL_1710922081540",    # Улица (enum)
    "house": "UF_CRM_DEAL_1710915275637",     # № дома
    "entrance": "UF_CRM_DEAL_1710924183902",  # № подъезда
    "flat": "UF_CRM_DEAL_1710859378555",      # № квартиры
    "photo": "UF_CRM_DEAL_1710924284791",     # Фото в анфас (file)
    "consent": "UF_CRM_DEAL_1730258894872",   # Согласие на биометрию (file)
    "tube": "UF_CRM_DEAL_1715773124455",      # Подключена трубка/видеопанель
}

CATEGORIES = [7, 3]                     # ДОМОФОНИЯ-регистрация, ДОМОФОНИЯ БЕСПЛ.
WON_BY_CATEGORY = {7: "C7:WON", 3: "C3:WON"}
NEW_BY_CATEGORY = {7: "C7:NEW", 3: "C3:NEW"}
FAIL_BY_CATEGORY = {7: "C7:LOSE", 3: "C3:LOSE"}

# Значения enum → человекочитаемо.
CITY = {131: "Белый Яр", 133: "Барсово", 135: "Пойковский", 137: "Нефтеюганск",
        139: "Пыть-Ях", 141: "Сургут", 143: ""}
STREET = {153: "Первопроходцев", 155: "Фадеева", 157: "Кугаевской",
          159: "Единства", 161: "Центральная", 163: "Сайма", 165: ""}
MICRO = {145: "11B", 147: "17", 149: "7", 151: ""}

SETTING_AUTORUN = "ic_autoadd_enabled"
SETTING_DRYRUN = "ic_autoadd_dry_run"
SETTING_INTERVAL = "ic_autoadd_interval"

PHOTO_DIR = os.path.join(HERE, "..", "_ic_photos")


def _num(v: Any) -> str:
    if isinstance(v, list):
        v = v[0] if v else ""
    return str(v).strip() if v not in (None, "") else ""


def _enum_name(mapping: dict, v: Any) -> str:
    s = _num(v)
    try:
        return mapping.get(int(s), s)
    except (ValueError, TypeError):
        return s


# ---------- сопоставление адреса с панелью ----------
# site в devices.py → (город-подстрока, улица-подстрока)
def _entrance_matches(dev_entrance: str, entrance: str) -> bool:
    """«1 подъезд» из devices ↔ «1» из заявки."""
    if not entrance:
        return True
    dev_digits = re.findall(r"\d+", str(dev_entrance))
    req_digits = re.findall(r"\d+", str(entrance))
    return bool(dev_digits and req_digits and dev_digits[0] == req_digits[0])


def _house_ng(house: str) -> str:
    """«№ дома» → '11/1' | '11/2' | '' (для Нефтеюганска)."""
    h = re.sub(r"\s+", "", house or "").lower()
    if "11/1" in h or h in ("11.1", "11-1"):
        return "11/1"
    if "11/2" in h or "1/2" in h or h in ("11.2", "11-2"):
        return "11/2"
    return ""


def _house_num(house: str) -> str:
    """Первое число из «№ дома» (для Пыть-Яха: '1', '2')."""
    m = re.search(r"\d+", str(house or ""))
    return m.group(0) if m else ""


def match_panel(dev: dict, city: str, street: str, house: str,
                micro: str, entrance: str) -> bool:
    """Подходит ли панель под адрес заявки (объект + дом + подъезд)."""
    site = (dev.get("site") or "").lower()
    if not _entrance_matches(dev.get("entrance", ""), entrance):
        return False
    c = (city or "").lower().replace("пгт ", "").replace("г. ", "")
    s = (street or "").lower()
    if "белый" in c:
        if "единств" in s:
            return "единство" in site
        if "кугаев" in s:
            return "кугаев" in site
        if "фадеев" in s:
            return "фадеев" in site
        return False
    if "нефтеюганск" in c:
        if "нефтеюганск" not in site:
            return False
        h = _house_ng(house)
        # дом различает два наших объекта: «Нефтеюганск, 11/1» и «11/2»
        if h == "11/1":
            return "11/1" in site
        if h == "11/2":
            return "11/2" in site
        return False  # нет дома — панель не определить
    if "барсово" in c:
        return "барсово" in site
    if "пыть" in c:
        # Пыть-Ях, Первопроходцев 1 (подъезды 2-3) и Первопроходцев 2 (1-4)
        if "пыть" not in site or "первопроходцев" not in s:
            return False
        hn = _house_num(house)
        if hn == "1":
            return "первопроходцев 1" in site
        if hn == "2":
            return "первопроходцев 2" in site
        return False
    return False


def find_panels(city: str, street: str, house: str, micro: str,
                entrance: str) -> list[dict]:
    """Все панели, подходящие под адрес заявки (обычно одна)."""
    return [d for d in all_devices()
            if match_panel(d, city, street, house, micro, entrance)]


# ---------- разбор заявки ----------
def parse_deal(item: dict, handle_junk: bool = False) -> dict:
    """Заявка домофонии → адрес, панель(и), контакт, фото."""
    city = _enum_name(CITY, item.get(F["city"]))
    street = _enum_name(STREET, item.get(F["street"]))
    micro = _enum_name(MICRO, item.get(F["micro"]))
    house = _num(item.get(F["house"]))
    entrance = _num(item.get(F["entrance"]))
    flat = _num(item.get(F["flat"]))
    photo = item.get(F["photo"])
    consent = item.get(F["consent"])
    panels = find_panels(city, street, house, micro, entrance)
    # ours=False означает: адрес не относится к нашим домофонам Beward
    # (например, домофон МАРШАЛ или другой объект) — такие заявки не обрабатываем.
    return {
        "deal_id": item.get("id"),
        "stage_id": item.get("stageId"),
        "category_id": item.get("categoryId"),
        "city": city, "street": street, "micro": micro,
        "house": house, "entrance": entrance, "flat": flat,
        "photo": photo, "consent": consent,
        "tube": _num(item.get(F["tube"])),
        "panels": panels,
        "ours": bool(panels),
        "panel_id": panels[0]["id"] if len(panels) == 1 else "",
        "contact_id": item.get("contactId") or item.get("CONTACT_ID")
                      or (item.get("contactIds") or [None])[0],
        "address": " ".join(x for x in [city, street, house] if x),
        "title": item.get("title", ""),
    }


def status_for_stage(stage: str, category: int | None) -> str:
    if category and stage == WON_BY_CATEGORY.get(category):
        return "done"
    if category and stage == FAIL_BY_CATEGORY.get(category):
        return "error"
    if category and stage == NEW_BY_CATEGORY.get(category):
        return "new"
    return "processing"


# ---------- движок ----------
class IntercomAutoAdd:
    def __init__(self, store, dry_run: bool = True, interval: int = 300) -> None:
        self.store = store
        self.dry_run = dry_run
        self.interval = interval
        self.stop = threading.Event()
        self.thread: threading.Thread | None = None
        self.store.set_setting(SETTING_DRYRUN, "1" if dry_run else "0")
        self.store.set_setting(SETTING_INTERVAL, str(interval))

    # --- Битрикс ---
    def _client(self):
        from b24_client import B24Client, load_webhook  # noqa: E402
        env = os.path.abspath(os.path.join(HERE, "..", ".env"))
        return B24Client(load_webhook(env))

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
                p = parse_deal(it)
                p["status"] = status_for_stage(p.get("stage_id", ""), cat)
                fio, phone = self._contact_meta(cli, p.get("contact_id"))
                p["fio"], p["phone"] = fio, phone
                self.store.upsert_ic_deal(p)
                out.append(p)
            if limit and len(out) >= limit:
                break
        if limit:
            out = out[:limit]
        self.store.log("info", "intercom",
                       f"прочитано заявок домофонии: {len(out)}")
        return out

    def _contact_meta(self, cli, contact_id) -> tuple[str, str]:
        if not contact_id:
            return "", ""
        cached = self.store.get_contact_cache(int(contact_id))
        if cached is not None:
            return cached["fio"], cached["phone"]
        try:
            info = cli.contact_info(int(contact_id))
        except Exception:  # noqa: BLE001
            return "", ""
        fio, phone = info.get("fio", ""), info.get("phone", "")
        self.store.set_contact_cache(int(contact_id), fio, phone)
        return fio, phone

    # --- фото ---
    def _field_file(self, field_val) -> tuple[str, str]:
        """(url, имя) первого файла из поля-файла сделки."""
        if not field_val:
            return "", ""
        f = field_val[0] if isinstance(field_val, list) else field_val
        if not isinstance(f, dict):
            return "", ""
        return (f.get("urlMachine") or f.get("url") or ""), str(f.get("id") or "photo")

    def download_photo(self, d: dict) -> tuple[str, str]:
        """Скачивает «Фото в анфас». Возвращает (путь, ошибка)."""
        url, fid = self._field_file(d.get("photo"))
        if not url:
            return "", "нет поля «Фото в анфас»"
        import urllib.request  # noqa: E402
        os.makedirs(PHOTO_DIR, exist_ok=True)
        path = os.path.join(PHOTO_DIR, f"deal-{d['deal_id']}-{fid}.jpg")
        try:
            req = urllib.request.Request(url, headers={"User-Agent": "parking-integration"})
            with urllib.request.urlopen(req, timeout=60) as r:
                data = r.read(20_000_000)
        except Exception as exc:  # noqa: BLE001
            return "", f"фото не скачано: {exc}"
        if not data[:3] == b"\xff\xd8\xff":
            return "", "файл не JPEG"
        with open(path, "wb") as fh:
            fh.write(data)
        return path, ""

    # --- запись лица ---
    def process_deal(self, d: dict) -> dict:
        if not d.get("panel_id"):
            self.store.set_ic_deal_status(d["deal_id"], "review")
            reason = ("панель не сопоставлена" if not d["panels"]
                      else f"адрес неоднозначен ({len(d['panels'])} панелей)")
            self.store.log("warn", "intercom",
                           f"заявка {d['deal_id']}: {reason}")
            return {"ok": False, "result": "review", "message": reason}

        dev = by_id(d["panel_id"])
        fio = d.get("fio") or ""
        if not fio:
            self.store.set_ic_deal_status(d["deal_id"], "review")
            self.store.log("warn", "intercom", f"заявка {d['deal_id']}: нет ФИО")
            return {"ok": False, "result": "review", "message": "нет ФИО"}

        # Идемпотентность: лицо уже есть в панели?
        user, pwd = creds(dev)
        try:
            exists = [x for x in ic_faces.list_faces(dev["host"], user, pwd)
                      if x.get("name", "").strip().lower() == fio.strip().lower()]
        except Exception:  # noqa: BLE001
            exists = []
        if exists:
            self.store.log("info", "intercom",
                           f"заявка {d['deal_id']}: лицо «{fio}» уже в панели "
                           f"(id={exists[0]['id']})")
            if not self.dry_run:
                self._move_to_won(d)
            return {"ok": True, "result": "done", "message": "лицо уже добавлено"}

        if self.dry_run:
            self.store.log("info", "intercom",
                           f"заявка {d['deal_id']}: [теневой] добавил бы лицо «{fio}» "
                           f"на {d['panel_id']} ({d['address']}, кв.{d['flat']})")
            return {"ok": True, "result": "done",
                    "message": f"[теневой] лицо «{fio}» → {dev['site']}"}

        # Боевой: скачиваем фото и заливаем.
        photo, err = self.download_photo(d)
        if err:
            self.store.set_ic_deal_status(d["deal_id"], "review")
            self._halt(d["deal_id"], err)
            return {"ok": False, "result": "error", "message": err}

        r = ic_faces.add_face(dev["host"], user, pwd, fio, photo_path=photo,
                              listtype="0", gender="0",
                              address=d["address"])
        if not r.get("ok"):
            self.store.set_ic_deal_status(d["deal_id"], "error")
            self._halt(d["deal_id"], f"лицо не добавлено: {r.get('error') or r}")
            return {"ok": False, "result": "error",
                    "message": r.get("error") or "ошибка добавления"}
        self.store.log("info", "intercom",
                       f"заявка {d['deal_id']}: лицо «{fio}» добавлено на "
                       f"{dev['site']} (id={r.get('id')})")
        self.store.set_ic_deal_processed(d["deal_id"], "done", face_added=True)
        self._move_to_won(d)
        return {"ok": True, "result": "done", "message": f"лицо добавлено id={r.get('id')}"}

    # --- статусы/перевод стадии ---
    def _halt(self, deal_id: int, reason: str) -> None:
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.set_halt(f"домофония, заявка {deal_id}: {reason}")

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
        self.store.log("info", "b24",
                       f"заявка {d['deal_id']}: переведена в {won} (письмо с кодом "
                       f"отправит автоматизация Битрикса)")

    # --- цикл ---
    def run_once(self, limit: int = 20) -> dict:
        # Читаем все новые заявки воронок и фильтруем по НАШИМ адресам Beward
        # (заявки по домофонам МАРШАЛ и прочим чужим адресам — пропускаем).
        deals = self.read_deals(CATEGORIES, None, limit)
        done = err = rev = 0
        cant = 0
        skipped = 0
        for d in deals:
            if self.stop.is_set():
                break
            if d.get("status") not in ("new",):
                continue
            if not d.get("ours"):
                # адрес не наш (нет панели Beward) — чужой домофон, пропускаем
                self.store.set_ic_deal_status(d["deal_id"], "skip")
                skipped += 1
                continue
            if not d.get("photo"):
                self.store.set_ic_deal_status(d["deal_id"], "review")
                cant += 1
                continue
            r = self.process_deal(d)
            if r["ok"]:
                done += 1
            elif r["result"] == "review":
                rev += 1
            else:
                err += 1
        summary = {"read": len(deals), "done": done, "error": err,
                   "review": rev, "no_photo": cant, "skipped_foreign": skipped,
                   "dry_run": self.dry_run,
                   "halted": self.store.halt_info().get("reason", "")}
        self.store.log("info", "intercom",
                       f"цикл домофонии: {json.dumps(summary, ensure_ascii=False)}")
        return summary

    def _loop(self) -> None:
        while not self.stop.is_set():
            try:
                self.run_once(limit=30)
            except Exception as exc:  # noqa: BLE001
                if not self.dry_run:
                    self._halt(0, f"сбой цикла: {exc}")
                self.store.log("error", "intercom", f"сбой цикла: {exc}")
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
                       f"автодобавление лиц ВКЛЮЧЕНО "
                       f"({'теневой' if self.dry_run else 'БОЕВОЙ'} режим)")

    def pause(self, reason: str = "") -> None:
        self.stop.set()
        self.store.set_setting(SETTING_AUTORUN, "0")
        self.store.log("info", "intercom",
                       "автодобавление лиц ВЫКЛЮЧЕНО"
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
    ap = argparse.ArgumentParser(description="Автодобавление лиц (домофония).")
    ap.add_argument("--db", default=os.environ.get("PANEL_DB_PATH", "").strip()
                    or os.path.join(os.getcwd(), "data", "panel.db"))
    ap.add_argument("--once", action="store_true")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--live", action="store_true")
    ap.add_argument("--limit", type=int, default=10)
    args = ap.parse_args()

    from panel.store import Store  # noqa: E402
    store = Store(os.path.abspath(args.db))
    eng = IntercomAutoAdd(store, dry_run=not args.live)
    if args.once:
        print(json.dumps(eng.run_once(limit=args.limit), ensure_ascii=False, indent=2))
    else:
        print("Автодобавление лиц запущено (Ctrl+C — стоп).")
        eng.start()
        try:
            while True:
                time.sleep(1)
        except KeyboardInterrupt:
            eng.pause()


if __name__ == "__main__":
    main()
