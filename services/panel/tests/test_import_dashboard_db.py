"""
test_import_dashboard_db.py — тесты скрипта миграции данных dashboard.db -> panel.db.
"""

from __future__ import annotations

import sqlite3
from pathlib import Path

from panel.store.store import connect
from panel.tools.import_dashboard_db import backup_source, import_db


def _create_mock_dashboard_db(path: Path) -> None:
    conn = connect(path)
    conn.executescript("""
        CREATE TABLE sessions (
            session_id TEXT PRIMARY KEY,
            user_login TEXT NOT NULL,
            role TEXT NOT NULL,
            created_at INTEGER NOT NULL,
            expires_at INTEGER NOT NULL,
            ip_address TEXT DEFAULT ''
        );
        INSERT INTO sessions VALUES ('sess1', 'admin', 'admin', 1000, 2000, '127.0.0.1');

        CREATE TABLE audit_log (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            ts INTEGER NOT NULL,
            user_login TEXT NOT NULL,
            role TEXT NOT NULL,
            ip_address TEXT DEFAULT '',
            action TEXT NOT NULL,
            resource_id TEXT DEFAULT '',
            details TEXT DEFAULT '',
            request_id TEXT DEFAULT ''
        );
        INSERT INTO audit_log VALUES (1, 1000, 'admin', 'admin', '127.0.0.1', 'login', '', '', 'req-1');

        CREATE TABLE contact_cache (
            contact_id INTEGER PRIMARY KEY,
            ts INTEGER,
            fio TEXT,
            phone TEXT
        );
        INSERT INTO contact_cache VALUES (10, 1000, 'Иван', '+79000000001');

        CREATE TABLE ic_deals (
            deal_id INTEGER PRIMARY KEY,
            ts INTEGER NOT NULL DEFAULT 0,
            stage_id TEXT,
            title TEXT,
            fio TEXT,
            phone TEXT,
            has_photo INTEGER DEFAULT 0,
            status TEXT DEFAULT 'new',
            moved_won INTEGER DEFAULT 0,
            face_added INTEGER DEFAULT 0
        );
        INSERT INTO ic_deals (deal_id, ts, stage_id, title) VALUES (500, 1000, 'C7:NEW', 'Заявка домофона');

        CREATE TABLE app_log (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            ts INTEGER NOT NULL,
            level TEXT NOT NULL,
            source TEXT NOT NULL,
            message TEXT NOT NULL
        );
        -- 2 строки от панели, 1 от парковок
        INSERT INTO app_log VALUES (1, 1000, 'info', 'ui', 'Открытие UI');
        INSERT INTO app_log VALUES (2, 1005, 'info', 'intercom', 'Проверка связи');
        INSERT INTO app_log VALUES (3, 1010, 'info', 'parking', 'Синхронизация парковок');

        CREATE TABLE settings (
            key TEXT PRIMARY KEY,
            value TEXT
        );
        INSERT INTO settings VALUES ('ic_mode', 'auto');
        INSERT INTO settings VALUES ('parking_interval', '60');
    """)
    conn.commit()
    conn.close()


def test_import_db_migration(tmp_path: Path) -> None:
    src_db = tmp_path / "dashboard.db"
    backup_dir = tmp_path / "backups"
    dst_db = tmp_path / "panel.db"

    _create_mock_dashboard_db(src_db)

    # Backup source
    bak = backup_source(src_db, backup_dir)
    assert bak.exists()

    # Import
    logs: list[str] = []
    success = import_db(src_db, dst_db, out=logs.append)
    assert success is True

    # Verify rows in dst_db
    conn = sqlite3.connect(dst_db)
    # sessions: 1
    assert conn.execute("SELECT COUNT(*) FROM sessions").fetchone()[0] == 1
    # audit_log: 1
    assert conn.execute("SELECT COUNT(*) FROM audit_log").fetchone()[0] == 1
    # contact_cache: 1
    assert conn.execute("SELECT COUNT(*) FROM contact_cache").fetchone()[0] == 1
    # ic_deals: 1
    assert conn.execute("SELECT COUNT(*) FROM ic_deals").fetchone()[0] == 1
    # app_log: only 2 panel sources (ui, intercom), parking excluded
    assert conn.execute("SELECT COUNT(*) FROM app_log").fetchone()[0] == 2
    # settings: only 'ic_mode', 'parking_interval' excluded
    assert conn.execute("SELECT COUNT(*) FROM settings").fetchone()[0] == 1
    assert conn.execute("SELECT value FROM settings WHERE key='ic_mode'").fetchone()[0] == "auto"
    conn.close()
