"""
test_store.py — тесты хранилища SQLite панели (panel.store.store).
"""

from __future__ import annotations

import time
from pathlib import Path

import pytest

from panel.store.store import Store


@pytest.fixture
def temp_db(tmp_path: Path) -> Store:
    db_file = tmp_path / "test_panel.db"
    return Store(db_file)


def test_migrations(temp_db: Store) -> None:
    # Проверяем, что миграции применились
    rows = temp_db.db.execute("SELECT version FROM schema_migrations").fetchall()
    assert len(rows) >= 1
    assert rows[0][0] == "0001"


def test_pragmas(temp_db: Store) -> None:
    journal_mode = temp_db.db.execute("PRAGMA journal_mode;").fetchone()[0]
    busy_timeout = temp_db.db.execute("PRAGMA busy_timeout;").fetchone()[0]
    foreign_keys = temp_db.db.execute("PRAGMA foreign_keys;").fetchone()[0]

    assert journal_mode.lower() == "wal"
    assert busy_timeout == 5000
    assert foreign_keys == 1


def test_settings(temp_db: Store) -> None:
    assert temp_db.get_setting("test_key", default="default") == "default"
    temp_db.set_setting("test_key", "value123")
    assert temp_db.get_setting("test_key") == "value123"

    # update
    temp_db.set_setting("test_key", "value456")
    assert temp_db.get_setting("test_key") == "value456"


def test_halt_info(temp_db: Store) -> None:
    info = temp_db.halt_info()
    assert info["reason"] == ""
    assert info["time"] == ""

    temp_db.set_halt("Camera failure test")
    info = temp_db.halt_info()
    assert "Camera failure test" in info["reason"]
    assert info["time"] != ""

    temp_db.clear_halt()
    info = temp_db.halt_info()
    assert info["reason"] == ""
    assert info["time"] == ""


def test_contact_cache(temp_db: Store) -> None:
    assert temp_db.get_contact_cache(123) is None
    temp_db.set_contact_cache(123, "Иван Иванов", "+79000000001")
    cache = temp_db.get_contact_cache(123)
    assert cache is not None
    assert cache["fio"] == "Иван Иванов"
    assert cache["phone"] == "+79000000001"

    # TTL expired test
    temp_db.db.execute("UPDATE contact_cache SET ts=? WHERE contact_id=?", (int(time.time()) - 100000, 123))
    temp_db.db.commit()
    assert temp_db.get_contact_cache(123, ttl_hours=24) is None


def test_session_lifecycle(temp_db: Store) -> None:
    sess_id = "test-session-token-123"
    expires = int(time.time()) + 3600

    temp_db.save_session(sess_id, "admin", "admin", expires, "127.0.0.1")
    sess = temp_db.get_session(sess_id)
    assert sess is not None
    assert sess["user_login"] == "admin"
    assert sess["role"] == "admin"
    assert sess["ip_address"] == "127.0.0.1"

    # Test expired session
    expired_sess_id = "expired-token-456"
    temp_db.save_session(expired_sess_id, "operator", "operator", int(time.time()) - 10, "127.0.0.1")
    assert temp_db.get_session(expired_sess_id) is None

    # Cleanup expired
    cleaned = temp_db.cleanup_expired_sessions()
    assert cleaned >= 1

    # Delete session
    temp_db.delete_session(sess_id)
    assert temp_db.get_session(sess_id) is None


def test_audit_log(temp_db: Store) -> None:
    temp_db.add_audit("admin", "admin", "127.0.0.1", "test_action", "res1", "some details", "req-1")
    items = temp_db.list_audit(limit=10)
    assert len(items) == 1
    assert items[0]["user_login"] == "admin"
    assert items[0]["action"] == "test_action"
    assert items[0]["resource_id"] == "res1"

    filtered = temp_db.list_audit(action="other_action")
    assert len(filtered) == 0


def test_ic_deals(temp_db: Store) -> None:
    deal = {
        "deal_id": 1001,
        "stage_id": "C7:NEW",
        "title": "Домофония тест",
        "fio": "Тестовый Жилец",
        "phone": "+79000000002",
        "photo": "http://example.com/photo.jpg",
        "status": "new",
    }
    temp_db.upsert_ic_deal(deal)
    deals = temp_db.list_ic_deals()
    assert len(deals) == 1
    assert deals[0]["deal_id"] == 1001
    assert deals[0]["fio"] == "Тестовый Жилец"
    assert deals[0]["has_photo"] == 1
