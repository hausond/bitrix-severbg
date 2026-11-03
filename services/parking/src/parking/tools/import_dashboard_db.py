"""Перенос данных парковок из общей базы прежней панели (dashboard.db) в parking.db.

    python -m parking.tools.import_dashboard_db --src <dashboard.db> [--db <parking.db>]
        [--backup-dir <каталог>] [--reset-path-settings]

1. Копия источника (SQLite backup API) в --backup-dir с проверкой целостности и числа строк.
2. Новая parking.db по миграциям сервиса; существующую базу скрипт не трогает (ошибка).
3. Перенос таблиц парковок; в общих таблицах — только строки парковок (settings по ключам,
   app_log по источнику записи). Остальное (сессии, аудит, домофония) переносит панель —
   `python -m panel.tools.import_dashboard_db`.
4. Сверка: строк в parking.db столько же, сколько отобрано в источнике.

Печатает только имена таблиц и числа (в данных — ПДн). Код выхода 0 — сверка сошлась.
"""

from __future__ import annotations

import argparse
import datetime as dt
import sqlite3
import sys
from collections.abc import Callable
from contextlib import closing
from pathlib import Path

from parking.config import load_settings
from parking.store import Store

# Таблицы парковок целиком.
TABLES = ["camera_check", "plate_snapshot", "plate_details_cache", "request_log", "deals", "contact_cache"]
# Источники записей app_log, которые остаются у панели.
PANEL_LOG_SOURCES = {"ui", "auth", "api", "app", "intercom"}
# Ключи settings панели (домофония).
PANEL_SETTING_PREFIXES = ("ic_", "intercom_")
# Пути на диске прежней машины: в другом окружении (контейнер) их лучше задать заново.
PATH_SETTINGS = ("backup_dir", "backup_templates_dir")


def _count(db: sqlite3.Connection, table: str, where: str = "", params: tuple[str, ...] = ()) -> int:
    row = db.execute(f"SELECT COUNT(*) FROM {table} {where}", params).fetchone()  # noqa: S608 — имена из списка
    return int(row[0])


def _tables(db: sqlite3.Connection) -> set[str]:
    return {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}


def _columns(db: sqlite3.Connection, table: str) -> list[str]:
    return [r[1] for r in db.execute(f"PRAGMA table_info({table})")]


def backup_source(src: Path, backup_dir: Path) -> Path:
    """Копия источника рядом с датой; целостность и число строк сверяются."""
    backup_dir.mkdir(parents=True, exist_ok=True)
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")  # noqa: DTZ005
    dst = backup_dir / f"{src.stem}-before-split-{stamp}{src.suffix}"
    with closing(sqlite3.connect(f"file:{src}?mode=ro", uri=True)) as s, closing(sqlite3.connect(dst)) as d:
        s.backup(d)
        if d.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
            raise SystemExit(f"копия {dst.name}: integrity_check не ok")
        for t in sorted(_tables(s) - {"sqlite_sequence"}):
            if _count(s, t) != _count(d, t):
                raise SystemExit(f"копия {dst.name}: в таблице {t} другое число строк")
    return dst


def _selectors() -> dict[str, tuple[str, tuple[str, ...]]]:
    """Отбор строк общих таблиц: таблица → (WHERE, параметры)."""
    marks = ",".join("?" * len(PANEL_LOG_SOURCES))
    like = " AND ".join("key NOT LIKE ?" for _ in PANEL_SETTING_PREFIXES)
    return {
        "app_log": (f"WHERE COALESCE(source, '') NOT IN ({marks})", tuple(sorted(PANEL_LOG_SOURCES))),
        "settings": (f"WHERE {like}", tuple(p + "%" for p in PANEL_SETTING_PREFIXES)),
    }


def import_db(src: Path, dst: Path, reset_path_settings: bool = False, out: Callable[[str], None] = print) -> bool:
    """Переносит данные; True — число строк сошлось по всем таблицам."""
    if dst.exists():
        raise SystemExit(f"{dst} уже существует — перенос только в новую базу")
    store = Store(dst)
    store.close()
    selectors = dict.fromkeys(TABLES, ("", ())) | _selectors()
    ok = True
    with closing(sqlite3.connect(f"file:{src}?mode=ro", uri=True)) as s, closing(sqlite3.connect(dst)) as d:
        have = _tables(s)
        d.execute("BEGIN")
        for table, (where, params) in selectors.items():
            if table not in have:
                out(f"{table:22} нет в источнике")
                continue
            cols = [c for c in _columns(s, table) if c in set(_columns(d, table))]
            names = ",".join(cols)
            rows = s.execute(f"SELECT {names} FROM {table} {where}", params).fetchall()  # noqa: S608
            if table == "settings" and reset_path_settings:
                rows = [r for r in rows if r[cols.index("key")] not in PATH_SETTINGS]
            d.executemany(f"INSERT INTO {table}({names}) VALUES({','.join('?' * len(cols))})", rows)
            want = len(rows)
            got = _count(d, table)
            ok = ok and want == got
            out(f"{table:22} источник {want:>7}  parking.db {got:>7}  {'совпало' if want == got else 'НЕ СОВПАЛО'}")
        d.execute("COMMIT")
    return ok


def main() -> None:
    for stream in (sys.stdout, sys.stderr):
        stream.reconfigure(encoding="utf-8")  # type: ignore[union-attr]
    settings = load_settings()
    ap = argparse.ArgumentParser(description="Перенос данных парковок из dashboard.db в parking.db.")
    ap.add_argument("--src", required=True, type=Path, help="общая база прежней панели (dashboard.db)")
    ap.add_argument("--db", type=Path, default=settings.database, help="новая parking.db")
    ap.add_argument("--backup-dir", type=Path, default=None, help="куда положить копию источника")
    ap.add_argument(
        "--reset-path-settings",
        action="store_true",
        help="не переносить backup_dir и backup_templates_dir (каталоги прежней машины)",
    )
    args = ap.parse_args()
    if not args.src.is_file():
        raise SystemExit(f"нет файла {args.src}")
    copy = backup_source(args.src, args.backup_dir or args.src.parent)
    print(f"копия источника: {copy.name}")  # noqa: T201
    ok = import_db(args.src, args.db, reset_path_settings=args.reset_path_settings)
    print("сверка числа строк: " + ("совпало" if ok else "НЕ СОВПАЛО"))  # noqa: T201
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
