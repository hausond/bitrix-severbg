"""intercom_service.py — обёртка подсистемы домофонии (Beward DKS20211) для One Dashboard.

Все модули домофонии лежат в services/panel/intercom/. В 10.7b домофония перенесена как есть,
со своим доступом к Битрикс24 (B24_WEBHOOK_URL в .env панели). Перевод на bitrix-gateway — отдельный шаг.
"""

from __future__ import annotations

import datetime
import os
import sys
import time
from pathlib import Path
from typing import Any

from panel.store import Store

HERE = Path(__file__).resolve().parent
INTERCOM_DIR = HERE.parents[1] / "intercom"
if INTERCOM_DIR.is_dir() and str(INTERCOM_DIR) not in sys.path:
    sys.path.insert(0, str(INTERCOM_DIR))

try:
    import autoadd as ic_autoadd  # type: ignore[import-not-found]
    import client as ic_client  # type: ignore[import-not-found]
    import devices as ic_devices  # type: ignore[import-not-found]
    import faces as ic_faces  # type: ignore[import-not-found]
    import logs as ic_logs  # type: ignore[import-not-found]
    INTERCOM_OK = True
except Exception:
    ic_autoadd = ic_client = ic_devices = ic_faces = ic_logs = None  # type: ignore[assignment]
    INTERCOM_OK = False


