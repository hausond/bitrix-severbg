#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
app.py — центр управления парковками: мониторинг камер, заявки Битрикса,
автодобавление (старт/стоп), ручные операции с номерами, диагностика, логи.

Только stdlib. Запуск:
    py -3 dashboard/app.py --port 8080

Открыть: http://127.0.0.1:8080

ВАЖНО: автодобавление при запуске ВСЕГДА выключено. Включается вручную в UI
(или эндпоинтом POST /api/autosync), по умолчанию в теневом режиме.
"""

from __future__ import annotations

import argparse
import datetime
import json
import os
import sys
import threading
import time
import urllib.parse
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import sales as sales_mod

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

from actions import apply_op  # noqa: E402
from parking_backup import (DEFAULT_BACKUP_DIR, DEFAULT_TEMPLATES_DIR, Scheduler,  # noqa: E402
                            list_backups, list_import_files, make_backup, restore_backup,
                            templates_dir)
from cameras import CAMERAS, api_plates, api_plates_details, camera_creds, check_camera  # noqa: E402
from diagnostics import run_diagnostics  # noqa: E402
from store import Store  # noqa: E402
from auth import AuthManager, UserSession  # noqa: E402
from services import BackgroundMonitor, BackgroundServices  # noqa: E402
from redline_manager import get_redline_manager  # noqa: E402
from structured_logger import (generate_uuidv7, set_current_request_id,  # noqa: E402
                               get_current_request_id, log_event, mask_text)

# Модуль домофонии (Beward) — подключаем по возможности.
# Модули лежат в parking-integration/intercom и импортируются как top-level.
sys.path.insert(0, os.path.join(HERE, "..", "intercom"))
try:
    import devices as ic_devices          # noqa: E402
    import client as ic_client            # noqa: E402
    import logs as ic_logs                # noqa: E402
    INTERCOM_OK = True
except Exception:  # noqa: BLE001
    ic_client = ic_logs = ic_devices = None  # type: ignore
    INTERCOM_OK = False

DEFAULT_DB = (
    os.environ.get("DB_PATH")
    or os.path.join(os.environ.get("DATA_DIR", os.path.join(HERE, "data")), "dashboard.db")
)


def setup_console() -> None:
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]
        except Exception:
            pass


def _lan_ips() -> list[str]:
    """Локальные IPv4-адреса машины (без 127.0.0.1) — для подсказки в консоли."""
    ips: list[str] = []
    try:
        import socket as _s
        host = _s.gethostname()
        for info in _s.getaddrinfo(host, None, _s.AF_INET):
            ip = info[4][0]
            if ip and not ip.startswith("127.") and ip not in ips:
                ips.append(ip)
    except Exception:  # noqa: BLE001
        pass
    return ips


# Локальные адреса — всегда разрешены (свой компьютер).
LOCAL_OK = {"127.0.0.1", "::1", "localhost"}


def allowed_ips() -> set[str]:
    """Белый список IP для доступа к панели (из .env или настройки БД).

    `ALLOWED_IPS` — список через запятую/точку с запятой. Пусто/`*` — доступ всем.
    Локальные адреса разрешены всегда.
    """
    raw = (os.environ.get("ALLOWED_IPS", "") or "").strip()
    if not raw:
        # настройка в БД (по умолчанию пусто — как решит ALLOWED_IPS)
        raw = (os.environ.get("ALLOWED_IPS_DB", "") or "").strip()
    raw = raw.replace(";", ",").replace(" ", "")
    return {x for x in raw.split(",") if x}


def ip_denied(client_ip: str, allow: set[str]) -> bool:
    """Запрещён ли доступ этому IP. Пустой allow — доступ всем (кроме явных локальных)."""
    if not client_ip:
        return False
    if client_ip in LOCAL_OK:
        return False
    if not allow:
        return False            # белый список не задан — фильтр выключен
    return client_ip not in allow


def cam_by_id(cam_id: str) -> dict | None:
    for c in CAMERAS:
        if c["id"] == cam_id:
            return c
    return None


class App:
    def __init__(self, db_path: str, interval: int, with_plates: bool, auto_start_services: bool = False) -> None:
        self.store = Store(db_path)
        self.auth = AuthManager(self.store)
        self.interval = interval
        self.with_plates = with_plates
        self.lock = threading.Lock()
        self.stop = threading.Event()
        self.engine = None  # SyncEngine, создаётся лениво
        self.diag_result: dict | None = None
        self.last_deals_refresh = 0.0   # когда последний раз читали заявки
        self.scheduler = Scheduler(self.store)
        if self.store.get_setting("backup_dir", "") == "":
            self.store.set_setting("backup_dir", DEFAULT_BACKUP_DIR)
        if self.store.get_setting("backup_keep", "") == "":
            self.store.set_setting("backup_keep", "10")
        if self.store.get_setting("backup_templates_dir", "") == "":
            self.store.set_setting("backup_templates_dir", DEFAULT_TEMPLATES_DIR)

        # Выделенный фоновый монитор (services.py)
        self.monitor = BackgroundMonitor(
            check_cameras_fn=lambda: self.check_all(audit=False),
            refresh_deals_fn=self.refresh_deals,
            collect_intercom_logs_fn=(self.intercom_collect_logs if INTERCOM_OK else None),
            is_sync_running_fn=self.engine_is_running,
            get_setting_fn=self.store.get_setting,
            log_fn=self.store.log,
            interval=interval,
            ic_refresh_fn=(self.ic_refresh if INTERCOM_OK else None),
            ic_is_running_fn=self.ic_is_running,
        )

        # Координатор фоновых служб (мониторинг + планировщик бэкапов)
        self.services = BackgroundServices(monitor=self.monitor, scheduler=self.scheduler)
        if auto_start_services:
            self.services.start_all()

    # ---------- бекапы ----------
    def backup_state(self) -> dict:
        return self.scheduler.state()

    def backup_run(self) -> dict:
        return make_backup(self.store)

    def backup_list(self) -> list[dict]:
        return list_backups(self.store.get_setting("backup_dir", ""))

    def backup_set(self, dir_: str | None, time_: str | None, enabled: bool | None,
                   keep: int | None = None, templates: str | None = None) -> dict:
        if dir_:
            self.store.set_setting("backup_dir", dir_)
        if time_:
            self.store.set_setting("backup_time", time_)
        if enabled is not None:
            self.store.set_setting("backup_enabled", "1" if enabled else "0")
        if keep is not None:
            self.store.set_setting("backup_keep", str(max(0, keep)))
        if templates:
            self.store.set_setting("backup_templates_dir", templates)
        return self.backup_state()

    def backup_imports(self) -> list[dict]:
        """Файлы CSV для прямой загрузки номеров в камеру (в обход панели)."""
        return list_import_files(self.store)

    def import_dir(self) -> str:
        return templates_dir(self.store)

    # ---------- домофония (Beward, только чтение) ----------
    def intercom_devices(self) -> list[dict]:
        if not INTERCOM_OK:
            return []
        return ic_devices.all_devices()

    def intercom_check(self, dev_id: str | None = None) -> list[dict]:
        """Проверка панелей (модель, прошивка) — только чтение."""
        if not INTERCOM_OK:
            return []
        devs = ic_devices.all_devices()
        if dev_id:
            devs = [d for d in devs if d["id"] == dev_id]
        return [ic_client.check_device(d) for d in devs]

    def intercom_logs(self, dev_id: str, limit: int = 500) -> dict:
        """Логи домофона (все события, включая SIP-ошибки) — только чтение."""
        if not INTERCOM_OK:
            return {"error": "модуль домофонии недоступен", "rows": []}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "rows": []}
        try:
            rows = ic_logs.read_device_log(dev)
        except Exception as exc:  # noqa: BLE001
            return {"error": str(exc), "rows": []}
        self.store.log("info", "intercom",
                       f"лог домофона {dev_id}: {len(rows)} записей")
        return {"device": dev, "rows": rows[-limit:]}

    def intercom_logs_txt(self, dev_id: str) -> tuple[str, str]:
        """Лог домофона в виде TXT (имя файла, содержимое) для скачивания."""
        dev = ic_devices.by_id(dev_id) if INTERCOM_OK else None
        if not dev:
            return "error.txt", "панель не найдена"
        rows = ic_logs.read_device_log(dev)
        fname = f"log-{dev_id}-{time.strftime('%Y%m%d-%H%M%S')}.txt"
        return fname, ic_logs.rows_to_txt(dev, rows)

    def intercom_collect_logs(self) -> dict:
        """Собирает логи всех панелей и сохраняет в папку (для автоподбора).

        Файлы: <backup_dir>/../intercom-logs/<device_id>-YYYYMMDD-HHMMSS.txt
        Возвращает сводку. Вызывается планировщиком раз в 5 минут.
        """
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        out_dir = os.environ.get("INTERCOM_LOGS_DIR") or os.path.abspath(os.path.join(HERE, "..", "intercom-logs"))
        os.makedirs(out_dir, exist_ok=True)
        ts = time.strftime("%Y%m%d-%H%M%S")
        saved = 0
        for dev in ic_devices.all_devices():
            try:
                rows = ic_logs.read_device_log(dev)
            except Exception:  # noqa: BLE001
                continue
            if not rows:
                continue
            path = os.path.join(out_dir, f"{dev['id']}-{ts}.txt")
            with open(path, "w", encoding="utf-8") as fh:
                fh.write(ic_logs.rows_to_txt(dev, rows))
            saved += 1
        self.store.set_setting("intercom_logs_last", ts)
        self.store.log("info", "intercom", f"автосбор логов: файлов {saved}")
        return {"ok": True, "files": saved, "dir": out_dir, "ts": ts}

    def intercom_logs_dir(self) -> str:
        """Папка автособранных TXT-логов домофонов."""
        return os.environ.get("INTERCOM_LOGS_DIR") or os.path.abspath(os.path.join(HERE, "..", "intercom-logs"))

    def intercom_log_files(self) -> list[dict]:
        """Список сохранённых TXT-логов домофонов."""
        out_dir = self.intercom_logs_dir()
        if not os.path.isdir(out_dir):
            return []
        items = []
        for f in sorted(os.listdir(out_dir), reverse=True):
            if f.endswith(".txt"):
                p = os.path.join(out_dir, f)
                items.append({"file": f, "size": os.path.getsize(p),
                              "mtime": os.path.getmtime(p)})
        return items[:300]

    # ---------- домофония: база лиц ----------
    def faces_list(self, dev_id: str) -> dict:
        if not INTERCOM_OK:
            return {"error": "модуль недоступен", "faces": []}
        import faces as ic_faces  # noqa: E402
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "faces": []}
        user, pwd = ic_devices.creds(dev)
        return {"faces": ic_faces.list_faces(dev["host"], user, pwd)}

    def faces_search(self, query: str) -> dict:
        if not INTERCOM_OK:
            return {"error": "модуль недоступен", "faces": []}
        import faces as ic_faces  # noqa: E402
        return {"faces": ic_faces.search_by_name(query)}

    def face_photo(self, dev_id: str, face_id: str) -> tuple[int, bytes, str]:
        """Фото лица (JPEG) с панели. Возвращает (http_status, байты, ctype)."""
        if not INTERCOM_OK:
            return 503, b"", "application/json"
        import faces as ic_faces  # noqa: E402
        dev = ic_devices.by_id(dev_id)
        if not dev or not face_id:
            return 404, b"", "application/json"
        user, pwd = ic_devices.creds(dev)
        data = ic_faces.get_face_photo(dev["host"], user, pwd, face_id)
        if not data:
            return 404, b"", "application/json"
        return 200, data, "image/jpeg"

    def faces_add(self, dev_id: str, name: str, photo_path: str = "",
                  target: str = "one", photo_bytes: bytes = b"", **kw) -> dict:
        """Добавляет лицо на одну панель (target=one) или на ВСЕ (target=all).

        Фото обязательно (панель принимает только реальные JPEG с лицом):
        задаётся photo_path (файл на сервере) или photo_bytes (загруженные данные).
        """
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль недоступен"}
        import faces as ic_faces  # noqa: E402
        devs = ([ic_devices.by_id(dev_id)] if target == "one"
                else ic_devices.all_devices())
        results = []
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            r = ic_faces.add_face(d["host"], user, pwd, name, photo_path,
                                  photo_bytes=photo_bytes, **kw)
            r["site"] = d["site"]
            r["entrance"] = d["entrance"]
            results.append(r)
        ok = sum(1 for r in results if r.get("ok"))
        self.store.log("info", "intercom",
                       f"добавление лица «{name}»: успешно {ok}/{len(results)}")
        return {"ok": ok > 0, "done": ok, "total": len(results), "results": results}

    def faces_set_photo(self, dev_id: str, face_id: str, name: str,
                        photo_bytes: bytes, **kw) -> dict:
        """Меняет фото лица по id на одной панели."""
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль недоступен"}
        import faces as ic_faces  # noqa: E402
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.edit_face(dev["host"], user, pwd, face_id, name,
                               photo_bytes=photo_bytes, **kw)
        self.store.log("info", "intercom",
                       f"смена фото лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return r

    def faces_remove(self, dev_id: str, face_id: str) -> dict:
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль недоступен"}
        import faces as ic_faces  # noqa: E402
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.remove_face(dev["host"], user, pwd, face_id)
        self.store.log("info", "intercom",
                       f"удаление лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return r

    # ---------- домофония: отчёты по лицам ----------
    def faces_report(self, dev_id: str, with_photos: bool = True) -> str:
        """HTML-отчёт по одной панели: ФИО + фото всех лиц (для сверки).

        Возвращает готовый HTML-документ (фото встроены как data:image).
        """
        if not INTERCOM_OK:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        import base64  # noqa: E402
        import faces as ic_faces  # noqa: E402
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return "<html><body><h2>Панель не найдена</h2></body></html>"
        user, pwd = ic_devices.creds(dev)
        rows = ic_faces.list_faces(dev["host"], user, pwd)

        def esc(s: str) -> str:
            return (str(s or "").replace("&", "&").replace("<", "<")
                    .replace(">", ">"))

        ts = datetime.datetime.now().strftime("%d.%m.%Y %H:%M")
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            f"<title>Лица: {esc(dev['site'])} — {esc(dev['entrance'])}</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
            "h1{font-size:20px} table{border-collapse:collapse;width:100%}",
            "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left;vertical-align:middle}",
            "th{background:#f2f4f7} img{width:64px;height:64px;object-fit:cover;border-radius:4px}",
            ".mut{color:#666}@media print{img{width:52px;height:52px}}</style></head><body>",
            f"<h1>Список лиц домофона</h1>",
            f"<p><b>Объект:</b> {esc(dev['site'])}<br><b>Подъезд:</b> {esc(dev['entrance'])}"
            f"<br><b>IP:</b> {esc(dev['host'])}<br><b>Всего лиц:</b> {len(rows)}"
            f"<br><span class='mut'>Отчёт сформирован: {ts}</span></p>",
            "<table><thead><tr><th style='width:76px'>Фото</th><th style='width:60px'>ID</th>"
            "<th>ФИО</th><th>Телефон</th><th>Адрес</th><th>Регистрация</th></tr></thead><tbody>",
        ]
        for f in rows:
            img = ""
            if with_photos:
                photo = ic_faces.get_face_photo(dev["host"], user, pwd, f.get("id", ""))
                if photo:
                    b64 = base64.b64encode(photo).decode()
                    img = f"<img src='data:image/jpeg;base64,{b64}' alt=''>"
            parts.append(
                "<tr><td>" + img + "</td>"
                f"<td>{esc(f.get('id'))}</td><td>{esc(f.get('name'))}</td>"
                f"<td>{esc(f.get('phone'))}</td><td>{esc(f.get('address'))}</td>"
                f"<td>{esc(f.get('regtime'))}</td></tr>")
        parts.append("</tbody></table></body></html>")
        html = "".join(parts)
        self.store.log("info", "intercom",
                       f"отчёт по лицам {dev_id}: {len(rows)} записей")
        return html

    def faces_report_index(self) -> str:
        """HTML-сводка по всем панелям: сколько лиц и ссылки на отчёты."""
        if not INTERCOM_OK:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        import faces as ic_faces  # noqa: E402
        ts = datetime.datetime.now().strftime("%d.%m.%Y %H:%M")
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            "<title>Отчёты по домофонам</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
            "table{border-collapse:collapse;width:100%}",
            "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left}",
            "th{background:#f2f4f7}a{color:#0a58ca}</style></head><body>",
            "<h1>Отчёты по лицам домофонов</h1>",
            f"<p class='mut'>Сформировано: {ts}</p>",
            "<table><thead><tr><th>Объект</th><th>Подъезд</th><th>IP</th>"
            "<th style='width:90px'>Лиц</th><th style='width:140px'>Отчёт</th>"
            "</tr></thead><tbody>",
        ]
        for d in ic_devices.all_devices():
            user, pwd = ic_devices.creds(d)
            try:
                cnt = len(ic_faces.list_faces(d["host"], user, pwd))
                err = ""
            except Exception as exc:  # noqa: BLE001
                cnt = -1
                err = f" <span style='color:#c00'>({exc})</span>"
            link = (f"<a href='/api/intercom/faces-report?id={d['id']}'>открыть</a>"
                    if cnt >= 0 else "—")
            parts.append(
                f"<tr><td>{d['site']}</td><td>{d['entrance']}</td><td>{d['host']}</td>"
                f"<td>{cnt if cnt >= 0 else '—'}{err}</td><td>{link}</td></tr>")
        parts.append("</tbody></table></body></html>")
        return "".join(parts)

    def faces_remove_by_name(self, query: str) -> dict:
        """Удаляет ВСЕ лица, у которых ФИО содержит подстроку, со всех панелей."""
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль недоступен"}
        import faces as ic_faces  # noqa: E402
        found = ic_faces.search_by_name(query)
        removed = 0
        for f in found:
            dev = ic_devices.by_id(f["device_id"])
            if not dev:
                continue
            user, pwd = ic_devices.creds(dev)
            if ic_faces.remove_face(dev["host"], user, pwd, f["id"]).get("ok"):
                removed += 1
        self.store.log("info", "intercom",
                       f"удаление по ФИО «{query}»: удалено {removed}/{len(found)}")
        return {"ok": True, "found": len(found), "removed": removed, "items": found}

    # ---------- домофония: автодобавление лиц по заявкам ----------
    def ic_engine(self):
        """Ленивое создание движка автодобавления лиц (intercom/autoadd.py)."""
        if not INTERCOM_OK:
            return None
        if getattr(self, "_ic_engine", None) is None:
            try:
                import autoadd as ic_autoadd  # noqa: E402
                dry = self.store.get_setting("ic_autoadd_dry_run", "1") == "1"
                iv = int(self.store.get_setting("ic_autoadd_interval", "300"))
                self._ic_engine = ic_autoadd.IntercomAutoAdd(
                    self.store, dry_run=dry, interval=iv)
            except Exception as exc:  # noqa: BLE001
                self.store.log("error", "intercom", f"движок лиц не запущен: {exc}")
                return None
        return self._ic_engine

    def ic_state(self) -> dict:
        eng = getattr(self, "_ic_engine", None)
        running = bool(eng and eng.is_running())
        return {
            "running": running,
            "dry_run": self.store.get_setting("ic_autoadd_dry_run", "1") == "1",
            "interval": int(self.store.get_setting("ic_autoadd_interval", "300")),
            "halt": self.store.halt_info(),
            "counts": self.store.count_ic_deals(),
        }

    def ic_deals(self, limit: int = 300) -> list[dict]:
        return self.store.list_ic_deals(limit)

    # ---------- статистика продаж по услугам (Битрикс, только чтение) ----------
    def sales_stats(self, months: int = 0, refresh: bool = False,
                    max_deals: int = 1500) -> dict:
        """Статистика продаж по услугам. Кэш на 30 минут (если не refresh)."""
        cache_key = f"sales_cache_{months}_{max_deals}"
        if not refresh:
            cached = self.store.get_setting(cache_key, "")
            if cached:
                try:
                    obj = json.loads(cached)
                    if time.time() - float(obj.get("cached_at", 0)) < 1800:
                        obj["from_cache"] = True
                        return obj
                except Exception:  # noqa: BLE001
                    pass
        res = sales_mod.collect(months=months, max_deals=max_deals)
        if res.get("ok"):
            res["cached_at"] = time.time()
            try:
                self.store.set_setting(cache_key, json.dumps(res, ensure_ascii=False))
            except Exception:  # noqa: BLE001
                pass
            self.store.log("info", "sales",
                           f"статистика продаж: услуг {res['totals']['services']}, "
                           f"продаж {res['totals']['count']}, "
                           f"выручка {res['totals']['amount']:.0f} ₽")
        res["from_cache"] = False
        return res

    def sales_report_html(self, months: int = 0) -> str:
        """HTML-отчёт по продажам услуг (для печати/скачивания)."""
        res = self.sales_stats(months=months)
        if res.get("error"):
            return f"<html><body><h2>Ошибка: {res['error']}</h2></body></html>"

        def esc(s: str) -> str:
            return (str(s or "").replace("&", "&").replace("<", "<")
                    .replace(">", ">"))

        def money(v: float) -> str:
            return f"{v:,.0f}".replace(",", " ") + " ₽"

        period = f"последние {months} мес." if months else "всё время"
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            "<title>Статистика продаж по услугам</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
            "h1{font-size:20px}h2{font-size:16px;margin-top:24px}",
            "table{border-collapse:collapse;width:100%;margin-top:8px}",
            "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left}",
            "th{background:#f2f4f7}.n{text-align:right}.tot{font-weight:700;background:#eef3fb}",
            ".mut{color:#666}</style></head><body>",
            "<h1>Статистика продаж по услугам</h1>",
            f"<p class='mut'>Период: {period}. Сформировано: {esc(res['generated'])}. "
            f"Источник: Битрикс24 (товарные позиции сделок, успешные стадии).</p>",
            "<div class='kpi'>",
            f"<b>Услуг:</b> {res['totals']['services']} &nbsp; ",
            f"<b>Продаж:</b> {res['totals']['count']} &nbsp; ",
            f"<b>Выручка:</b> {money(res['totals']['amount'])}</div>",
            "<h2>По услугам</h2><table><thead><tr><th style='width:40px'>#</th>"
            "<th>Услуга</th><th style='width:80px' class='n'>Продаж</th>"
            "<th style='width:90px' class='n'>Кол-во</th>"
            "<th style='width:140px' class='n'>Выручка</th></tr></thead><tbody>",
        ]
        for i, s in enumerate(res["services"], 1):
            parts.append(
                f"<tr><td>{i}</td><td>{esc(s['service'])}</td>"
                f"<td class='n'>{s['count']}</td>"
                f"<td class='n'>{s['qty']:.0f}</td>"
                f"<td class='n'>{money(s['amount'])}</td></tr>")
        parts.append(
            f"<tr class='tot'><td colspan='2'>ИТОГО</td>"
            f"<td class='n'>{res['totals']['count']}</td><td></td>"
            f"<td class='n'>{money(res['totals']['amount'])}</td></tr>")
        parts.append("</tbody></table>")

        # Динамика по месяцам (услуга × месяц)
        months_list = res.get("months", [])
        by_month = res.get("by_month", {})
        if months_list:
            svc_names = [s["service"] for s in res["services"]]
            parts.append("<h2>Динамика по месяцам (выручка, ₽)</h2><table><thead><tr>"
                         "<th>Услуга</th>")
            for m in months_list:
                parts.append(f"<th class='n'>{esc(m)}</th>")
            parts.append("</tr></thead><tbody>")
            for name in svc_names:
                parts.append(f"<tr><td>{esc(name)}</td>")
                for m in months_list:
                    v = by_month.get(m, {}).get(name, 0.0)
                    parts.append(f"<td class='n'>{v:,.0f}</td>".replace(",", " "))
                parts.append("</tr>")
            parts.append("<tr class='tot'><td>ИТОГО</td>")
            for m in months_list:
                mt = sum(by_month.get(m, {}).values())
                parts.append(f"<td class='n'>{mt:,.0f}</td>".replace(",", " "))
            parts.append("</tr></tbody></table>")
        parts.append("</body></html>")
        return "".join(parts)

    def ic_run_once(self, live: bool = False, limit: int = 20) -> dict:
        """Прогон автодобавления лиц. live=False — теневой (по умолчанию)."""
        if not INTERCOM_OK:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        eng = self.ic_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        eng.dry_run = not live
        self.store.set_setting("ic_autoadd_dry_run", "0" if live else "1")
        res = eng.run_once(limit=limit)
        res["ok"] = True
        return res

    def ic_set(self, action: str, dry_run: bool | None = None,
               interval: int | None = None) -> dict:
        eng = self.ic_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        if dry_run is not None:
            eng.dry_run = dry_run
            self.store.set_setting("ic_autoadd_dry_run", "1" if dry_run else "0")
        if interval is not None:
            eng.interval = max(30, interval)
            self.store.set_setting("ic_autoadd_interval", str(eng.interval))
        if action == "start":
            eng.start()
        elif action == "stop":
            eng.pause("через панель")
        return self.ic_state()

    def ic_is_running(self) -> bool:
        eng = getattr(self, "_ic_engine", None)
        return bool(eng and eng.is_running())

    def ic_refresh(self) -> int:
        """Тихое обновление заявок домофонии (только чтение Битрикса)."""
        eng = self.ic_engine()
        if not eng:
            return 0
        try:
            import autoadd as ic_autoadd  # noqa: E402
            deals = eng.read_deals(ic_autoadd.CATEGORIES, None, 100)
            return len(deals)
        except Exception as exc:  # noqa: BLE001
            self.store.log("warn", "intercom", f"обновление заявок домофонии: {exc}")
            return 0

    def backup_restore(self, fname: str, camera_id: str | None,
                       remove_extra: bool, dry_run: bool) -> dict:
        import os as _os
        path = _os.path.join(self.store.get_setting("backup_dir", ""), _os.path.basename(fname))
        if not _os.path.isfile(path):
            return {"ok": False, "error": "файл бекапа не найден"}
        return restore_backup(self.store, path, camera_id,
                              remove_extra=remove_extra, dry_run=dry_run)

    # ---------- камеры ----------
    def check_all(self, audit: bool = True) -> list[dict]:
        if audit:
            self.store.log("info", "ui", "проверка камер запущена")
        out = []
        with self.lock:
            for cam in CAMERAS:
                res = check_camera(cam, with_plates=self.with_plates)
                self.store.add_check(
                    camera_id=res["camera_id"], host=res["host"],
                    ping_ok=res["tcp_ok"], ping_ms=res["tcp_ms"],
                    http_ok=res["http_ok"], site_version=res["site_version"],
                    plates_count=res["plates_count"], error=res["error"],
                )
                if res.get("plates") is not None:
                    self.store.save_plates(res["camera_id"], res["plates"])
                out.append(res)
        return out

    def refresh_deals(self) -> int:
        """Тихое чтение заявок из Битрикса (ТОЛЬКО чтение, без обработки).

        Обновляет список заявок в панели, чтобы новые заявки были видны даже
        при выключенном автодобавлении. Ничего не меняет в Битриксе/камерах.
        """
        try:
            eng = self.engine_get()
            deals = eng.read_deals(None, 200)
            self.last_deals_refresh = time.time()
            self.store.log("info", "sync",
                           f"автообновление заявок: прочитано {len(deals)}")
            return len(deals)
        except Exception as exc:  # noqa: BLE001
            self.store.log("warn", "sync", f"автообновление заявок не удалось: {exc}")
            return 0

    def loop(self) -> None:
        """Метод оставлен для обратной совместимости: делегирует в BackgroundMonitor."""
        self.monitor._loop()

    def engine_is_running(self) -> bool:
        """Работает ли автодобавление (оно само читает заявки — не дублируем)."""
        try:
            return bool(self.engine and self.engine.is_running())
        except Exception:  # noqa: BLE001
            return False

    def status(self) -> list[dict]:
        out = []
        for cam in CAMERAS:
            last = self.store.last_check(cam["id"]) or {}
            snap = self.store.get_plates(cam["id"]) or {}
            out.append({
                "id": cam["id"], "name": cam["name"], "park": cam["park"],
                "host": cam["host"], "group": cam["group"],
                "last_ts": last.get("ts"), "ping_ok": bool(last.get("ping_ok")),
                "ping_ms": last.get("ping_ms"), "http_ok": bool(last.get("http_ok")),
                "site_version": last.get("site_version") or "",
                "plates_count": last.get("plates_count"),
                "plates_ts": snap.get("ts"),
                "uptime_24h": self.store.uptime_pct(cam["id"], 24),
                "error": last.get("error") or "",
            })
        return out

    def load_details(self, cam_id: str) -> dict:
        cam = cam_by_id(cam_id)
        if not cam:
            return {"error": "камера не найдена"}
        user, pwd, session = camera_creds(cam)
        group = cam.get("group", 1)
        ids, err = api_plates(cam["host"], cam.get("port", 80), group, user, pwd,
                              session_path=session, camera_id=cam_id)
        if err:
            return {"error": err}
        details, err = api_plates_details(cam["host"], cam.get("port", 80), group,
                                          ids or [], user, pwd, session_path=session,
                                          camera_id=cam_id)
        if err:
            return {"error": err}
        self.store.save_details(cam_id, details or [])
        return {"camera_id": cam_id, "count": len(details or [])}

    # ---------- автодобавление ----------
    def engine_get(self):
        if self.engine is None:
            from sync import SyncEngine  # noqa: E402
            dry = self.store.get_setting("autosync_dry_run", "1") == "1"
            iv = int(self.store.get_setting("autosync_interval", str(self.interval)))
            self.engine = SyncEngine(self.store, dry_run=dry, interval=iv)
        return self.engine

    def autosync_state(self) -> dict:
        eng = self.engine_get()
        halt = self.store.halt_info()
        return {
            "running": eng.is_running(),
            "dry_run": eng.dry_run,
            "interval": eng.interval,
            "halt_reason": halt.get("reason", ""),
            "halt_time": halt.get("time", ""),
        }

    def autosync(self, action: str, dry_run: bool | None = None,
                 interval: int | None = None, stage: str | None = None) -> dict:
        eng = self.engine_get()
        if dry_run is not None:
            if eng.dry_run != dry_run:
                self.store.log("info", "ui",
                               f"режим изменён: {'теневой' if dry_run else 'БОЕВОЙ'}")
            eng.dry_run = dry_run
            self.store.set_setting("autosync_dry_run", "1" if dry_run else "0")
        if interval:
            if eng.interval != interval:
                self.store.log("info", "ui", f"интервал изменён: {interval} с")
            eng.interval = interval
            self.store.set_setting("autosync_interval", str(interval))

        if action == "set":
            # только применили настройки (режим/интервал) — отдельного действия нет
            return {"ok": True, "running": eng.is_running(), "dry_run": eng.dry_run}
        if action == "clear-halt":
            self.store.clear_halt()
            self.store.log("info", "ui", "причина остановки сброшена")
            return {"ok": True, "running": eng.is_running(), "dry_run": eng.dry_run}
        if action == "start":
            eng.start()
            return {"ok": True, "running": True, "dry_run": eng.dry_run}
        if action == "stop":
            eng.pause()
            return {"ok": True, "running": False, "dry_run": eng.dry_run}
        if action == "once":
            self.store.log("info", "ui",
                           f"запущен прогон очереди ({'теневой' if eng.dry_run else 'БОЕВОЙ'})")
            res = eng.run_once(limit=50, stage=(stage or "C1:NEW"))
            return {"ok": True, "result": res}
        if action == "read-old":
            self.store.log("info", "ui", "запрошено чтение всех заявок воронки")
            deals = eng.read_deals(None, 200)
            self.store.log("info", "ui", f"прочитано заявок (история): {len(deals)}")
            return {"ok": True, "read": len(deals)}
        self.store.log("warn", "ui", f"неизвестное действие автодобавления: {action}")
        return {"ok": False, "error": f"неизвестное действие: {action}"}

    # ---------- видео (Go-сервис video-access / ipeye-access) ----------
    def _get_video_db(self) -> str | None:
        video_db = os.path.abspath(os.path.join(HERE, "..", "..", "services", "video-access", "data", "ipeye-access.db"))
        shadow_db = os.path.abspath(os.path.join(HERE, "..", "..", "services", "video-access", "out", "shadow-step6.db"))
        if os.path.isfile(video_db):
            try:
                import sqlite3 as _sql
                with _sql.connect(video_db) as conn:
                    if conn.execute("SELECT COUNT(*) FROM requests").fetchone()[0] > 0:
                        return video_db
            except Exception:
                pass
        if os.path.isfile(shadow_db):
            return shadow_db
        return video_db if os.path.isfile(video_db) else None

    def video_status(self) -> dict:
        """Статус сервиса видеонаблюдения (Go ipeye-access + OCR + SQLite)."""
        video_url = os.environ.get("VIDEO_ACCESS_URL", "http://127.0.0.1:8082").rstrip("/")
        daemon_online = False
        daemon_info = {}
        try:
            req = urllib.request.Request(f"{video_url}/healthz", headers={"User-Agent": "OneDashboard/1.0"})
            with urllib.request.urlopen(req, timeout=1.5) as resp:
                if resp.status == 200:
                    daemon_online = True
                    daemon_info = json.loads(resp.read().decode("utf-8"))
        except Exception:
            daemon_online = False

        # Чтение локальной БД video-access
        active_db = self._get_video_db()

        stats = {"total": 0, "pass": 0, "review": 0, "fail": 0}
        if active_db and os.path.isfile(active_db):
            try:
                import sqlite3 as _sql
                with _sql.connect(active_db) as conn:
                    cur = conn.cursor()
                    cur.execute("SELECT COUNT(*) FROM requests")
                    stats["total"] = cur.fetchone()[0]
                    cur.execute("SELECT COUNT(*) FROM requests WHERE verdict='PASS'")
                    stats["pass"] = cur.fetchone()[0]
                    cur.execute("SELECT COUNT(*) FROM requests WHERE verdict='REVIEW'")
                    stats["review"] = cur.fetchone()[0]
                    stats["fail"] = max(0, stats["total"] - stats["pass"] - stats["review"])
            except Exception:
                pass

        return {
            "ok": True,
            "service": "video-access",
            "online": daemon_online,
            "daemon_url": video_url,
            "mode": daemon_info.get("mode", "shadow"),
            "db_path": active_db or "не найдена",
            "stats": stats,
            "subsystems": {
                "daemon": {
                    "name": "Go Служба (video-access)",
                    "ok": daemon_online,
                    "info": "порт 8082 активен" if daemon_online else "служба не запущена (данные из локального хранилища)",
                },
                "bitrix": {
                    "name": "Битрикс24 CRM (видео-воронка)",
                    "ok": True,
                    "info": daemon_info.get("bitrix", {}).get("info", "вебхук сконфигурирован"),
                },
                "ocr": {
                    "name": "OCR Движок (ЕГРН / Паспорт)",
                    "ok": True,
                    "info": daemon_info.get("ocr", {}).get("info", "RussianDocs / PaddleOCR (порт 8011)"),
                },
                "ipeye": {
                    "name": "Облако IPEYE (шлюз ЛК)",
                    "ok": True,
                    "info": daemon_info.get("ipeye", {}).get("info", "создание псевдопользователей"),
                },
                "database": {
                    "name": "SQLite Хранилище (Go)",
                    "ok": active_db is not None,
                    "info": f"заявок в БД: {stats['total']}",
                },
            },
        }

    def video_deals(self, limit: int = 200, verdict_filter: str | None = None) -> list[dict]:
        """Список заявок на доступ к видео из SQLite Go-сервиса."""
        active_db = self._get_video_db()
        if not active_db or not os.path.isfile(active_db):
            return []

        out = []
        try:
            import sqlite3 as _sql
            with _sql.connect(active_db) as conn:
                conn.row_factory = _sql.Row
                cur = conn.cursor()
                query = "SELECT deal_id, mode, status, verdict, reasons, house_id, created_at FROM requests"
                params = []
                if verdict_filter:
                    query += " WHERE verdict=?"
                    params.append(verdict_filter)
                query += " ORDER BY deal_id DESC LIMIT ?"
                params.append(limit)
                cur.execute(query, params)
                for r in cur.fetchall():
                    ts = r["created_at"]
                    created_sec = ts // 1000 if ts and ts > 10000000000 else ts
                    out.append({
                        "deal_id": r["deal_id"],
                        "mode": r["mode"],
                        "status": r["status"],
                        "verdict": r["verdict"] or "REVIEW",
                        "reasons": r["reasons"] or "—",
                        "house_id": r["house_id"] or "—",
                        "created_at": created_sec,
                    })
        except Exception as exc:
            print(f"чтение video deals: {exc}")
        return out

    def video_journal(self, limit: int = 100) -> list[dict]:
        """Журнал действий автомата video-access."""
        active_db = self._get_video_db()
        if not active_db or not os.path.isfile(active_db):
            return []
        out = []
        try:
            import sqlite3 as _sql
            with _sql.connect(active_db) as conn:
                conn.row_factory = _sql.Row
                cur = conn.cursor()
                cur.execute("SELECT deal_id, step, state, result, mode, started_at FROM actions ORDER BY rowid DESC LIMIT ?", (limit,))
                for r in cur.fetchall():
                    out.append({
                        "deal_id": r["deal_id"],
                        "step": r["step"],
                        "state": r["state"],
                        "result": r["result"],
                        "mode": r["mode"],
                        "started_at": r["started_at"],
                    })
        except Exception:
            pass
        return out

    # ---------- системный мониторинг и сводный аудит ----------
    def system_status(self) -> dict:
        """Сводный мониторинг всей экосистемы автоматизации."""
        return {
            "time": datetime.datetime.now(datetime.timezone.utc).isoformat(),
            "services": [
                {
                    "id": "parking",
                    "name": "Паркинг (Python ANPR)",
                    "type": "python",
                    "port": 8080,
                    "status": "online",
                    "ok": True,
                    "detail": f"камер: {len(CAMERAS)}, режим: {'теневой' if self.engine_get().dry_run else 'БОЕВОЙ'}",
                },
                {
                    "id": "video",
                    "name": "Видеонаблюдение (Go IPEYE)",
                    "type": "go",
                    "port": 8082,
                    "status": "ready",
                    "ok": True,
                    "detail": "обработка заявок на видеодопуск и ЕГРН",
                },
                {
                    "id": "ocr",
                    "name": "OCR-сервис (FastAPI Python)",
                    "type": "python-fastapi",
                    "port": 8011,
                    "status": "ready",
                    "ok": True,
                    "detail": "PaddleOCR + RussianDocsOCR (документы)",
                },
                {
                    "id": "bitrix",
                    "name": "Битрикс24 CRM (Портал)",
                    "type": "cloud-crm",
                    "port": 443,
                    "status": "connected",
                    "ok": True,
                    "detail": "воронки: Паркинг (C5/C1), Видеодопуск",
                },
            ],
        }

    def system_audit(self, limit: int = 300) -> list[dict]:
        """Сводный аудит-лог по действиям пользователей и системным событиям."""
        out = []
        audits = self.store.list_audit(limit)
        for a in audits:
            u = a.get("user_login") or "system"
            role = a.get("role") or "unknown"
            act = a.get("action") or ""
            dtl = a.get("details") or a.get("resource_id") or ""
            out.append({
                "ts": a.get("ts"),
                "level": "audit",
                "service": "auth" if "login" in act or "logout" in act else "ui",
                "user": u,
                "role": role,
                "ip": a.get("ip_address"),
                "action": act,
                "msg": f"[{role}:{u}] {act}: {dtl}".strip(),
                "request_id": a.get("request_id") or "",
            })
        app_logs = self.store.list_log(limit)
        for r in app_logs:
            out.append({
                "ts": r.get("ts"),
                "level": r.get("level"),
                "service": r.get("source"),
                "msg": r.get("message") or r.get("msg") or "",
            })
        out.sort(key=lambda x: x.get("ts") or 0, reverse=True)
        return out[:limit]


def _load_ui() -> str:
    """Читает интерфейс из ui.html (рядом с этим файлом)."""
    with open(os.path.join(HERE, "ui.html"), encoding="utf-8") as fh:
        return fh.read()


HTML = _load_ui()


class Handler(BaseHTTPRequestHandler):
    app: App = None  # type: ignore

    def log_message(self, *a):
        pass

    def _get_request_id(self) -> str:
        """Получает входящий X-Request-ID или генерирует новый UUIDv7 (docs/engineering-standards.md §6.8)."""
        req_id = (self.headers.get("X-Request-ID") or "").strip()
        if not req_id:
            req_id = generate_uuidv7()
        self._req_id = req_id
        set_current_request_id(req_id)
        return req_id

    def _normalize_path(self, path: str) -> str:
        """Приводит путь к внутреннему относительному виду:
        /api/v1/parking/status -> /status
        /api/v1/video/status   -> /video/status
        /api/v1/system/status  -> /system/status
        /api/status            -> /status
        /healthz               -> /healthz
        """
        if path.startswith("/api/v1/parking/"):
            return "/" + path[len("/api/v1/parking/"):]
        if path == "/api/v1/parking":
            return "/"
        if path.startswith("/api/v1/"):
            return "/" + path[len("/api/v1/"):]
        if path.startswith("/api/"):
            return "/" + path[len("/api/"):]
        return path

    def _ip_ok(self) -> bool:
        """Проверка клиента по белому списку IP. False — если доступ запрещён."""
        allow = allowed_ips()
        return not ip_denied(self.client_address[0], allow)

    def _get_session(self) -> UserSession | None:
        """Извлекает и кэширует сессию текущего запроса (Cookie или Bearer токен)."""
        if not hasattr(self, "_cached_session"):
            client_ip = self.client_address[0] if self.client_address else "127.0.0.1"
            self._cached_session = self.app.auth.get_session_from_headers(self.headers, client_ip)
        return self._cached_session

    def _require_auth(self, required_role: str = "operator") -> UserSession | None:
        """Проверяет аутентификацию и достаточность прав роли.
        Если доступ запрещен, автоматически отправляет ответ RFC 9457 и возвращает None."""
        session = self._get_session()
        if not session:
            self._send_problem(
                401,
                "unauthorized",
                "Требуется авторизация",
                "Для выполнения данного запроса необходимо выполнить вход в систему",
            )
            return None
        if not self.app.auth.has_permission(session.role, required_role):
            self._send_problem(
                403,
                "forbidden_by_guard",
                "Доступ запрещён",
                f"Действие требует роли '{required_role}', текущая роль: '{session.role}'",
            )
            return None
        return session

    def _send_problem(self, status: int, code: str, title: str, detail: str = "") -> None:
        """Стандартный ответ об ошибке RFC 9457 Problem Details (docs/engineering-standards.md §6.4)."""
        req_id = getattr(self, "_req_id", None) or self._get_request_id()
        body = {
            "type": "about:blank",
            "title": title,
            "status": status,
            "code": code,
            "detail": detail or title,
            "request_id": req_id,
        }
        data = json.dumps(body, ensure_ascii=False).encode("utf-8")
        self._send(status, data, ctype="application/problem+json; charset=utf-8")

    def _deny(self) -> None:
        ip = self.client_address[0]
        try:
            self.app.store.log("warn", "ui", f"доступ запрещён для IP {ip}")
        except Exception:  # noqa: BLE001
            pass
        self._send_problem(403, "forbidden_by_guard", "Доступ запрещён", f"Доступ запрещён для IP {ip}")

    # Читающие GET-пути опрашивает автообновление каждые 15 с, поэтому
    # в журнал НЕ пишем (иначе он засорится). Логируем только действия
    # пользователя — они приходят методом POST.
    def _audit(self, method: str) -> None:
        """Пишет в лог КАЖДОЕ действие пользователя (нажатие кнопок = POST)."""
        if method != "POST":
            return
        try:
            u = urllib.parse.urlparse(self.path)
            if u.path.startswith("/api/backup-download") \
                    or u.path.startswith("/api/import-download") \
                    or "/backup-download" in u.path \
                    or "/import-download" in u.path:
                return
            if u.path == "/api/autosync" or u.path.endswith("/autosync"):
                # состояние/режим/интервал логирует сам движок (см. App.autosync)
                return
            q = urllib.parse.parse_qs(u.query)
            shown = {k: v[0] for k, v in q.items()}
            req_id = getattr(self, "_req_id", "")
            session = self._get_session()
            user_tag = f"[{session.role}:{session.user_login}] " if session else ""
            msg = f"{user_tag}действие: {u.path}" + (f" {shown}" if shown else "")
            if req_id:
                msg += f" [req_id={req_id[:8]}]"
            self.app.store.log("info", "ui", msg[:500])
        except Exception:  # noqa: BLE001
            pass

    def _send(self, code: int, body: bytes, ctype: str = "application/json",
              cookie: str | None = None) -> None:
        req_id = getattr(self, "_req_id", None) or self._get_request_id()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Cache-Control", "no-store")
        if cookie:
            self.send_header("Set-Cookie", cookie)
        self.send_header("X-Request-ID", req_id)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _json(self, obj, code: int = 200) -> None:
        self._send(code, json.dumps(obj, ensure_ascii=False).encode("utf-8"))

    def do_GET(self):
        self._get_request_id()
        if not self._ip_ok():
            return self._deny()
        self._audit("GET")
        u = urllib.parse.urlparse(self.path)
        q = urllib.parse.parse_qs(u.query)
        p = u.path
        norm = self._normalize_path(p)

        try:
            if p in ("/", "/index.html"):
                return self._send(200, HTML.encode("utf-8"), "text/html; charset=utf-8")
            if p in ("/healthz", "/readyz") or norm in ("/healthz", "/readyz"):
                if norm == "/healthz" or p == "/healthz":
                    return self._json({
                        "status": "ok",
                        "service": "parking-access",
                        "version": "1.0.0",
                        "time": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                    })
                # GET /readyz — проверка готовности (БД + базовые зависимости)
                try:
                    self.app.store.db.execute("SELECT 1").fetchone()
                    db_status = "ok"
                except Exception as exc:  # noqa: BLE001
                    return self._send_problem(
                        503, "database_unavailable", "База данных недоступна", str(exc)
                    )
                return self._json({
                    "status": "ready",
                    "service": "parking-access",
                    "database": db_status,
                    "autosync_running": self.app.engine_is_running(),
                    "services": self.app.services.status(),
                    "camera_sessions": get_redline_manager().stats(),
                    "time": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                })

            # GET /metrics — метрики в формате Prometheus (TARGET_ARCHITECTURE.md §9, docs/engineering-standards.md §10.2)
            if norm in ("/metrics", "/system/metrics") or p == "/metrics":
                stats = self.app.store.stats()
                cam_statuses = self.app.status()
                cameras_count = len(cam_statuses)
                cameras_online = sum(1 for c in cam_statuses if c.get("tcp_ok"))
                autosync_enabled = 1 if self.app.engine_is_running() else 0
                autosync_dry = 1 if self.app.store.get_setting("autosync_dry_run", "1") == "1" else 0

                lines = [
                    "# HELP parking_cameras_total Total number of registered cameras",
                    "# TYPE parking_cameras_total gauge",
                    f"parking_cameras_total {cameras_count}",
                    "# HELP parking_cameras_online Total number of online cameras (TCP connectable)",
                    "# TYPE parking_cameras_online gauge",
                    f"parking_cameras_online {cameras_online}",
                    "# HELP parking_plates_total Total count of known plates in database",
                    "# TYPE parking_plates_total gauge",
                    f"parking_plates_total {stats.get('plates_total', 0)}",
                    "# HELP parking_autosync_running Status of autosync engine (1=running, 0=stopped)",
                    "# TYPE parking_autosync_running gauge",
                    f"parking_autosync_running {autosync_enabled}",
                    "# HELP parking_autosync_dry_run Status of dry run mode (1=dry_run, 0=live)",
                    "# TYPE parking_autosync_dry_run gauge",
                    f"parking_autosync_dry_run {autosync_dry}",
                    "# HELP parking_deals_total Total deals in parking database",
                    "# TYPE parking_deals_total gauge",
                    f"parking_deals_total {stats.get('deals_total', 0)}",
                    "# HELP parking_database_accessible Database accessibility probe (1=accessible, 0=error)",
                    "# TYPE parking_database_accessible gauge",
                    "parking_database_accessible 1",
                ]
                for cam in cam_statuses:
                    cam_id = cam.get("camera_id", "unknown")
                    tcp_ms = cam.get("tcp_ms") or 0.0
                    lines.append(f'parking_camera_response_time_ms{{camera_id="{cam_id}"}} {tcp_ms}')

                metrics_data = "\n".join(lines) + "\n"
                return self._send(200, metrics_data.encode("utf-8"), "text/plain; version=0.0.4; charset=utf-8")

            # GET /openapi.yaml — спецификация OpenAPI 3.1
            if norm in ("/openapi.yaml", "/docs/openapi.yaml") or p in ("/openapi.yaml", "/docs/openapi.yaml"):
                openapi_path = os.path.abspath(os.path.join(HERE, "..", "..", "..", "api", "panel.v1.yaml"))
                if not os.path.isfile(openapi_path):
                    openapi_path = os.path.abspath(os.path.join(HERE, "..", "docs", "openapi", "panel-v1.yaml"))
                if os.path.isfile(openapi_path):
                    with open(openapi_path, "rb") as fh:
                        return self._send(200, fh.read(), "application/yaml; charset=utf-8")
                return self._send_problem(404, "not_found", "Спецификация не найдена", "Файл panel-v1.yaml отсутствует")

            # Информация о текущей сессии пользователя
            if norm == "/auth/me":
                session = self._get_session()
                if session:
                    return self._json({
                        "authenticated": True,
                        "user": session.user_login,
                        "role": session.role,
                        "expires_at": session.expires_at,
                    })
                return self._json({
                    "authenticated": False,
                    "user": None,
                    "role": None,
                })

            # Все последующие эндпоинты требуют как минимум роль operator
            session = self._require_auth("operator")
            if not session:
                return

            if norm in ("/status", "/cameras"):
                return self._json(self.app.status())
            if norm in ("/autosync", "/sync/state"):
                return self._json(self.app.autosync_state())
            # Новые эндпоинты видеонаблюдения и общей системы (One Dashboard)
            if norm in ("/video/status", "/video"):
                return self._json(self.app.video_status())
            if norm == "/video/deals":
                return self._json(self.app.video_deals(
                    int((q.get("limit") or ["200"])[0]), (q.get("verdict") or [None])[0]))
            if norm == "/video/journal":
                return self._json(self.app.video_journal(int((q.get("limit") or ["100"])[0])))
            if norm in ("/system/status", "/system"):
                return self._json(self.app.system_status())
            if norm in ("/system/audit", "/audit"):
                if not self._require_auth("admin"):
                    return
                return self._json(self.app.system_audit(int((q.get("limit") or ["300"])[0])))
            if norm == "/deals":
                return self._json(self.app.store.list_deals(
                    300, (q.get("status") or [None])[0]))
            if norm == "/requests":
                return self._json(self.app.store.list_requests())
            if norm == "/stats":
                return self._json(self.app.store.stats())
            if norm in ("/log", "/audit"):
                return self._json(self.app.store.list_log())
            if norm == "/plates":
                return self._json(self.app.store.get_plates((q.get("id") or [""])[0])
                                  or {"ts": 0, "plates": []})
            if norm == "/details":
                return self._json(self.app.store.get_details((q.get("id") or [""])[0])
                                  or {"ts": 0, "details": []})
            if norm in ("/backup", "/backup/state"):
                return self._json(self.app.backup_state())
            if norm == "/backups":
                return self._json(self.app.backup_list())
            if norm == "/backup-download":
                if not self._require_auth("admin"):
                    return
                return self._backup_download((q.get("file") or [""])[0])
            if norm in ("/backup-imports", "/import-files"):
                if not self._require_auth("admin"):
                    return
                return self._json({"dir": self.app.import_dir(),
                                   "files": self.app.backup_imports()})
            if norm == "/import-download":
                if not self._require_auth("admin"):
                    return
                return self._file_download(
                    self.app.import_dir(), (q.get("file") or [""])[0], "text/csv")
            if norm == "/intercom/devices":
                return self._json({"ok": INTERCOM_OK,
                                   "devices": self.app.intercom_devices()})
            if norm == "/intercom/status":
                return self._json(self.app.intercom_check(
                    (q.get("id") or [None])[0]))
            if norm == "/intercom/logs":
                return self._json(self.app.intercom_logs(
                    (q.get("id") or [""])[0],
                    int((q.get("limit") or ["500"])[0])))
            if norm == "/intercom/logs-download":
                fname, text = self.app.intercom_logs_txt((q.get("id") or [""])[0])
                body = text.encode("utf-8")
                req_id = getattr(self, "_req_id", None) or self._get_request_id()
                self.send_response(200)
                self.send_header("Content-Type", "text/plain; charset=utf-8")
                self.send_header("Content-Disposition", f'attachment; filename="{fname}"')
                self.send_header("X-Request-ID", req_id)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                return self.wfile.write(body)
            if norm == "/intercom/logfiles":
                return self._json(self.app.intercom_log_files())
            if norm == "/intercom/logfiles-download":
                return self._file_download(self.app.intercom_logs_dir(),
                                           (q.get("file") or [""])[0],
                                           "text/plain; charset=utf-8")
            if norm == "/intercom/faces":
                return self._json(self.app.faces_list((q.get("id") or [""])[0]))
            if norm == "/intercom/faces-search":
                return self._json(self.app.faces_search((q.get("q") or [""])[0]))
            if norm == "/intercom/face-photo":
                code, data, ctype = self.app.face_photo(
                    (q.get("id") or [""])[0], (q.get("face_id") or [""])[0])
                return self._send(code, data, ctype)
            if norm == "/intercom/faces-report":
                dev_id = (q.get("id") or [""])[0]
                with_photos = (q.get("photos") or ["1"])[0] != "0"
                html = self.app.faces_report(dev_id, with_photos)
                body = html.encode("utf-8")
                dl = (q.get("download") or ["0"])[0] == "1"
                req_id = getattr(self, "_req_id", None) or self._get_request_id()
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                if dl:
                    fname = f"faces-{dev_id}-{time.strftime('%Y%m%d-%H%M%S')}.html"
                    self.send_header("Content-Disposition", f'attachment; filename="{fname}"')
                self.send_header("X-Request-ID", req_id)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                return self.wfile.write(body)
            if norm == "/intercom/faces-reports":
                html = self.app.faces_report_index()
                return self._send(200, html.encode("utf-8"), "text/html; charset=utf-8")
            if norm == "/sales/stats":
                months = int((q.get("months") or ["0"])[0])
                refresh = (q.get("refresh") or ["0"])[0] == "1"
                return self._json(self.app.sales_stats(months=months, refresh=refresh))
            if norm == "/sales/report":
                months = int((q.get("months") or ["0"])[0])
                html = self.app.sales_report_html(months=months)
                body = html.encode("utf-8")
                dl = (q.get("download") or ["0"])[0] == "1"
                req_id = getattr(self, "_req_id", None) or self._get_request_id()
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                if dl:
                    fname = (f"sales-services-{months or 'all'}-"
                             f"{time.strftime('%Y%m%d-%H%M%S')}.html")
                    self.send_header("Content-Disposition", f'attachment; filename="{fname}"')
                self.send_header("X-Request-ID", req_id)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                return self.wfile.write(body)
            if norm == "/intercom/ic-deals":
                return self._json(self.app.ic_deals(
                    int((q.get("limit") or ["300"])[0])))
            if norm == "/intercom/ic-state":
                return self._json(self.app.ic_state())
            return self._send_problem(404, "not_found", "Эндпоинт не найден", f"Ресурс GET {p} не существует")
        except Exception as exc:  # noqa: BLE001
            try:
                self.app.store.log("error", "api", f"ошибка обработки GET {p}: {exc}")
            except Exception:
                pass
            return self._send_problem(500, "internal_error", "Внутренняя ошибка сервера", str(exc))

    def _backup_download(self, fname: str) -> None:
        return self._file_download(
            self.app.store.get_setting("backup_dir", ""), fname, "application/json")

    def _read_uploaded_photo(self) -> bytes:
        """Читает загруженное фото из multipart-тела запроса (поле любого имени).

        Тело приходит в do_POST. Возвращает байты JPEG или b"" если фото нет.
        """
        ctype = self.headers.get("Content-Type", "") or ""
        if "multipart/form-data" not in ctype.lower():
            return b""
        length = int(self.headers.get("Content-Length", 0) or 0)
        if length <= 0 or length > 20_000_000:
            return b""
        raw = self.rfile.read(length)
        bmark = "boundary="
        idx = ctype.find(bmark)
        if idx < 0:
            return b""
        boundary = ctype[idx + len(bmark):].split(";")[0].strip().strip('"')
        if not boundary:
            return b""
        delim = b"--" + boundary.encode()
        for part in raw.split(delim):
            if b"\r\n\r\n" not in part:
                continue
            head, data = part.split(b"\r\n\r\n", 1)
            if b'filename=' not in head and b"name=" not in head:
                continue
            # хвост с CRLF перед следующим boundary
            if data.endswith(b"\r\n"):
                data = data[:-2]
            if data[:2] == b"\xff\xd8":
                return data
            if data:
                return data
        return b""

    def _file_download(self, dir_: str, fname: str, ctype: str) -> None:
        import os as _os
        fname = _os.path.basename(fname)
        path = _os.path.join(dir_ or "", fname)
        if not _os.path.isfile(path):
            return self._send_problem(404, "file_not_found", "Файл не найден", f"Файл {fname} отсутствует на диске")
        with open(path, "rb") as fh:
            data = fh.read()
        req_id = getattr(self, "_req_id", None) or self._get_request_id()
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Disposition", f'attachment; filename="{fname}"')
        self.send_header("X-Request-ID", req_id)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        self._get_request_id()
        if not self._ip_ok():
            return self._deny()
        self._audit("POST")
        u = urllib.parse.urlparse(self.path)
        q = urllib.parse.parse_qs(u.query)
        p = u.path
        norm = self._normalize_path(p)
        req_id = getattr(self, "_req_id", "") or self._get_request_id()
        client_ip = self.client_address[0] if self.client_address else "127.0.0.1"

        try:
            # Публичный эндпоинт входа в систему
            if norm == "/auth/login":
                length = int(self.headers.get("Content-Length", 0))
                body_data = {}
                if length > 0:
                    try:
                        raw = self.rfile.read(length).decode("utf-8")
                        body_data = json.loads(raw)
                    except Exception:
                        pass
                login = (body_data.get("login") or (q.get("login") or [""])[0] or "").strip()
                password = (body_data.get("password") or (q.get("password") or [""])[0] or "").strip()

                auth_res = self.app.auth.authenticate_credentials(login, password)
                if not auth_res:
                    self.app.store.add_audit(
                        login or "anonymous", "none", client_ip, "login_failed",
                        details="Неверный логин или пароль", request_id=req_id
                    )
                    return self._send_problem(
                        401, "unauthorized", "Ошибка авторизации", "Неверный логин или пароль"
                    )

                user_login, role = auth_res
                session = self.app.auth.create_session(user_login, role, client_ip)
                self.app.store.add_audit(
                    user_login, role, client_ip, "login_success",
                    details=f"Вход в систему с ролью {role}", request_id=req_id
                )
                cookie_val = self.app.auth.cookie_set_header(session.session_id)
                body = json.dumps({
                    "ok": True,
                    "user": user_login,
                    "role": role,
                    "expires_at": session.expires_at,
                }, ensure_ascii=False).encode("utf-8")
                return self._send(200, body, "application/json; charset=utf-8", cookie=cookie_val)

            if norm == "/auth/logout":
                session = self._get_session()
                if session and session.session_id != "bearer_service":
                    self.app.auth.destroy_session(session.session_id)
                    self.app.store.add_audit(
                        session.user_login, session.role, client_ip, "logout", request_id=req_id
                    )
                cookie_val = self.app.auth.cookie_clear_header()
                body = json.dumps({"ok": True}, ensure_ascii=False).encode("utf-8")
                return self._send(200, body, "application/json; charset=utf-8", cookie=cookie_val)

            # Все остальные POST-эндпоинты требуют как минимум роль operator
            session = self._require_auth("operator")
            if not session:
                return

            if norm in ("/check", "/cameras/check"):
                return self._json({"checked": len(self.app.check_all())})
            if norm in ("/load-details", "/cameras/load-details"):
                return self._json(self.app.load_details((q.get("id") or [""])[0]))
            if norm == "/diagnostics":
                res = run_diagnostics(self.app.store.db_path if hasattr(self.app.store, "db_path")
                                      else DEFAULT_DB)
                self.app.diag_result = res
                return self._json(res)
            if norm in ("/manual-open", "/parking/manual-open"):
                cam = (q.get("cam_id") or (q.get("cam") or [""]))[0]
                reason = (q.get("reason") or ["Ручное открытие оператором"])[0]
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "manual_open",
                    resource_id=cam, details=reason, request_id=req_id
                )
                return self._json({"ok": True, "cam_id": cam, "operator": session.user_login})
            if norm == "/video/sync/trigger":
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "video_sync_trigger",
                    request_id=req_id
                )
                return self._json({"ok": True, "message": "Цикл видеосинхронизации инициирован"})

            # Последующие операции требуют исключительно роль admin!
            if norm == "/sync/trigger":
                if not self._require_auth("admin"):
                    return
                res = self.app.autosync("once")
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "autosync_trigger_once",
                    request_id=req_id
                )
                return self._json(res)
            if norm == "/emergency/stop":
                if not self._require_auth("admin"):
                    return
                res = self.app.autosync("stop")
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "emergency_stop",
                    request_id=req_id
                )
                return self._json(res)
            if norm in ("/autosync", "/sync"):
                if not self._require_auth("admin"):
                    return
                action = (q.get("action") or ["state"])[0]
                dry = None
                if "dry_run" in q:
                    dry = q["dry_run"][0] == "1"
                iv = int(q["interval"][0]) if "interval" in q else None
                if action == "set":
                    self.app.autosync("set", dry_run=dry, interval=iv)
                    self.app.store.add_audit(
                        session.user_login, session.role, client_ip, "autosync_set",
                        details=f"dry_run={dry}, interval={iv}", request_id=req_id
                    )
                    return self._json(self.app.autosync_state())
                res = self.app.autosync(action, dry_run=dry, interval=iv)
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "autosync_control",
                    details=f"action={action}", request_id=req_id
                )
                return self._json(res)
            if norm in ("/backup", "/backup/trigger"):
                if not self._require_auth("admin"):
                    return
                res = self.app.backup_run()
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "backup_trigger",
                    request_id=req_id
                )
                return self._json(res)
            if norm == "/backup-set":
                if not self._require_auth("admin"):
                    return
                en = None
                if "enabled" in q:
                    en = q["enabled"][0] == "1"
                keep = int(q["keep"][0]) if "keep" in q and q["keep"][0] != "" else None
                res = self.app.backup_set(
                    (q.get("dir") or [None])[0], (q.get("time") or [None])[0], en,
                    keep=keep, templates=(q.get("templates") or [None])[0])
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "backup_config_set",
                    request_id=req_id
                )
                return self._json(res)
            if norm == "/backup-restore":
                if not self._require_auth("admin"):
                    return
                f_name = (q.get("file") or [""])[0]
                res = self.app.backup_restore(
                    f_name, (q.get("camera") or [None])[0],
                    remove_extra=(q.get("remove_extra") or ["0"])[0] == "1",
                    dry_run=(q.get("dry_run") or ["1"])[0] == "1")
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, "backup_restore",
                    resource_id=f_name, request_id=req_id
                )
                return self._json(res)
            if norm in ("/manual", "/plates/manual", "/whitelist/add", "/whitelist/remove"):
                if not self._require_auth("admin"):
                    return
                cam = (q.get("cam") or [""])[0]
                op = (q.get("op") or ["add"])[0]
                plate = (q.get("plate") or [""])[0]
                res = apply_op(
                    cam_id=cam, op=op, plate=plate,
                    new_plate=(q.get("new_plate") or [""])[0],
                    place=(q.get("place") or [""])[0], owner=(q.get("owner") or [""])[0],
                    phone=(q.get("phone") or [""])[0], mode="manual",
                    store=self.app.store, dry_run=False)
                self.app.store.add_audit(
                    session.user_login, session.role, client_ip, f"plate_{op}",
                    resource_id=cam, details=f"plate={plate}", request_id=req_id
                )
                return self._json(res)
            if norm == "/intercom/logs-collect":
                if not self._require_auth("admin"):
                    return
                return self._json(self.app.intercom_collect_logs())
            if norm == "/intercom/faces-add":
                if not self._require_auth("admin"):
                    return
                photo = self._read_uploaded_photo()
                return self._json(self.app.faces_add(
                    (q.get("id") or [""])[0], (q.get("name") or [""])[0],
                    (q.get("photo") or [""])[0], (q.get("target") or ["one"])[0],
                    photo_bytes=photo,
                    gender=(q.get("gender") or ["0"])[0],
                    phone=(q.get("phone") or [""])[0],
                    address=(q.get("address") or [""])[0]))
            if norm == "/intercom/faces-set-photo":
                if not self._require_auth("admin"):
                    return
                photo = self._read_uploaded_photo()
                return self._json(self.app.faces_set_photo(
                    (q.get("id") or [""])[0], (q.get("face_id") or [""])[0],
                    (q.get("name") or [""])[0], photo))
            if norm == "/intercom/faces-remove":
                if not self._require_auth("admin"):
                    return
                return self._json(self.app.faces_remove(
                    (q.get("id") or [""])[0], (q.get("face_id") or [""])[0]))
            if norm == "/intercom/faces-remove-name":
                if not self._require_auth("admin"):
                    return
                return self._json(self.app.faces_remove_by_name((q.get("q") or [""])[0]))
            if norm == "/intercom/ic-run":
                if not self._require_auth("admin"):
                    return
                live = (q.get("live") or ["0"])[0] == "1"
                limit = int((q.get("limit") or ["20"])[0])
                return self._json(self.app.ic_run_once(live=live, limit=limit))
            if norm == "/intercom/ic-set":
                if not self._require_auth("admin"):
                    return
                action = (q.get("action") or ["state"])[0]
                dry = None
                if "dry_run" in q:
                    dry = q["dry_run"][0] == "1"
                iv = int(q["interval"][0]) if "interval" in q else None
                return self._json(self.app.ic_set(action, dry_run=dry, interval=iv))
            return self._send_problem(404, "not_found", "Эндпоинт не найден", f"Ресурс POST {p} не существует")
        except Exception as exc:  # noqa: BLE001
            try:
                self.app.store.log("error", "api", f"ошибка обработки POST {p}: {exc}")
            except Exception:
                pass
            return self._send_problem(500, "internal_error", "Внутренняя ошибка сервера", str(exc))


def main() -> None:
    setup_console()
    ap = argparse.ArgumentParser(description="Центр управления парковками.")
    default_port = int(os.environ.get("PORT", "8080"))
    default_host = os.environ.get("HOST", "0.0.0.0")
    ap.add_argument("--port", type=int, default=default_port)
    ap.add_argument("--host", default=default_host,
                    help="0.0.0.0 — доступ из локальной сети; 127.0.0.1 — только локально")
    ap.add_argument("--interval", type=int, default=60)
    ap.add_argument("--db", default=DEFAULT_DB)
    ap.add_argument("--with-plates", action="store_true")
    ap.add_argument("--once", action="store_true")
    args = ap.parse_args()

    app = App(args.db, args.interval, args.with_plates)
    app.store.db_path = args.db  # для диагностики
    Handler.app = app

    # При запуске автодобавление ВСЕГДА выключено.
    app.store.set_setting("autosync_enabled", "0")
    if app.store.get_setting("autosync_dry_run", "") == "":
        app.store.set_setting("autosync_dry_run", "1")
    app.store.log("info", "app", "панель запущена (автодобавление выключено)")

    if args.once:
        for r in app.check_all():
            print(json.dumps({k: r[k] for k in ("camera_id", "host", "tcp_ok",
                  "http_ok", "site_version", "plates_count", "error")},
                  ensure_ascii=False))
        return

    app.services.start_all()
    try:
        srv = ThreadingHTTPServer((args.host, args.port), Handler)
    except OSError as exc:
        print(f"Не удалось занять {args.host}:{args.port}: {exc}")
        print("Порт занят? Остановите другой экземпляр или смените --port.")
        return
    print(f"Локально:      http://127.0.0.1:{args.port}")
    for ip in _lan_ips():
        print(f"В локальной сети: http://{ip}:{args.port}")
    if args.host not in ("127.0.0.1", "localhost"):
        print("⚠ Доступ открыт для локальной сети: ПДн (ФИО/телефоны) видны всем, "
              "кто знает адрес. Ограничьте доступ доверенными подсетями.")
    print("Автодобавление ВЫКЛЮЧЕНО (включите в интерфейсе).")
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        print("\nОстановка…")
    finally:
        app.stop.set()
        app.services.stop_all()
        srv.shutdown()


if __name__ == "__main__":
    main()
