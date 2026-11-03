"""Перенос парковочных данных из общей базы прежней панели (выдуманные данные)."""

from __future__ import annotations

import sqlite3
from contextlib import closing
from pathlib import Path

import pytest

from parking.tools import import_dashboard_db as imp

# Схема прежней dashboard.db в объёме, который нужен переносу (столбцы deals — без won_attempt,
# как у базы, которую прежняя панель ещё не дополнила).
LEGACY = """
CREATE TABLE camera_check (id INTEGER PRIMARY KEY AUTOINCREMENT, camera_id TEXT NOT NULL, host TEXT NOT NULL,
  ts INTEGER NOT NULL, ping_ok INTEGER NOT NULL, ping_ms REAL, http_ok INTEGER NOT NULL, site_version TEXT,
  plates_count INTEGER, error TEXT);
CREATE TABLE plate_snapshot (camera_id TEXT PRIMARY KEY, ts INTEGER NOT NULL, plates_json TEXT NOT NULL);
CREATE TABLE plate_details_cache (camera_id TEXT PRIMARY KEY, ts INTEGER NOT NULL, details_json TEXT NOT NULL);
CREATE TABLE request_log (id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, deal_id INTEGER,
  camera_id TEXT, park TEXT, op TEXT, plate TEXT, new_plate TEXT, place TEXT, result TEXT, message TEXT,
  mode TEXT, source TEXT);
CREATE TABLE deals (deal_id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, stage_id TEXT, category_id INTEGER,
  op TEXT, plate TEXT, new_plate TEXT, place TEXT, park TEXT, camera_id TEXT, plates_n INTEGER DEFAULT 0,
  removed_n INTEGER DEFAULT 0, title TEXT, status TEXT, note TEXT, queued INTEGER DEFAULT 0,
  moved_won INTEGER DEFAULT 0, fio TEXT, phone TEXT);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE contact_cache (contact_id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, fio TEXT, phone TEXT);
CREATE TABLE app_log (id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, level TEXT NOT NULL,
  source TEXT, message TEXT NOT NULL);
CREATE TABLE sessions (session_id TEXT PRIMARY KEY, user_login TEXT NOT NULL, role TEXT NOT NULL,
  created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, ip_address TEXT);
"""


@pytest.fixture
def legacy_db(tmp_path: Path) -> Path:
    path = tmp_path / "dashboard.db"
    with closing(sqlite3.connect(path)) as db:
        db.executescript(LEGACY)
        db.executemany(
            "INSERT INTO camera_check(camera_id,host,ts,ping_ok,http_ok) VALUES(?,?,?,?,?)",
            [("cam-mkr17-1", "192.0.2.1", 1000 + i, 1, 1) for i in range(5)],
        )
        db.execute("INSERT INTO deals(deal_id,ts,stage_id,status,fio) VALUES(999001,1,'C1:NEW','new','Пример П.')")
        db.execute("INSERT INTO request_log(ts,deal_id,op,result) VALUES(1,999001,'add','ok')")
        db.executemany(
            "INSERT INTO settings(key,value) VALUES(?,?)",
            [
                ("autosync_dry_run", "1"),
                ("backup_dir", "c:/example/backups"),
                ("ic_autoadd_interval", "300"),
                ("intercom_logs_last", "x"),
                ("sales_cache_0_1500", "{}"),
            ],
        )
        db.executemany(
            "INSERT INTO app_log(ts,level,source,message) VALUES(?,?,?,?)",
            [
                (1, "info", "sync", "a"),
                (2, "info", "monitor", "b"),
                (3, "info", "ui", "c"),
                (4, "info", "intercom", "d"),
                (5, "info", None, "e"),
            ],
        )
        db.execute("INSERT INTO sessions VALUES('s1','admin','admin',1,2,'')")
        db.commit()
    return path


def counts(path: Path, sql: str) -> list[tuple]:
    with closing(sqlite3.connect(path)) as db:
        return db.execute(sql).fetchall()


def test_import_copies_parking_rows_and_verifies(legacy_db: Path, tmp_path: Path) -> None:
    lines: list[str] = []
    dst = tmp_path / "data" / "parking.db"
    assert imp.import_db(legacy_db, dst, out=lines.append) is True
    assert all("совпало" in line or "нет в источнике" in line for line in lines)
    assert counts(dst, "SELECT COUNT(*) FROM camera_check") == [(5,)]
    assert counts(dst, "SELECT deal_id, won_attempt, fio FROM deals") == [(999001, 1, "Пример П.")]
    keys = {k for (k,) in counts(dst, "SELECT key FROM settings")}
    assert keys == {"autosync_dry_run", "backup_dir", "sales_cache_0_1500"}
    sources = sorted(str(s) for (s,) in counts(dst, "SELECT source FROM app_log"))
    assert sources == ["None", "monitor", "sync"]
    tables = {t for (t,) in counts(dst, "SELECT name FROM sqlite_master WHERE type='table'")}
    assert "sessions" not in tables and "schema_migrations" in tables


def test_reset_path_settings(legacy_db: Path, tmp_path: Path) -> None:
    dst = tmp_path / "parking.db"
    assert imp.import_db(legacy_db, dst, reset_path_settings=True, out=lambda _: None)
    assert counts(dst, "SELECT COUNT(*) FROM settings WHERE key='backup_dir'") == [(0,)]


def test_refuses_existing_target(legacy_db: Path, tmp_path: Path) -> None:
    dst = tmp_path / "parking.db"
    dst.write_bytes(b"")
    with pytest.raises(SystemExit):
        imp.import_db(legacy_db, dst, out=lambda _: None)


def test_backup_source_copy_matches(legacy_db: Path, tmp_path: Path) -> None:
    copy = imp.backup_source(legacy_db, tmp_path / "copies")
    assert copy.exists() and copy.name.startswith("dashboard-before-split-")
    assert counts(copy, "SELECT COUNT(*) FROM camera_check") == [(5,)]
    assert counts(copy, "SELECT COUNT(*) FROM sessions") == [(1,)]
