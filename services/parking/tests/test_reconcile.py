"""test_reconcile.py — обратная сверка камер с заявками: ядро (чистые функции) и API."""

from __future__ import annotations

from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest
from fastapi.testclient import TestClient

from parking import reconcile
from parking.config import Settings
from parking.domain.registry import CAMERAS
from parking.main import create_app
from parking.service import ParkingService

TOKEN = "example-token-panel-0001"
AUTH = {"Authorization": f"Bearer {TOKEN}"}
WON = "C1:WON"
NOW = 1_800_000_000  # фиксированное «сейчас» для детерминированных тестов


def deal(
    deal_id: int,
    *,
    adds=(),
    dels=(),
    cam="cam-mkr17-1",
    days_ago=1,
    stage=WON,
    place="42",
    fio="Иванов Иван",
    phone="+79000000001",
) -> dict[str, Any]:
    return {
        "deal_id": deal_id,
        "stage_id": stage,
        "camera_id": cam,
        "adds": list(adds),
        "dels": list(dels),
        "place": place,
        "fio": fio,
        "phone": phone,
        "created_at": NOW - days_ago * 86400,
    }


# ---------- ядро: разбор окна ----------
def test_clamp_days() -> None:
    assert reconcile.clamp_days(30) == 30
    assert reconcile.clamp_days(0) == 1
    assert reconcile.clamp_days(9999) == 365
    assert reconcile.clamp_days("abc") == reconcile.WINDOW_DEFAULT_DAYS
    assert reconcile.clamp_days(None) == reconcile.WINDOW_DEFAULT_DAYS


def test_reference_add_and_remove() -> None:
    deals = [
        deal(1, adds=["A000AA11"]),
        deal(2, adds=["B000BB22"]),
        deal(3, dels=["A000AA11"]),  # номер добавили и удалили в окне → его быть не должно
    ]
    ref = reconcile.reference_from_deals(deals, days=30, now=NOW)
    plates = ref["cam-mkr17-1"]["plates"]
    assert set(plates) == {"B000BB22"}
    assert ref["cam-mkr17-1"]["touched"] == {"A000AA11", "B000BB22"}


def test_reference_change() -> None:
    # change = старый в dels, новый в adds
    deals = [deal(1, adds=["B000BB22"], dels=["A000AA11"])]
    ref = reconcile.reference_from_deals(deals, days=30, now=NOW)
    assert set(ref["cam-mkr17-1"]["plates"]) == {"B000BB22"}


def test_reference_ignores_not_won_and_old() -> None:
    deals = [
        deal(1, adds=["A000AA11"], stage="C1:NEW"),  # не WON — не влияет
        deal(2, adds=["B000BB22"], days_ago=40),  # старше окна — не влияет
        deal(3, adds=["C000CC33"]),  # в окне и WON — эталон
    ]
    ref = reconcile.reference_from_deals(deals, days=30, now=NOW)
    assert set(ref["cam-mkr17-1"]["plates"]) == {"C000CC33"}


def test_reference_last_add_wins_order() -> None:
    # remove применён раньше add в окне → номер должен остаться
    deals = [deal(1, dels=["A000AA11"], days_ago=5), deal(2, adds=["A000AA11"], days_ago=1)]
    ref = reconcile.reference_from_deals(deals, days=30, now=NOW)
    assert "A000AA11" in ref["cam-mkr17-1"]["plates"]


# ---------- ядро: сравнение ----------
def cam_snap(**plates: dict[str, Any]) -> dict[str, dict[str, Any]]:
    return dict(plates)


def test_compare_missing() -> None:
    ref = reconcile.reference_from_deals([deal(1, adds=["A000AA11"])], days=30, now=NOW)
    findings = reconcile.compare(ref, {"cam-mkr17-1": {}})
    assert [f["kind"] for f in findings] == ["missing"]
    assert findings[0]["plate"] == "A000AA11" and findings[0]["deal_id"] == 1


def test_compare_extra() -> None:
    # номер «трогали» в окне (add+remove), но в эталоне его нет, а в камере он есть
    ref = reconcile.reference_from_deals(
        [deal(1, adds=["A000AA11"], days_ago=5), deal(2, dels=["A000AA11"], days_ago=1)],
        days=30,
        now=NOW,
    )
    findings = reconcile.compare(ref, {"cam-mkr17-1": {"A000AA11": {"owner": "", "phone": "", "color": 5}}})
    assert [f["kind"] for f in findings] == ["extra"]
    assert findings[0]["deal_id"] is None


