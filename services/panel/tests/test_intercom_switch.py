"""
test_intercom_switch.py — тесты переключателя INTERCOM_ENABLED (шаг 10.8b).
"""

from __future__ import annotations

import os
from pathlib import Path

from panel.config import Settings
from panel.intercom_service import IntercomService
from panel.store.store import Store


def test_intercom_disabled_by_default(tmp_path: Path) -> None:
    settings = Settings(
        DATA_DIR=tmp_path,
        DB_PATH=tmp_path / "panel_test.db",
    )
    assert settings.intercom_enabled is False

    store = Store(tmp_path / "panel_test.db")
    svc = IntercomService(store=store, logs_dir=tmp_path / "logs", enabled=settings.intercom_enabled)

    assert svc.is_available() is True
    assert svc.is_enabled() is False
    assert isinstance(svc.devices(), list)
    check_res = svc.check()
    assert isinstance(check_res, list)
    for c in check_res:
        assert c["error"] in ("проверка выключена в теневом стеке", "нет связи")
    assert svc.logs("any_id")["rows"] == []
    assert svc.collect_logs()["ok"] is False
    assert svc.faces_list("any_id")["faces"] == []
    assert svc.faces_search("test")["results"] == []
    assert svc.faces_add("any_id", "Иванов")["ok"] is False
    assert svc.faces_remove("any_id", "123")["ok"] is False
    assert svc.ic_engine() is None
    assert svc.ic_state()["running"] is False
    assert svc.ic_state()["disabled"] is True
    assert svc.ic_deals() == []
    assert svc.ic_run_once()["ok"] is False
    assert svc.ic_set("start")["ok"] is False


def test_intercom_enabled_env(tmp_path: Path) -> None:
    old = os.environ.get("INTERCOM_ENABLED")
    try:
        os.environ["INTERCOM_ENABLED"] = "true"
        settings = Settings(
            DATA_DIR=tmp_path,
            DB_PATH=tmp_path / "panel_test.db",
        )
        assert settings.intercom_enabled is True
        store = Store(tmp_path / "panel_test.db")
        svc = IntercomService(store=store, logs_dir=tmp_path / "logs", enabled=settings.intercom_enabled)
        assert svc.enabled is True
    finally:
        if old is None:
            os.environ.pop("INTERCOM_ENABLED", None)
        else:
            os.environ["INTERCOM_ENABLED"] = old


def test_public_device_hides_password() -> None:
    """Пароль панели не отдаётся наружу (devices/logs/faces_list)."""
    dev = {"id": "iw-1", "site": "S", "entrance": "1", "host": "1.1.1.1",
           "user": "admin", "password": "super-secret"}
    pub = IntercomService._public_device(dev)
    assert "password" not in pub
    assert pub["host"] == "1.1.1.1" and pub["id"] == "iw-1"


def test_mifare_save_skips_unreachable_panel(tmp_path: Path) -> None:
    """Панель с ok=False не сохраняется — резерв меток в БД не затирается."""
    store = Store(tmp_path / "panel_mf.db")
    store.upsert_mifare_cards("iw-1", "S", "1", "1.1.1.1",
                              [{"key": "AA", "apartment": "5"}], source="panel", updated_by="a")
    svc = IntercomService(store=store, logs_dir=tmp_path / "logs", enabled=True)
    res = svc.mifare_save([{"id": "iw-1", "ok": False, "cards": []}])
    assert res["saved"] == 0 and res["skipped"] == 1
    saved = store.get_mifare_cards("iw-1")
    assert saved is not None and saved["count"] == 1