class IntercomService:
    def __init__(self, store: Store, logs_dir: Path | None = None, enabled: bool = False) -> None:
        self.store = store
        self.logs_dir = logs_dir or (HERE.parents[1] / "intercom-logs")
        self.enabled = enabled
        self._ic_engine: Any = None

    def is_available(self) -> bool:
        return INTERCOM_OK

    def is_enabled(self) -> bool:
        return self.enabled and INTERCOM_OK

    def devices(self) -> list[dict[str, Any]]:
        if not INTERCOM_OK or ic_devices is None:
            return []
        return list(ic_devices.all_devices())

    def check(self, dev_id: str | None = None) -> list[dict[str, Any]]:
        if not INTERCOM_OK or ic_devices is None:
            return []
        devs = ic_devices.all_devices()
        if dev_id:
            devs = [d for d in devs if d.get("id") == dev_id]
        if self.enabled:
            return [dict(ic_client.check_device(d)) for d in devs]
        # INTERCOM_ENABLED=false: проверка связи только по TCP без входа
        res = []
        for d in devs:
            host = d.get("host", "")
            ok, ms = ic_client.tcp_ok(host) if ic_client else (False, None)
            res.append({
                "id": d["id"],
                "site": d.get("site", ""),
                "entrance": d.get("entrance", ""),
                "host": host,
                "online": bool(ok),
                "tcp_ms": ms,
                "model": "",
                "software": "",
                "web": "",
                "device_id": "",
                "mac": "",
                "hostname": "",
                "uptime": "",
                "error": "проверка выключена в теневом стеке" if ok else "нет связи",
            })
        return res

    def logs(self, dev_id: str, limit: int = 500) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль домофонии недоступен", "rows": []}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "rows": []}
        if not self.enabled:
            return {"device": dev, "rows": [], "error": "чтение логов с панели выключено в теневом стеке"}
        try:
            rows = ic_logs.read_device_log(dev)
        except Exception as exc:
            return {"error": str(exc), "rows": []}
        self.store.log("info", "intercom", f"лог домофона {dev_id}: {len(rows)} записей")
        return {"device": dev, "rows": rows[-limit:]}

    def logs_txt(self, dev_id: str) -> tuple[str, str]:
        if not INTERCOM_OK or ic_devices is None:
            return "error.txt", "модуль домофонии недоступен"
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return "error.txt", "панель не найдена"
        if not self.enabled:
            return f"log-{dev_id}.txt", "чтение логов с панели выключено в теневом стеке"
        rows = ic_logs.read_device_log(dev)
        fname = f"log-{dev_id}-{time.strftime('%Y%m%d-%H%M%S')}.txt"
        return fname, str(ic_logs.rows_to_txt(dev, rows))

    def collect_logs(self) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        out_dir = str(self.logs_dir)
        os.makedirs(out_dir, exist_ok=True)
        ts = time.strftime("%Y%m%d-%H%M%S")
        saved = 0
        for dev in ic_devices.all_devices():
            try:
                rows = ic_logs.read_device_log(dev)
            except Exception:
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

    def log_files(self) -> list[dict[str, Any]]:
        out_dir = str(self.logs_dir)
        if not os.path.isdir(out_dir):
            return []
        items = []
        for f in sorted(os.listdir(out_dir), reverse=True):
            if f.endswith(".txt"):
                p = os.path.join(out_dir, f)
                items.append({"file": f, "size": os.path.getsize(p), "mtime": os.path.getmtime(p)})
        return items[:300]

    def faces_list(self, dev_id: str) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль недоступен", "faces": []}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"error": "панель не найдена", "faces": []}
        if not self.enabled:
            return {"device": dev, "faces": [], "error": "просмотр лиц выключен в теневом стеке"}
        user, pwd = ic_devices.creds(dev)
        faces = ic_faces.list_faces(dev["host"], user, pwd)
        self.store.log("info", "intercom", f"список лиц @ {dev_id}: {len(faces)}")
        return {"device": dev, "faces": faces}

    def faces_search(self, query: str) -> dict[str, Any]:
        if not INTERCOM_OK or ic_devices is None:
            return {"error": "модуль недоступен", "results": []}
        if not self.enabled:
            return {"query": query, "count": 0, "results": [], "error": "поиск лиц выключен в теневом стеке"}
        q = (query or "").strip().lower()
        if not q:
            return {"query": "", "results": []}
        results = []
        for dev in ic_devices.all_devices():
            user, pwd = ic_devices.creds(dev)
            faces = ic_faces.list_faces(dev["host"], user, pwd)
            for f in faces:
                name = (f.get("name") or "").lower()
                ph = (f.get("phone") or "").lower()
                addr = (f.get("address") or "").lower()
                if q in name or q in ph or q in addr:
                    item = dict(f)
                    item["device_id"] = dev["id"]
                    item["site"] = dev["site"]
                    item["entrance"] = dev["entrance"]
                    results.append(item)
        return {"query": query, "count": len(results), "results": results}

    def face_photo(self, dev_id: str, face_id: str) -> tuple[int, bytes, str]:
        if not self.is_enabled():
            return 404, b"", "application/json"
        dev = ic_devices.by_id(dev_id)
        if not dev or not face_id:
            return 404, b"", "application/json"
        user, pwd = ic_devices.creds(dev)
        data = ic_faces.get_face_photo(dev["host"], user, pwd, face_id)
        if not data:
            return 404, b"", "application/json"
        return 200, data, "image/jpeg"

    def faces_add(
        self,
        dev_id: str,
        name: str,
        photo_path: str = "",
        target: str = "one",
        photo_bytes: bytes = b"",
        **kw: Any,
    ) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        devs = [ic_devices.by_id(dev_id)] if target == "one" else ic_devices.all_devices()
        results = []
        for d in devs:
            if not d:
                continue
            user, pwd = ic_devices.creds(d)
            r = ic_faces.add_face(d["host"], user, pwd, name, photo_path, photo_bytes=photo_bytes, **kw)
            r["site"] = d.get("site")
            r["entrance"] = d.get("entrance")
            results.append(r)
        ok = sum(1 for r in results if r.get("ok"))
        self.store.log("info", "intercom", f"добавление лица «{name}»: успешно {ok}/{len(results)}")
        return {"ok": ok > 0, "done": ok, "total": len(results), "results": results}

    def faces_set_photo(self, dev_id: str, face_id: str, name: str, photo_bytes: bytes, **kw: Any) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.edit_face(dev["host"], user, pwd, face_id, name, photo_bytes=photo_bytes, **kw)
        self.store.log("info", "intercom", f"смена фото лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return dict(r)

    def faces_remove(self, dev_id: str, face_id: str) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_faces.remove_face(dev["host"], user, pwd, face_id)
        self.store.log("info", "intercom", f"удаление лица id={face_id} @ {dev_id}: {r.get('ok')}")
        return dict(r)

    def faces_remove_by_name(self, query: str) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        q = (query or "").strip().lower()
        if not q or len(q) < 3:
            return {"ok": False, "error": "запрос слишком короткий (минимум 3 символа)"}
        removed = 0
        details = []
        for dev in ic_devices.all_devices():
            user, pwd = ic_devices.creds(dev)
            faces = ic_faces.list_faces(dev["host"], user, pwd)
            for f in faces:
                name = (f.get("name") or "").lower()
                if q in name:
                    fid = str(f.get("id") or "")
                    if fid:
                        r = ic_faces.remove_face(dev["host"], user, pwd, fid)
                        if r.get("ok"):
                            removed += 1
                            details.append({"dev": dev["id"], "name": f.get("name"), "id": fid})
        self.store.log("info", "intercom", f"удаление лиц по имени '{query}': удалено {removed}")
        return {"ok": True, "removed": removed, "details": details}

    def faces_report(self, dev_id: str, with_photos: bool = True) -> str:
        if not INTERCOM_OK or ic_devices is None:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        dev = ic_devices.by_id(dev_id)
        if not dev:
            return "<html><body><h2>Панель не найдена</h2></body></html>"
        if not self.enabled:
            return "<html><body><h2>Просмотр отчёта по лицам выключен в теневом стеке</h2></body></html>"
        user, pwd = ic_devices.creds(dev)
        rows = ic_faces.list_faces(dev["host"], user, pwd)

        def esc(s: str) -> str:
            return str(s or "").replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")

        ts = datetime.datetime.now().strftime("%d.%m.%Y %H:%M")
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            f"<title>Лица: {esc(dev['site'])} — {esc(dev['entrance'])}</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}",
            "h1{font-size:20px} table{border-collapse:collapse;width:100%}",
            "th,td{border:1px solid #ccc;padding:6px 8px;font-size:13px;text-align:left;vertical-align:middle}",
            "th{background:#f2f4f7} img{width:64px;height:64px;object-fit:cover;border-radius:4px}",
            ".mut{color:#666}@media print{img{width:52px;height:52px}}</style></head><body>",
            "<h1>Список лиц домофона</h1>",
            f"<p><b>Объект:</b> {esc(dev['site'])}<br><b>Подъезд:</b> {esc(dev['entrance'])}"
            f"<br><b>IP:</b> {esc(dev['host'])}<br><b>Всего лиц:</b> {len(rows)}"
            f"<br><span class='mut'>Отчёт сформирован: {ts}</span></p>",
            "<table><thead><tr><th style='width:76px'>Фото</th><th style='width:60px'>ID</th>"
            "<th>ФИО</th><th>Телефон</th><th>Адрес</th><th>Регистрация</th></tr></thead><tbody>",
        ]
        for f in rows:
            img_tag = "<span class='mut'>—</span>"
            if with_photos and f.get("id"):
                img_tag = f"<img src='/api/v1/intercom/face-photo?id={dev_id}&face_id={f['id']}' alt='photo'>"
            parts.append(
                f"<tr><td>{img_tag}</td><td>{esc(f.get('id',''))}</td>"
                f"<td>{esc(f.get('name',''))}</td><td>{esc(f.get('phone',''))}</td>"
                f"<td>{esc(f.get('address',''))}</td><td>{esc(f.get('reg_time',''))}</td></tr>"
            )
        parts.append("</tbody></table></body></html>")
        return "".join(parts)

    def faces_report_index(self) -> str:
        if not INTERCOM_OK or ic_devices is None:
            return "<html><body><h2>Модуль домофонии недоступен</h2></body></html>"
        devs = ic_devices.all_devices()
        parts = [
            "<!DOCTYPE html><html lang='ru'><head><meta charset='utf-8'>",
            "<title>Отчёты по лицам домофонов</title>",
            "<style>body{font-family:Segoe UI,Arial,sans-serif;margin:24px;color:#111}ul{line-height:1.8}</style></head><body>",
            "<h1>Отчёты по лицам домофонов</h1><ul>",
        ]
        for d in devs:
            parts.append(
                f"<li><a href='/api/v1/intercom/faces-report?id={d['id']}'>{d['site']} — {d['entrance']}</a> "
                f"(<a href='/api/v1/intercom/faces-report?id={d['id']}&download=1'>скачать HTML</a>)</li>"
            )
        parts.append("</ul></body></html>")
        return "".join(parts)

    def ic_engine(self) -> Any:
        if not self.is_enabled():
            return None
        if self._ic_engine is None:
            try:
                dry = self.store.get_setting("ic_autoadd_dry_run", "1") == "1"
                iv = int(self.store.get_setting("ic_autoadd_interval", "300"))
                self._ic_engine = ic_autoadd.IntercomAutoAdd(self.store, dry_run=dry, interval=iv)
            except Exception as exc:
                self.store.log("error", "intercom", f"движок лиц не запущен: {exc}")
                return None
        return self._ic_engine

    def ic_state(self) -> dict[str, Any]:
        if not INTERCOM_OK:
            return {
                "running": False,
                "dry_run": True,
                "interval": 300,
                "halt": None,
                "counts": {},
                "disabled": True,
            }
        counts = self.store.count_ic_deals() if hasattr(self.store, "count_ic_deals") else {}
        if not self.enabled:
            return {
                "running": False,
                "dry_run": True,
                "interval": 300,
                "halt": None,
                "counts": counts,
                "disabled": True,
            }
        eng = self._ic_engine
        running = bool(eng and eng.is_running())
        return {
            "running": running,
            "dry_run": self.store.get_setting("ic_autoadd_dry_run", "1") == "1",
            "interval": int(self.store.get_setting("ic_autoadd_interval", "300")),
            "halt": self.store.halt_info(),
            "counts": counts,
            "disabled": False,
        }

    def ic_deals(self, limit: int = 300) -> list[dict[str, Any]]:
        if not INTERCOM_OK:
            return []
        return self.store.list_ic_deals(limit)

    def ic_run_once(self, live: bool = False, limit: int = 20) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
        eng = self.ic_engine()
        if not eng:
            return {"ok": False, "error": "движок недоступен"}
        eng.dry_run = not live
        self.store.set_setting("ic_autoadd_dry_run", "0" if live else "1")
        res = eng.run_once(limit=limit)
        res["ok"] = True
        return dict(res)

    def ic_set(self, action: str, dry_run: bool | None = None, interval: int | None = None) -> dict[str, Any]:
        if not self.is_enabled():
            return {"ok": False, "error": "действие заблокировано: домофония выключена в теневом стеке"}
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
