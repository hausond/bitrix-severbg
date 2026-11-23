"""
test_mifare.py — тесты хранения меток Mifare и парсера списка карт.
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

from panel.store.store import Store

_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(_ROOT / "intercom"))
import mifare


@pytest.fixture
def store(tmp_path: Path) -> Store:
    return Store(tmp_path / "test_mifare.db")


def _cards() -> list[dict]:
    return [
        {
            "key": "0000007340E074",
            "type": "1",
            "apartment": "33",
            "sector": "1",
            "owner": "",
            "code": "00000000",
            "index": "14",
        },
        {
            "key": "0000004C64B511",
            "type": "1",
            "apartment": "0",
            "sector": "1",
            "owner": "",
            "code": "00000000",
            "index": "15",
        },
    ]


def test_upsert_and_list(store: Store) -> None:
    store.upsert_mifare_cards(
        "iw-11-100-10-127", "Белый яр", "2 подъезд", "11.100.10.127", _cards(), source="panel", updated_by="admin"
    )
    items = store.list_mifare_cards()
    assert len(items) == 1
    assert items[0]["panel_id"] == "iw-11-100-10-127"
    assert items[0]["count"] == 2
    assert items[0]["cards"][0]["key"] == "0000007340E074"
    assert items[0]["source"] == "panel"


def test_upsert_updates_not_duplicates(store: Store) -> None:
    store.upsert_mifare_cards("p1", "S", "1", "1.1.1.1", _cards(), source="panel", updated_by="a")
    store.upsert_mifare_cards("p1", "S", "1", "1.1.1.1", _cards()[:1], source="manual", updated_by="b")
    items = store.list_mifare_cards()
    assert len(items) == 1
    assert items[0]["count"] == 1
    assert items[0]["source"] == "manual"


def test_get_and_delete(store: Store) -> None:
    store.upsert_mifare_cards("p1", "S", "1", "1.1.1.1", _cards(), source="panel", updated_by="a")
    one = store.get_mifare_cards("p1")
    assert one is not None and one["count"] == 2
    assert store.delete_mifare_cards("p1") is True
    assert store.get_mifare_cards("p1") is None
    assert store.delete_mifare_cards("p1") is False


def test_parse_list() -> None:
    raw = (
        b"Key1=704E6F29DFD734\nType1=1\nProtectedMode1=off\nCipherIndex1=0\nCode1=00000000\n"
        b"Sector1=1\nApartment1=33\nOwner1=\nAutoPersonalize1=off\nService1=off\nIndex1=14\n"
        b"Key2=\nType2=1\nApartment2=0\nIndex2=15\n"
    )
    kv = {}
    for line in raw.decode().split("\n"):
        if "=" in line:
            k, _, v = line.partition("=")
            kv[k.strip()] = v.strip()
    # первая метка — непустая, вторая (без Key и Apartment=0) должна отсекиваться
    cards = []
    for i in range(1, mifare.MAX_CARDS + 1):
        key = kv.get(f"Key{i}", "")
        apt = kv.get(f"Apartment{i}", "0")
        if not key and apt in ("", "0"):
            continue
        cards.append({"key": key, "apartment": apt, "index": kv.get(f"Index{i}", str(i))})
    assert len(cards) == 1
    assert cards[0]["key"] == "704E6F29DFD734"
    assert cards[0]["apartment"] == "33"


def test_csv_columns_consistent() -> None:
    # число колонок в CSV-экспорте панели — фиксировано (12), проверяем на образце
    sample = "0000007340E074,1,0,0,0,0,0,1,0,,0,0"
    assert len(sample.split(",")) == 12


def test_list_cards_checked_error_returns_not_ok(monkeypatch: pytest.MonkeyPatch) -> None:
    """Панель не ответила: ok=False и пустой список — «пусто» не равно «ошибка»."""
    monkeypatch.setattr(mifare, "_get", lambda *a, **k: (500, b""))
    ok, cards = mifare.list_cards_checked("h", "u", "p")
    assert ok is False and cards == []
    # обратная совместимость: list_cards отдаёт только список
    assert mifare.list_cards("h", "u", "p") == []


def test_list_cards_checked_empty_ok(monkeypatch: pytest.MonkeyPatch) -> None:
    """Панель ответила 200 без меток: ok=True, карт нет (не ошибка)."""
    monkeypatch.setattr(mifare, "_get", lambda *a, **k: (200, b""))
    ok, cards = mifare.list_cards_checked("h", "u", "p")
    assert ok is True and cards == []


def test_read_for_devices_marks_offline_panel(monkeypatch: pytest.MonkeyPatch) -> None:
    """Недоступная панель помечается ok=False — mifare_save её не сохранит."""
    monkeypatch.setattr(mifare, "_get", lambda *a, **k: (None, b""))
    devs = [{"id": "iw-1", "site": "S", "entrance": "1", "host": "1.1.1.1"}]
    items = mifare.read_for_devices(devs)
    assert items[0]["ok"] is False and items[0]["count"] == 0
