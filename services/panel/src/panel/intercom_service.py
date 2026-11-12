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
    import mifare as ic_mifare  # type: ignore[import-not-found]
    import srvcodes as ic_srvcodes  # type: ignore[import-not-found]
    INTERCOM_OK = True
except Exception:
    ic_autoadd = ic_client = ic_devices = ic_faces = ic_logs = ic_srvcodes = ic_mifare = None  # type: ignore[assignment]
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

    # ---------- метки Mifare панелей (Настройки → Метки Mifare → Основные) ----------
    def mifare_collect(self, dev_id: str = "") -> dict[str, Any]:
        """Читает метки с панелей (одной или всех). UID/Cipher в лог не пишем."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        if not self.enabled:
            return {"ok": False, "error": "чтение меток выключено в теневом стеке", "items": []}
        if dev_id:
            dev = ic_devices.by_id(dev_id)
            items = [ic_mifare.read_one(dev_id)] if dev else []
        else:
            items = ic_mifare.read_for_devices()
        total_cards = sum(int(it.get("count") or 0) for it in items)
        self.store.log("info", "intercom", f"сбор меток Mifare: панелей {len(items)}, меток {total_cards}")
        return {"ok": True, "total": len(items), "cards": total_cards, "items": items}

    def mifare_save(self, items: list[dict[str, Any]], updated_by: str = "") -> dict[str, Any]:
        """Сохраняет прочитанные метки в БД панели (без записи в устройства)."""
        if not INTERCOM_OK or ic_mifare is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        saved = 0
        for it in items or []:
            panel_id = str(it.get("panel_id") or it.get("id") or "")
            cards = it.get("cards") or []
            if not panel_id:
                continue
            self.store.upsert_mifare_cards(
                panel_id=panel_id, site=str(it.get("site") or ""),
                entrance=str(it.get("entrance") or ""), host=str(it.get("host") or ""),
                cards=cards, source=str(it.get("source") or "panel"), updated_by=updated_by,
            )
            saved += 1
        self.store.log("info", "intercom", f"метки Mifare сохранены в БД: {saved} панелей")
        return {"ok": True, "saved": saved}

    def mifare_list(self) -> list[dict[str, Any]]:
        return self.store.list_mifare_cards()

    def mifare_export_csv(self, panel_id: str) -> dict[str, Any]:
        """Экспорт CSV меток из панели (чтение)."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "экспорт меток выключен в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_mifare.export_csv(dev["host"], user, pwd)
        self.store.log("info", "intercom", f"экспорт меток @ {panel_id}: {r.get('ok')}")
        return r

    def mifare_import_csv(self, panel_id: str, csv_bytes: bytes, filename: str = "dks_mifare.csv") -> dict[str, Any]:
        """Импорт CSV меток в панель (запись). Только по явному действию."""
        if not INTERCOM_OK or ic_mifare is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_mifare.import_csv(dev["host"], user, pwd, csv_bytes, filename)
        self.store.log("info", "intercom", f"импорт меток @ {panel_id}: {r.get('ok')}")
        return r

    # ---------- сервисные коды панелей (Настройки → Домофон → Сервисные коды) ----------
    def service_codes_collect(self, dev_id: str = "") -> dict[str, Any]:
        """Читает сервисные коды с панелей (одной или всех). Секреты в лог не пишем."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        if not self.enabled:
            return {"ok": False, "error": "чтение сервисных кодов выключено в теневом стеке", "items": []}
        if dev_id:
            dev = ic_devices.by_id(dev_id)
            items = [ic_srvcodes.read_one(dev_id)] if dev else []
        else:
            items = ic_srvcodes.read_for_devices()
        ok_count = sum(1 for it in items if it.get("ok"))
        self.store.log("info", "intercom", f"сбор сервисных кодов: {ok_count}/{len(items)} панелей")
        return {"ok": True, "total": len(items), "collected": ok_count, "items": items}

    def service_codes_save(self, items: list[dict[str, Any]], updated_by: str = "") -> dict[str, Any]:
        """Сохраняет прочитанные коды в БД панели (без записи в сами устройства)."""
        if not INTERCOM_OK or ic_srvcodes is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        saved = 0
        for it in items or []:
            panel_id = str(it.get("panel_id") or it.get("id") or "")
            codes = it.get("codes") or {}
            if not panel_id or not codes:
                continue
            self.store.upsert_service_codes(
                panel_id=panel_id, site=str(it.get("site") or ""),
                entrance=str(it.get("entrance") or ""), host=str(it.get("host") or ""),
                codes=codes, source=str(it.get("source") or "panel"), updated_by=updated_by,
            )
            saved += 1
        self.store.log("info", "intercom", f"сервисные коды сохранены в БД: {saved} панелей")
        return {"ok": True, "saved": saved}

    def service_codes_list(self) -> list[dict[str, Any]]:
        return self.store.list_service_codes()

    def service_codes_generate(self, dev_id: str = "", updated_by: str = "") -> dict[str, Any]:
        """Генерирует новые Code/Password для 7 операций и сохраняет в БД.

        dev_id задан — одна панель; пусто — все панели из справочника.
        В саму панель НЕ пишет (запись — service_codes_write / service_codes_write_many).
        """
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен", "items": []}
        devs = ic_devices.all_devices()
        if dev_id:
            devs = [d for d in devs if d.get("id") == dev_id]
        if not devs:
            return {"ok": False, "error": "панель не найдена", "items": []}
        items = []
        for dev in devs:
            cur = self.store.get_service_codes(dev["id"])
            codes = ic_srvcodes.generate_codes((cur or {}).get("codes"))
            self.store.upsert_service_codes(
                panel_id=dev["id"], site=str(dev.get("site") or ""),
                entrance=str(dev.get("entrance") or ""), host=str(dev.get("host") or ""),
                codes=codes, source="manual", updated_by=updated_by,
            )
            items.append({"panel_id": dev["id"], "site": dev.get("site"),
                          "entrance": dev.get("entrance"), "host": dev.get("host"), "codes": codes})
        self.store.log("info", "intercom",
                       f"генерация сервисных кодов: {len(items)} панелей ({'одна' if dev_id else 'все'})")
        return {"ok": True, "total": len(items), "items": items}

    def service_codes_write_many(self, panel_ids: list[str] | None = None,
                                 updated_by: str = "") -> dict[str, Any]:
        """Пишет сохранённые в БД коды в панели (по списку id или во все, где есть запись)."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        rows = self.store.list_service_codes()
        if panel_ids:
            want = set(panel_ids)
            rows = [r for r in rows if r.get("panel_id") in want]
        ok = 0
        details = []
        for r in rows:
            res = self.service_codes_write(r["panel_id"], r.get("codes") or {})
            if res.get("ok"):
                ok += 1
            details.append({"panel_id": r.get("panel_id"), "site": r.get("site"),
                            "ok": res.get("ok"), "error": res.get("error", "")})
        self.store.log("info", "intercom", f"запись сервисных кодов в панели: {ok}/{len(rows)}")
        return {"ok": True, "written": ok, "total": len(rows), "details": details}

    def service_codes_write(self, panel_id: str, codes: dict[str, Any]) -> dict[str, Any]:
        """Пишет коды напрямую в панель (action=set). Только по явному действию."""
        if not INTERCOM_OK or ic_srvcodes is None or ic_devices is None:
            return {"ok": False, "error": "модуль домофонии недоступен"}
        if not self.enabled:
            return {"ok": False, "error": "запись заблокирована: домофония выключена в теневом стеке"}
        dev = ic_devices.by_id(panel_id)
        if not dev:
            return {"ok": False, "error": "панель не найдена"}
        user, pwd = ic_devices.creds(dev)
        r = ic_srvcodes.write_service_codes(dev["host"], user, pwd, codes)
        # успешная запись — обновим и сохранённую копию в БД
        if r.get("ok"):
            self.store.upsert_service_codes(
                panel_id=panel_id, site=str(dev.get("site") or ""),
                entrance=str(dev.get("entrance") or ""), host=str(dev.get("host") or ""),
                codes=codes, source="manual", updated_by="",
            )
        self.store.log("info", "intercom", f"запись сервисных кодов @ {panel_id}: {r.get('ok')}")
        return r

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
