"""
test_service_codes.py — тесты хранения сервисных кодов панелей и парсера CGI.
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

from panel.store.store import Store

# intercom/ лежит рядом с src/ — подключаем для импорта srvcodes.
_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(_ROOT / "intercom"))
import srvcodes


@pytest.fixture
def store(tmp_path: Path) -> Store:
    return Store(tmp_path / "test_svcodes.db")


def test_upsert_and_list(store: Store) -> None:
    codes = {
        "RfidScan": {"active": "open", "code": "158369", "password": "example-965487"},
        "FullReset": {"active": "open", "code": "350000", "password": "example-630000"},
    }
    store.upsert_service_codes(
        "iw-11-100-10-127", "Белый яр", "2 подъезд", "11.100.10.127", codes, source="panel", updated_by="admin"
    )
    items = store.list_service_codes()
    assert len(items) == 1
    assert items[0]["panel_id"] == "iw-11-100-10-127"
    assert items[0]["codes"]["RfidScan"]["code"] == "158369"
    assert items[0]["source"] == "panel"
    assert items[0]["updated_by"] == "admin"


def test_upsert_updates_not_duplicates(store: Store) -> None:
    store.upsert_service_codes(
        "p1",
        "S",
        "1",
        "1.1.1.1",
        {"RfidScan": {"active": "open", "code": "111111", "password": "example-222222"}},
        source="panel",
        updated_by="a",
    )
    store.upsert_service_codes(
        "p1",
        "S",
        "1",
        "1.1.1.1",
        {"RfidScan": {"active": "close", "code": "333333", "password": "example-444444"}},
        source="manual",
        updated_by="b",
    )
    items = store.list_service_codes()
    assert len(items) == 1
    assert items[0]["codes"]["RfidScan"]["code"] == "333333"
    assert items[0]["source"] == "manual"
    assert items[0]["updated_by"] == "b"


def test_get_and_delete(store: Store) -> None:
    store.upsert_service_codes(
        "p1",
        "S",
        "1",
        "1.1.1.1",
        {"RfidScan": {"active": "open", "code": "1", "password": "example-2"}},
        source="panel",
        updated_by="a",
    )
    one = store.get_service_codes("p1")
    assert one is not None and one["codes"]["RfidScan"]["code"] == "1"
    assert store.delete_service_codes("p1") is True
    assert store.get_service_codes("p1") is None
    assert store.delete_service_codes("p1") is False


def test_parse_kv_and_codes_shape() -> None:
    raw = (
        b"RfidScanActive=open\nRfidScanCode=158369\nRfidScanPassword=example-965487\n"
        b"FullResetActive=close\nFullResetCode=350000\nFullResetPassword=630000\n"
        b"SaveNetCfgActive=close\n"
    )
    kv = srvcodes._parse_kv(raw)
    assert kv["RfidScanCode"] == "158369"
    codes = {
        k: {"active": kv.get(f"{k}Active", ""), "code": kv.get(f"{k}Code", ""), "password": kv.get(f"{k}Password", "")}
        for k in srvcodes.OP_KEYS
    }
    assert codes["RfidScan"] == {"active": "open", "code": "158369", "password": "example-965487"}
    assert codes["FullReset"]["active"] == "close"
    assert codes["NetInfo"] == {"active": "", "code": "", "password": ""}


def test_operations_cover_seven() -> None:
    assert len(srvcodes.OPERATIONS) == 7
    assert [k for k, _ in srvcodes.OPERATIONS] == [
        "RfidScan",
        "NetInfo",
        "StaticIp",
        "NetReset",
        "AdminReset",
        "FullReset",
        "DoorCodeAdd",
    ]


def test_generate_codes_seven_ops_six_digits() -> None:
    gen = srvcodes.generate_codes(None)
    assert set(gen.keys()) == set(srvcodes.OP_KEYS)
    for _key, c in gen.items():
        assert c["active"] == "open"
        assert len(c["code"]) == 6 and c["code"].isdigit()
        assert len(c["password"]) == 6 and c["password"].isdigit()


def test_generate_codes_keeps_active_and_is_random() -> None:
    cur = {k: {"active": "close", "code": "111111", "password": "example-222222"} for k in srvcodes.OP_KEYS}
    gen = srvcodes.generate_codes(cur)
    assert all(c["active"] == "close" for c in gen.values())
    # новые значения не совпадают со старыми (крайне маловероятно совпадение)
    assert any(c["code"] != "111111" or c["password"] != "example-222222" for c in gen.values())
    # два прогона дают разные наборы
    gen2 = srvcodes.generate_codes(cur)
    assert gen != gen2


def test_write_service_codes_success_on_empty_200(monkeypatch: pytest.MonkeyPatch) -> None:
    """Панель на успех отвечает 200 с пустым телом — это успех, а не ошибка."""
    monkeypatch.setattr(srvcodes, "_get", lambda *a, **k: (200, b""))
    res = srvcodes.write_service_codes("h", "u", "p", {"RfidScan": {"active": "open", "code": "111111", "password": "222222"}})
    assert res["ok"] is True and res["status"] == 200


def test_write_service_codes_error_on_non_200(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(srvcodes, "_get", lambda *a, **k: (500, b"error"))
    res = srvcodes.write_service_codes("h", "u", "p", {"RfidScan": {"active": "open", "code": "111111", "password": "222222"}})
    assert res["ok"] is False and res["status"] == 500
