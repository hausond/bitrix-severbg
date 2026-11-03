"""Перенос данных панели из общей базы прежней панели (dashboard.db) в panel.db.

    python -m panel.tools.import_dashboard_db --src <dashboard.db> [--db <panel.db>]
        [--backup-dir <каталог>]

1. Копия источника (SQLite backup API) в --backup-dir с проверкой целостности и числа строк.
2. Новая panel.db по миграциям сервиса (store/migrations/0001_init.sql); существующую базу скрипт не трогает (ошибка).
3. Перенос таблиц панели:
   - sessions, audit_log, contact_cache, ic_deals целиком;
   - app_log: только строки панели (source IN ('ui', 'auth', 'api', 'app', 'intercom'));
   - settings: только ключи панели и домофонии (ic_*, intercom_*, autosync_halt*).
4. Сверка: строк в panel.db столько же, сколько отобрано в источнике.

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

from panel.config import load_settings
from panel.store import Store

TABLES = ["sessions", "audit_log", "contact_cache", "ic_deals"]
PANEL_LOG_SOURCES = {"ui", "auth", "api", "app", "intercom"}
PANEL_SETTING_PREFIXES = ("ic_", "intercom_", "autosync_halt")


def _count(db: sqlite3.Connection, table: str, where: str = "", params: tuple[str, ...] = ()) -> int:
    row = db.execute(f"SELECT COUNT(*) FROM {table} {where}", params).fetchone()
    return int(row[0])


def _tables(db: sqlite3.Connection) -> set[str]:
    return {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}


def _columns(db: sqlite3.Connection, table: str) -> list[str]:
    return [r[1] for r in db.execute(f"PRAGMA table_info({table})")]


def backup_source(src: Path, backup_dir: Path) -> Path:
    """Копия источника с датой; целостность и число строк сверяются."""
    backup_dir.mkdir(parents=True, exist_ok=True)
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")
    dst = backup_dir / f"{src.stem}-before-panel-split-{stamp}{src.suffix}"
    with closing(sqlite3.connect(f"file:{src}?mode=ro", uri=True)) as s, closing(sqlite3.connect(dst)) as d:
        s.backup(d)
        if d.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
            raise SystemExit(f"копия {dst.name}: integrity_check не ok")
        for t in sorted(_tables(s) - {"sqlite_sequence"}):
            if _count(s, t) != _count(d, t):
                raise SystemExit(f"копия {dst.name}: в таблице {t} другое число строк")
    return dst


def _selectors() -> dict[str, tuple[str, tuple[str, ...]]]:
    marks = ",".join("?" * len(PANEL_LOG_SOURCES))
    like = " OR ".join("key LIKE ?" for _ in PANEL_SETTING_PREFIXES)
    return {
        "app_log": (f"WHERE COALESCE(source, '') IN ({marks})", tuple(sorted(PANEL_LOG_SOURCES))),
        "settings": (f"WHERE {like}", tuple(p + "%" for p in PANEL_SETTING_PREFIXES)),
    }


def import_db(src: Path, dst: Path, out: Callable[[str], None] = print) -> bool:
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
            rows = s.execute(f"SELECT {names} FROM {table} {where}", params).fetchall()
            d.executemany(f"INSERT INTO {table}({names}) VALUES({','.join('?' * len(cols))})", rows)
            want = len(rows)
            got = _count(d, table)
            ok = ok and want == got
            status = "ok" if want == got else f"расхождение: источник {want}, панель {got}"
            out(f"{table:22} строк: {got:6d}  ({status})")
        d.commit()
    return ok


def main() -> None:
    ap = argparse.ArgumentParser(description="Перенос данных панели из общей базы в panel.db")
    ap.add_argument("--src", required=True, type=Path, help="путь к исходной dashboard.db")
    ap.add_argument("--db", type=Path, default=None, help="путь к новой panel.db (по умолчанию из настроек)")
    ap.add_argument("--backup-dir", type=Path, default=None, help="каталог для копии источника (по умолчанию data)")
    args = ap.parse_args()

    src = args.src.resolve()
    if not src.is_file():
        sys.exit(f"источник {src} не найден")

    settings = load_settings()
    dst = (args.db or settings.database).resolve()
    backup_dir = (args.backup_dir or settings.data_dir).resolve()

    print(f"Копия источника {src.name} в {backup_dir}…")
    backup_path = backup_source(src, backup_dir)
    print(f"Копия создана: {backup_path.name}")

    print(f"Перенос в новую базу {dst}…")
    if not import_db(src, dst):
        sys.exit("сверка числа строк не сошлась")
    print("Готово: данные панели успешно перенесены.")


if __name__ == "__main__":
    main()