def test_compare_old_plate_is_not_extra() -> None:
    # номер в камере, но окно про него ничего не знает — это старый номер, не расхождение
    ref = reconcile.reference_from_deals([deal(1, adds=["A000AA11"])], days=30, now=NOW)
    findings = reconcile.compare(
        ref, {"cam-mkr17-1": {"A000AA11": {}, "Z999ZZ99": {"owner": "Старый Жилец", "phone": "1", "color": 5}}}
    )
    assert findings == []


def test_compare_stale_owner_and_phone() -> None:
    ref = reconcile.reference_from_deals(
        [deal(1, adds=["A000AA11"], place="42", fio="Иванов Иван", phone="+79000000001")],
        days=30,
        now=NOW,
    )
    # ФИО не совпадает
    f1 = reconcile.compare(
        ref, {"cam-mkr17-1": {"A000AA11": {"owner": "42 Петров Пётр", "phone": "+79000000001", "color": 5}}}
    )
    assert [f["kind"] for f in f1] == ["stale_owner"]
    # телефон не совпадает
    f2 = reconcile.compare(
        ref, {"cam-mkr17-1": {"A000AA11": {"owner": "42 Иванов Иван", "phone": "+79990000099", "color": 5}}}
    )
    assert [f["kind"] for f in f2] == ["stale_owner"]
    # всё совпадает
    f3 = reconcile.compare(
        ref, {"cam-mkr17-1": {"A000AA11": {"owner": "42 Иванов Иван", "phone": "8 900 000 00 01", "color": 5}}}
    )
    assert f3 == []


def test_compare_color() -> None:
    ref = reconcile.reference_from_deals([deal(1, adds=["A000AA11"])], days=30, now=NOW)
    findings = reconcile.compare(
        ref, {"cam-mkr17-1": {"A000AA11": {"owner": "42 Иванов Иван", "phone": "", "color": 3}}}
    )
    assert [f["kind"] for f in findings] == ["color"]


def test_counts() -> None:
    assert reconcile.counts(
        [
            {"kind": "missing"},
            {"kind": "missing"},
            {"kind": "extra"},
            {"kind": "color"},
        ]
    ) == {"missing": 2, "extra": 1, "stale_owner": 0, "color": 1}


