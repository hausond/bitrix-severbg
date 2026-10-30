#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
parking_backup.py — автобекап баз паркинга (списков номеров всех камер).

(Имя parking_backup выбрано, чтобы не конфликтовать с scripts/backup.py.)

Что делает:
  * снимает ПОЛНЫЙ список номеров с каждой камеры (AddedPlates/GetId + GetById);
  * сохраняет в файл: `<папка>/parking-backup-YYYYMMDD-HHMMSS.json` (+ SHA-256);
  * по умолчанию — папка проекта (services/parking/backups-after);
  * ежедневный запуск ночью (настраиваемое время) — планировщик внутри панели;
  * читает папку бекапов и умеет восстановить список номеров на камеру;
  * хранит не более N бекапов (лишние — самые старые — удаляются);
  * дополнительно готовит CSV-файлы для ПРЯМОЙ загрузки в камеру (через её
    веб-интерфейс, в обход панели).

Восстановление (restore) добавляет отсутствующие номера из бекапа на камеру
(не удаляет лишние — безопасный режим; удаление — отдельным флагом).

Только stdlib.
"""

from __future__ import annotations

import csv
import datetime as dt
import glob
import hashlib
import json
import os
import shutil
import sys
import threading
import time
from typing import Any

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, "..", "scripts"))

from cameras import CAMERAS, camera_creds, api_plates, api_plates_details  # noqa: E402

# Папка бекапа по умолчанию — из окружения или внутри проекта.
DEFAULT_BACKUP_DIR = os.environ.get("BACKUP_DIR") or os.path.abspath(os.path.join(HERE, "..", "backups-after"))
# Папка файлов для прямой загрузки в камеру (в обход панели).
DEFAULT_TEMPLATES_DIR = (
    os.environ.get("IMPORT_DIR")
    or os.environ.get("TEMPLATES_DIR")
    or os.path.abspath(os.path.join(HERE, "..", "import-for-camera"))
)

SETTING_DIR = "backup_dir"
SETTING_TIME = "backup_time"       # "HH:MM"
SETTING_ENABLED = "backup_enabled"  # "0"/"1"
SETTING_LAST = "backup_last"       # ISO-время последнего бекапа
SETTING_KEEP = "backup_keep"       # сколько бекапов хранить (0 = без лимита)
SETTING_TEMPLATES = "backup_templates_dir"  # папка CSV для прямой загрузки

# Колонки CSV для импорта номеров в камеру (совпадают с колонками её выгрузки).
IMPORT_COLUMNS = ["Id", "GrpId", "PlateColor", "Sex", "CarBrand", "CarType",
                  "Owner", "IdCode", "Job", "Phone", "Domicile", "Remark"]


def cam_by_id(cam_id: str) -> dict | None:
    for c in CAMERAS:
        if c["id"] == cam_id:
            return c
    return None


def ensure_dir(path: str) -> str:
    os.makedirs(path, exist_ok=True)
    return path


def make_backup(store: Any, out_dir: str | None = None) -> dict:
    """Снимает списки номеров со ВСЕХ камер и сохраняет один JSON-файл."""
    out_dir = ensure_dir(out_dir or (store.get_setting(SETTING_DIR, "") or DEFAULT_BACKUP_DIR))
    now = dt.datetime.now()
    result: dict[str, Any] = {
        "meta": {"created": now.isoformat(), "cameras": len(CAMERAS)},
        "cameras": [],
    }

    for cam in CAMERAS:
        user, pwd, session = camera_creds(cam)
        group = cam.get("group", 1)
        entry: dict[str, Any] = {
            "camera_id": cam["id"], "name": cam["name"], "host": cam["host"],
            "group": group, "ok": False, "error": "", "plates": [], "details": [],
        }
        try:
            ids, err = api_plates(
                cam["host"],
                cam.get("port", 80),
                group,
                user,
                pwd,
                session_path=session,
                camera_id=cam["id"],
            )
            if err:
                entry["error"] = err
            else:
                details, err2 = api_plates_details(
                    cam["host"],
                    cam.get("port", 80),
                    group,
                    ids or [],
                    user,
                    pwd,
                    session_path=session,
                    camera_id=cam["id"],
                )
                if err2:
                    entry["error"] = err2
                else:
                    entry["ok"] = True
                    entry["plates"] = ids or []
                    entry["details"] = details or []
        except Exception as exc:  # noqa: BLE001
            entry["error"] = str(exc)
        result["cameras"].append(entry)

    total_plates = sum(len(c.get("plates", [])) for c in result["cameras"])
    result["meta"]["plates_total"] = total_plates

    ts = now.strftime("%Y%m%d-%H%M%S")

    # Файлы для ПРЯМОЙ загрузки в камеру (в обход панели) — ДО записи JSON,
    # чтобы в самом бекапе сохранились ссылки на эти файлы.
    imp_dir = templates_dir(store)
    import_files: list[dict] = []
    for cam, entry in zip(CAMERAS, result["cameras"]):
        if not entry.get("ok"):
            continue
        plates = entry.get("plates") or []
        details = entry.get("details") or []
        if plates or details:
            path, n = write_import_csv(cam, plates, details, imp_dir, ts)
            entry["import_file"] = os.path.basename(path)
            entry["import_rows"] = n
            import_files.append({"file": os.path.basename(path), "rows": n})

    base = os.path.join(out_dir, f"parking-backup-{ts}")
    json_path = base + ".json"
    payload = json.dumps(result, ensure_ascii=False, indent=2)
    with open(json_path, "w", encoding="utf-8") as fh:
        fh.write(payload)
    digest = hashlib.sha256(payload.encode("utf-8")).hexdigest()
    with open(base + ".sha256", "w", encoding="utf-8") as fh:
        fh.write(f"{digest}  {os.path.basename(json_path)}\n")

    # Ограничение количества: удаляем самые старые бекапы сверх лимита,
    # а также самые старые файлы прямой загрузки (по каждой камере).
    keep = keep_limit(store)
    removed = prune_backups(out_dir, keep)
    prune_import_files(imp_dir, keep)

    store.set_setting(SETTING_LAST, now.isoformat())
    store.log("info", "backup",
              f"бекап создан: {os.path.basename(json_path)} "
              f"({len([c for c in result['cameras'] if c['ok']])}/{len(CAMERAS)} камер, номеров {total_plates})"
              + (f"; удалено старых: {len(removed)}" if removed else ""))
    return {"ok": True, "file": json_path, "sha256": digest,
            "cameras_ok": len([c for c in result["cameras"] if c["ok"]]),
            "plates_total": total_plates, "dir": out_dir,
            "import_dir": imp_dir, "import_files": import_files,
            "keep": keep, "removed_old": removed}


def keep_limit(store: Any) -> int:
    """Сколько последних бекапов хранить (0 = без лимита)."""
    try:
        return max(0, int(store.get_setting(SETTING_KEEP, "10") or "10"))
    except (TypeError, ValueError):
        return 10


def prune_backups(out_dir: str, keep: int) -> list[str]:
    """Удаляет самые СТАРЫЕ бекапы, оставляя `keep` последних (JSON+SHA+CSV).

    Возвращает список удалённых базовых имён (без расширений).
    """
    if keep <= 0:
        return []
    files = sorted(glob.glob(os.path.join(out_dir, "parking-backup-*")))
    # Группируем по базовому имени (без расширения): pact.json/.sha256/.csv.
    groups: dict[str, list[str]] = {}
    for f in files:
        base = os.path.splitext(f)[0]
        groups.setdefault(os.path.basename(base), []).append(f)
    names = sorted(groups.keys(), reverse=True)  # новые сначала
    removed: list[str] = []
    for name in names[keep:]:
        for f in groups[name]:
            try:
                os.remove(f)
            except OSError:
                pass
        removed.append(name)
    return removed


def templates_dir(store: Any) -> str:
    """Папка CSV-файлов для прямой загрузки в камеру."""
    return store.get_setting(SETTING_TEMPLATES, "") or DEFAULT_TEMPLATES_DIR


def write_import_csv(cam: dict, plates: list[str], details: list[dict],
                     out_dir: str, stamp: str) -> tuple[str, int]:
    """Пишет CSV для прямой загрузки списка номеров в камеру.

    Формат совпадает с колонками выгрузки камеры (Id..Remark) — файл можно
    загрузить в веб-интерфейсе камеры, минуя нашу панель.

    Итерируем по ПОЛНОМУ списку номеров (plates): деталей может прийти меньше,
    чем номеров, и тогда недостающие строки заполняются одним Id. Так CSV
    гарантированно содержит все номера камеры.

    Возвращает (путь, число строк).
    """
    ensure_dir(out_dir)
    safe = cam["id"].replace("/", "-").replace("\\", "-")
    path = os.path.join(out_dir, f"import-{safe}-{stamp}.csv")
    by_id = {str(d.get("Id", "")).strip(): d for d in details}
    written = 0
    # Кодировка utf-8-sig: Excel и большинство импортёров корректно видят кириллицу.
    with open(path, "w", encoding="utf-8-sig", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=IMPORT_COLUMNS, extrasaction="ignore")
        w.writeheader()
        seen: set[str] = set()
        for p in plates:
            p_ = str(p).strip()
            if not p_ or p_ in seen:
                continue
            seen.add(p_)
            src = by_id.get(p_, {})
            w.writerow({k: src.get(k, "") for k in IMPORT_COLUMNS})
            written += 1
        # Номера, у которых есть детали, но которых нет в списке id (редко).
        for pid, d in by_id.items():
            if pid and pid not in seen:
                w.writerow({k: d.get(k, "") for k in IMPORT_COLUMNS})
                written += 1
    return path, written


def _plates_csv(cam: dict, plates: list[str], out_dir: str, stamp: str) -> str:
    """Простой CSV (только номера) — на случай ручного ввода списком."""
    ensure_dir(out_dir)
    safe = cam["id"].replace("/", "-").replace("\\", "-")
    path = os.path.join(out_dir, f"numbers-{safe}-{stamp}.csv")
    with open(path, "w", encoding="utf-8-sig", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["Id"])
        for p in plates:
            w.writerow([p])
    return path


def prune_import_files(out_dir: str, keep: int) -> list[str]:
    """Оставляет `keep` новейших файлов прямой загрузки НА КАЖДУЮ камеру.

    Файлы называются `import-<camera-id>-<stamp>.csv`; хвост после последнего
    дефиса перед штампом — это id камеры. Группируем по имени без штампа.
    """
    if keep <= 0:
        return []
    files = sorted(glob.glob(os.path.join(out_dir, "*.csv")))
    groups: dict[str, list[str]] = {}
    for f in files:
        name = os.path.splitext(os.path.basename(f))[0]
        # отрезаем штамп YYYYMMDD-HHMMSS (последние 15 символов)
        key = name[:-16] if len(name) > 16 and name[-16] == "-" else name
        groups.setdefault(key, []).append(f)
    removed: list[str] = []
    for key, paths in groups.items():
        paths.sort(reverse=True)
        for f in paths[keep:]:
            try:
                os.remove(f)
                removed.append(os.path.basename(f))
            except OSError:
                pass
    return removed


def list_import_files(store: Any) -> list[dict]:
    """Читает папку файлов для прямой загрузки: CSV + дата + размер."""
    out_dir = templates_dir(store)
    if not os.path.isdir(out_dir):
        return []
    items = []
    for path in sorted(glob.glob(os.path.join(out_dir, "*.csv")), reverse=True):
        try:
            items.append({
                "file": os.path.basename(path),
                "path": path,
                "size": os.path.getsize(path),
                "modified": dt.datetime.fromtimestamp(os.path.getmtime(path)).isoformat(),
            })
        except OSError:
            continue
    return items


def list_backups(out_dir: str | None = None) -> list[dict]:
    """Читает папку бекапов: файлы parking-backup-*.json с метаданными."""
    out_dir = out_dir or DEFAULT_BACKUP_DIR
    if not os.path.isdir(out_dir):
        return []
    items = []
    for path in sorted(glob.glob(os.path.join(out_dir, "parking-backup-*.json")), reverse=True):
        try:
            with open(path, encoding="utf-8") as fh:
                data = json.load(fh)
            meta = data.get("meta", {})
            cams = data.get("cameras", [])
            items.append({
                "file": os.path.basename(path),
                "path": path,
                "created": meta.get("created", ""),
                "cameras": len(cams),
                "cameras_ok": len([c for c in cams if c.get("ok")]),
                "plates_total": meta.get("plates_total", 0),
                "size": os.path.getsize(path),
            })
        except Exception:  # noqa: BLE001
            items.append({"file": os.path.basename(path), "path": path,
                          "error": "нечитаемый файл"})
    return items


def read_backup(path: str) -> dict:
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


def restore_backup(store: Any, path: str, camera_id: str | None = None,
                   remove_extra: bool = False, dry_run: bool = True) -> dict:
    """Восстанавливает номера из бекапа.

    По умолчанию — только добавляет ОТСУТСТВУЮЩИЕ номера (безопасно).
    remove_extra=True — дополнительно удаляет номера, которых нет в бекапе.
    dry_run=True — только показывает, что сделал бы.
    """
    data = read_backup(path)
    summary: dict[str, Any] = {"dry_run": dry_run, "cameras": [], "added": 0,
                               "removed": 0, "skipped": 0, "errors": 0}

    from actions import apply_op  # локальный импорт, чтобы избежать цикла  # noqa: E402

    for c in data.get("cameras", []):
        cid = c.get("camera_id")
        if camera_id and cid != camera_id:
            continue
        cam = cam_by_id(cid)
        if not cam or not c.get("ok"):
            summary["cameras"].append({"camera_id": cid, "skipped": True,
                                       "reason": c.get("error") or "нет камеры"})
            continue

        user, pwd, session = camera_creds(cam)
        group = cam.get("group", 1)
        cur, err = api_plates(
            cam["host"],
            cam.get("port", 80),
            group,
            user,
            pwd,
            session_path=session,
            camera_id=cam["id"],
        )
        if err:
            summary["cameras"].append({"camera_id": cid, "error": err})
            summary["errors"] += 1
            continue

        cur_set = {p.strip() for p in (cur or [])}
        want = c.get("plates", [])
        want_set = {p.strip() for p in want}
        details = {d.get("Id", "").strip(): d for d in c.get("details", [])}

        added = removed = skipped = 0
        # добавить отсутствующие
        for p in want:
            p_ = p.strip()
            if not p_ or p_ in cur_set:
                skipped += 1
                continue
            d = details.get(p_, {})
            if dry_run:
                added += 1
                continue
            res = apply_op(cid, "add", p_, place="", owner=d.get("Owner", ""),
                           phone=d.get("Phone", ""), mode="manual", store=store)
            if res["ok"]:
                added += 1
            else:
                summary["errors"] += 1

        # удалить лишние (опционально)
        if remove_extra:
            for p_ in cur_set - want_set:
                if not p_:
                    continue
                if dry_run:
                    removed += 1
                    continue
                res = apply_op(cid, "remove", p_, mode="manual", store=store)
                if res["ok"]:
                    removed += 1
                else:
                    summary["errors"] += 1

        summary["added"] += added
        summary["removed"] += removed
        summary["skipped"] += skipped
        summary["cameras"].append({"camera_id": cid, "added": added,
                                   "removed": removed, "skipped": skipped})

    store.log("info", "backup",
              f"восстановление из {os.path.basename(path)}"
              f"{' [теневой]' if dry_run else ''}: +{summary['added']} -{summary['removed']} "
              f"ошибок {summary['errors']}")
    return summary


class Scheduler:
    """Ежедневный запуск бекапа в заданное время (HH:MM) внутри процесса панели."""

    def __init__(self, store: Any) -> None:
        self.store = store
        self.stop = threading.Event()
        self.thread: threading.Thread | None = None
        self.last_run_date: str | None = None

    def enabled(self) -> bool:
        return self.store.get_setting(SETTING_ENABLED, "0") == "1"

    def target_time(self) -> str:
        return self.store.get_setting(SETTING_TIME, "03:00")

    def loop(self) -> None:
        while not self.stop.is_set():
            try:
                if self.enabled():
                    now = dt.datetime.now()
                    hhmm = now.strftime("%H:%M")
                    today = now.strftime("%Y-%m-%d")
                    if hhmm == self.target_time() and self.last_run_date != today:
                        self.last_run_date = today
                        make_backup(self.store)
            except Exception as exc:  # noqa: BLE001
                self.store.log("error", "backup", f"ошибка планировщика: {exc}")
            self.stop.wait(30)  # проверка раз в 30 с

    def start(self) -> None:
        if self.thread and self.thread.is_alive():
            return
        self.stop.clear()
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.thread.start()

    def stop(self) -> None:
        self.stop.set()

    def state(self) -> dict:
        return {"enabled": self.enabled(), "time": self.target_time(),
                "dir": self.dir(), "last": self.store.get_setting(SETTING_LAST, ""),
                "keep": keep_limit(self.store),
                "templates_dir": templates_dir(self.store)}

    def dir(self) -> str:
        return self.store.get_setting(SETTING_DIR, "") or DEFAULT_BACKUP_DIR


def main() -> None:
    import argparse
    for s in (sys.stdout, sys.stderr):
        try:
            s.reconfigure(encoding="utf-8")
        except Exception:
            pass
    ap = argparse.ArgumentParser(description="Бекап списков номеров всех камер.")
    ap.add_argument("--db", default=os.path.join(HERE, "data", "dashboard.db"))
    ap.add_argument("--out", default=None, help="папка бекапа")
    ap.add_argument("--list", action="store_true", help="показать список бекапов")
    ap.add_argument("--restore", default=None, help="файл бекапа для восстановления")
    ap.add_argument("--camera", default=None, help="только эта камера")
    ap.add_argument("--live", action="store_true", help="восстановление реально")
    ap.add_argument("--keep", type=int, default=None,
                    help="сколько последних бекапов хранить (0 = без лимита)")
    ap.add_argument("--prune", action="store_true",
                    help="удалить старые бекапы сверх лимита и выйти")
    args = ap.parse_args()

    from store import Store  # noqa: E402
    store = Store(args.db)

    if args.keep is not None:
        store.set_setting(SETTING_KEEP, str(max(0, args.keep)))

    if args.prune:
        out = args.out or store.get_setting(SETTING_DIR, "") or DEFAULT_BACKUP_DIR
        removed = prune_backups(out, keep_limit(store))
        print(json.dumps({"dir": out, "keep": keep_limit(store),
                          "removed": removed}, ensure_ascii=False, indent=2))
        return
    if args.list:
        items = list_backups(args.out or store.get_setting(SETTING_DIR, ""))
        print(json.dumps(items, ensure_ascii=False, indent=2))
        return
    if args.restore:
        res = restore_backup(store, args.restore, args.camera, dry_run=not args.live)
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    res = make_backup(store, args.out)
    print(json.dumps(res, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