# ---------- API ----------
@pytest.fixture
def service(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> ParkingService:
    monkeypatch.setenv("PARKING_BACKUP_DIR", str(tmp_path / "backups"))
    svc = ParkingService(tmp_path / "parking.db")
    svc.store.set_setting("backup_dir", str(tmp_path / "backups"))
    svc.store.set_setting("backup_templates_dir", str(tmp_path / "import"))
    return svc


@pytest.fixture
def client(service: ParkingService) -> Iterator[TestClient]:
    settings = Settings(PARKING_BACKGROUND=False)
    with TestClient(create_app(settings, service, {"panel": TOKEN})) as c:
        yield c


def test_reconcile_state_defaults(client: TestClient) -> None:
    st = client.get("/v1/reconcile", headers=AUTH).json()
    assert st["days"] == reconcile.WINDOW_DEFAULT_DAYS
    assert st["last"] is None


def test_reconcile_store_roundtrip(service: ParkingService) -> None:
    """save_reconcile_run/last_reconcile_run сохраняют сводку и расхождения (без API)."""
    summary = {
        "ts": 1_800_000_000,
        "days": 30,
        "cameras_ok": 2,
        "cameras_err": 1,
        "missing": 1,
        "extra": 1,
        "stale_owner": 0,
        "color": 0,
        "total": 2,
        "error": "",
    }
    findings = [
        {
            "kind": "missing",
            "camera_id": "cam-mkr17-1",
            "plate": "A000AA11",
            "deal_id": 7,
            "place": "42",
            "detail": "в заявке есть, в камере нет",
        },
        {
            "kind": "extra",
            "camera_id": "cam-mkr17-1",
            "plate": "B000BB22",
            "deal_id": None,
            "place": "",
            "detail": "в камере есть, в свежих заявках нет",
        },
    ]
    run_id = service.store.save_reconcile_run(summary, findings)
    assert run_id > 0
    last = service.store.last_reconcile_run()
    assert last is not None
    assert last["days"] == 30 and last["total"] == 2 and last["cameras_err"] == 1
    assert {x["kind"] for x in last["items"]} == {"missing", "extra"}
    # Последний прогон — самый свежий по ts.
    service.store.save_reconcile_run({**summary, "ts": 1_800_000_500, "total": 0}, [])
    newest = service.store.last_reconcile_run()
    assert newest is not None and newest["ts"] == 1_800_000_500 and newest["items"] == []


def test_reconcile_set_days(client: TestClient) -> None:
    st = client.post("/v1/reconcile-set", headers=AUTH, json={"days": 14}).json()
    assert st["days"] == 14
    assert client.get("/v1/reconcile", headers=AUTH).json()["days"] == 14
    # вне диапазона — 422 валидации
    assert client.post("/v1/reconcile-set", headers=AUTH, json={"days": 0}).status_code == 400


def test_reconcile_run_requires_key_and_is_idempotent(client: TestClient, monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[Any, Any]] = []

    def fake_run(days: Any = None, camera_id: Any = None) -> dict[str, Any]:
        calls.append((days, camera_id))
        return {"days": 30, "total": 1, "items": [{"kind": "missing", "plate": "A000AA11"}]}

    monkeypatch.setattr(service_of(client), "run_reconcile", fake_run)
    assert client.post("/v1/reconcile", headers=AUTH).status_code == 400
    h = {**AUTH, "Idempotency-Key": "panel:reconcile:run:example-1"}
    r1 = client.post("/v1/reconcile", headers=h, json={"days": 30})
    r2 = client.post("/v1/reconcile", headers=h, json={"days": 30})
    assert r1.status_code == r2.status_code == 200 and r1.json() == r2.json()
    assert r2.headers.get("idempotent-replayed") == "true"
    assert calls == [(30, None)]


def service_of(client: TestClient) -> ParkingService:
    svc: ParkingService = client.app.state.service  # type: ignore[attr-defined]
    return svc


def test_run_reconcile_writes_report(service: ParkingService, monkeypatch: pytest.MonkeyPatch) -> None:
    """Полный прогон run_reconcile: заявки и камеры подменены, отчёт сохраняется."""
    deal_ok = deal(1, adds=["A000AA11"], place="42")
    deal_extra = deal(2, adds=["B000BB22"], dels=["B000BB22"])  # add+remove → эталон пуст, но номер «тронут»
    monkeypatch.setattr(reconcile, "read_window_deals", lambda cli, store, days, now=None: [deal_ok, deal_extra])

    class FakeCam:
        pass

    monkeypatch.setattr(service, "engine", lambda: type("E", (), {"_client": lambda self: FakeCam()})())

    def fake_load_details(cam_id: str) -> dict[str, Any]:
        service.store.save_details(
            cam_id,
            [
                {"Id": "B000BB22", "Owner": "", "Phone": "", "PlateColor": 5},  # extra
                {"Id": "A000AA11", "Owner": "42 Иванов Иван", "Phone": "", "PlateColor": 5},  # ok
            ],
        )
        return {"camera_id": cam_id, "count": 2}

    monkeypatch.setattr(service, "load_details", fake_load_details)

    res = service.run_reconcile(days=30)
    assert res["total"] == 1 and res["extra"] == 1 and res["missing"] == 0
    assert res["cameras_ok"] >= 1
    # Отчёт виден через состояние.
    last = service.reconcile_state()["last"]
    assert last is not None and last["total"] == 1
    assert [x["kind"] for x in last["items"]] == ["extra"]


def test_run_reconcile_camera_filter_has_no_false_missing(
    service: ParkingService, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Сверка одной камеры не выдаёт ложных «потеряно» по номерам других камер."""
    other_cam = next(c["id"] for c in CAMERAS if c["id"] != "cam-mkr17-1")
    only_other = deal(1, adds=["A000AA11"], cam="cam-mkr17-1")  # заявка про другую камеру
    monkeypatch.setattr(reconcile, "read_window_deals", lambda cli, store, days, now=None: [only_other])
    monkeypatch.setattr(service, "engine", lambda: type("E", (), {"_client": lambda self: object()})())
    monkeypatch.setattr(service, "load_details", lambda cam_id: service.store.save_details(cam_id, []) or {})
    res = service.run_reconcile(days=30, camera_id=other_cam)
    assert res["total"] == 0 and res["missing"] == 0


def test_run_reconcile_unknown_camera(service: ParkingService) -> None:
    res = service.run_reconcile(days=30, camera_id="нет-такой")
    assert res["total"] == 0 and "не найдена" in res["error"]
