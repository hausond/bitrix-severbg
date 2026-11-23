"""HTTP API сервиса parking (api/parking.v1.yaml): авторизация, X-Request-ID, ошибки, идемпотентность."""

from __future__ import annotations

import json
import time
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest
from fastapi.testclient import TestClient

from parking import actions
from parking.adapters.b24_client import B24Error
from parking.config import Settings
from parking.main import create_app
from parking.service import ParkingService

TOKEN = "example-token-panel-0001"
AUTH = {"Authorization": f"Bearer {TOKEN}"}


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


def test_service_endpoints_without_token(client: TestClient) -> None:
    assert client.get("/healthz").json()["status"] == "ok"
    r = client.get("/readyz")
    assert r.status_code == 200 and r.json()["status"] == "ready"
    m = client.get("/metrics")
    assert m.status_code == 200 and "parking_cameras_total 3" in m.text


@pytest.mark.parametrize("headers", [{}, {"Authorization": "Bearer example-token-wrong"}, {"Authorization": TOKEN}])
def test_v1_requires_token(client: TestClient, headers: dict[str, str]) -> None:
    r = client.get("/v1/cameras", headers=headers)
    assert r.status_code == 401
    assert r.headers["content-type"].startswith("application/problem+json")
    assert r.json()["code"] == "unauthorized" and r.json()["type"] == "about:blank"


def test_request_id_passthrough_and_created(client: TestClient) -> None:
    r = client.get("/v1/autosync", headers={**AUTH, "X-Request-ID": "0192c3a4-0000-7000-8000-000000000001"})
    assert r.headers["x-request-id"] == "0192c3a4-0000-7000-8000-000000000001"
    r = client.get("/v1/autosync", headers=AUTH)
    assert len(r.headers["x-request-id"]) == 36


def test_cameras_and_snapshots(client: TestClient, service: ParkingService) -> None:
    service.store.save_plates("cam-mkr17-1", ["A000AA00"])
    items = client.get("/v1/cameras", headers=AUTH).json()["items"]
    assert [c["id"] for c in items] == ["cam-mkr17-1", "cam-soor2-1", "cam-mkr17-11b"]
    assert items[0]["last_ts"] is None and items[0]["plates_ts"] is not None
    assert client.get("/v1/cameras/cam-mkr17-1/plates", headers=AUTH).json()["plates"] == ["A000AA00"]
    assert client.get("/v1/cameras/cam-soor2-1/plate-details", headers=AUTH).json() == {"ts": 0, "details": []}
    r = client.get("/v1/cameras/cam-unknown/plates", headers=AUTH)
    assert r.status_code == 404 and r.json()["code"] == "camera_not_found"


def test_refresh_details_camera_down_is_502(client: TestClient, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr("parking.service.api_plates", lambda *a, **kw: (None, "камера недоступна"))
    r = client.post("/v1/cameras/cam-mkr17-1/plate-details/refresh", headers=AUTH)
    assert r.status_code == 502 and r.json()["code"] == "upstream_unavailable"


def test_lists_wrap_items(client: TestClient, service: ParkingService) -> None:
    service.store.upsert_deal({"deal_id": 999001, "stage_id": "C1:NEW", "category_id": 1, "status": "new"})
    service.store.add_request(999001, "cam-mkr17-1", "51", "add", "A000AA00", "", "1", "ok", "добавлен", "shadow")
    deals = client.get("/v1/deals?limit=5", headers=AUTH).json()["items"]
    assert deals[0]["deal_id"] == 999001 and deals[0]["won_attempt"] == 1
    assert client.get("/v1/deals?status=done", headers=AUTH).json() == {"items": []}
    assert len(client.get("/v1/operations", headers=AUTH).json()["items"]) == 1
    assert client.get("/v1/operations/stats", headers=AUTH).json() == {"total": 1, "ok": 1, "error": 0, "review": 0}
    assert client.get("/v1/log", headers=AUTH).status_code == 200
    r = client.get("/v1/deals?limit=0", headers=AUTH)
    assert r.status_code == 400 and r.json()["code"] == "validation_failed"


def test_deal_created_at_is_kept(client: TestClient, service: ParkingService) -> None:
    """Дата подачи заявки (created_at) сохраняется, отдаётся в API и не путается со временем чтения."""
    service.store.upsert_deal(
        {
            "deal_id": 999002,
            "stage_id": "C1:NEW",
            "category_id": 1,
            "status": "new",
            "created_at": 1750000000,
        }
    )
    row = client.get("/v1/deals?limit=5", headers=AUTH).json()["items"][0]
    assert row["created_at"] == 1750000000
    assert row["ts"] != row["created_at"]  # время чтения — «сейчас», не дата заявки
    # Повторное чтение без даты не затирает уже сохранённую (как ФИО/телефон)
    service.store.upsert_deal({"deal_id": 999002, "stage_id": "C1:NEW", "category_id": 1, "status": "new"})
    row2 = client.get("/v1/deals?limit=5", headers=AUTH).json()["items"][0]
    assert row2["created_at"] == 1750000000


def test_autosync_settings_and_controls(client: TestClient, service: ParkingService) -> None:
    st = client.patch("/v1/autosync", headers=AUTH, json={"interval": 120}).json()
    assert (st["dry_run"], st["interval"], st["running"]) == (True, 120, False)
    assert client.patch("/v1/autosync", headers=AUTH, json={"interval": 1}).status_code == 400
    assert client.patch("/v1/autosync", headers=AUTH, json={"mode": "live"}).status_code == 400
    service.store.set_halt("заявка 1: example")
    assert client.post("/v1/autosync/clear-halt", headers=AUTH).json()["halt_reason"] == ""
    assert client.post("/v1/autosync/stop", headers=AUTH).json()["running"] is False


def test_run_once_requires_key_and_is_idempotent(
    client: TestClient, service: ParkingService, monkeypatch: pytest.MonkeyPatch
) -> None:
    runs: list[tuple[int, str]] = []

    def fake_run(limit: int = 50, stage: str = "C1:NEW") -> dict[str, Any]:
        runs.append((limit, stage))
        return {"read": 0, "done": 0, "error": 0, "review": 0, "dry_run": True, "halted": ""}

    monkeypatch.setattr(service, "autosync_run_once", fake_run)
    assert client.post("/v1/autosync/runs", headers=AUTH).status_code == 400
    h = {**AUTH, "Idempotency-Key": "panel:autosync-run:example-1"}
    r1 = client.post("/v1/autosync/runs", headers=h, json={"limit": 50, "stage": "C1:NEW"})
    r2 = client.post("/v1/autosync/runs", headers=h, json={"limit": 50, "stage": "C1:NEW"})
    assert r1.status_code == r2.status_code == 200 and r1.json() == r2.json()
    assert r2.headers.get("idempotent-replayed") == "true"
    assert runs == [(50, "C1:NEW")], "повтор с тем же ключом не запускает цикл"
    r3 = client.post("/v1/autosync/runs", headers=h, json={"limit": 10})
    assert r3.status_code == 409 and r3.json()["code"] == "conflict"
    bad = client.post("/v1/autosync/runs", headers={**AUTH, "Idempotency-Key": "bad key"})
    assert bad.status_code == 400


def test_plate_operation_failure_is_saved_under_key(client: TestClient, monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[dict[str, Any]] = []

    def boom(**kw: Any) -> dict[str, Any]:
        calls.append(kw)
        raise RuntimeError("обрыв")

    monkeypatch.setattr(actions, "apply_op", boom)
    h = {**AUTH, "Idempotency-Key": "panel:plate-op:example-2"}
    body = {"camera_id": "cam-mkr17-1", "op": "add", "plate": "A000AA00"}
    with TestClient(client.app, raise_server_exceptions=False) as c:
        r1 = c.post("/v1/plate-operations", headers=h, json=body)
        r2 = c.post("/v1/plate-operations", headers=h, json=body)
    assert r1.status_code == r2.status_code == 500
    assert r2.json()["code"] == "internal" and len(calls) == 1, "исход неизвестен — без повтора по тому же ключу"


def test_plate_operation_passes_fields(client: TestClient, monkeypatch: pytest.MonkeyPatch) -> None:
    seen: dict[str, Any] = {}

    def fake(**kw: Any) -> dict[str, Any]:
        seen.update(kw)
        return {
            "ok": True,
            "result": "ok",
            "message": "добавлен",
            "plate": "A000AA00",
            "new_plate": "",
            "camera_id": kw["cam_id"],
        }

    monkeypatch.setattr(actions, "apply_op", fake)
    r = client.post(
        "/v1/plate-operations",
        headers={**AUTH, "Idempotency-Key": "panel:plate-op:example-3"},
        json={"camera_id": "cam-mkr17-1", "op": "add", "plate": "A000AA00", "place": "1"},
    )
    assert r.status_code == 200 and r.json()["ok"] is True
    assert (seen["mode"], seen["dry_run"], seen["place"]) == ("manual", False, "1")


def test_backups_files(client: TestClient, tmp_path: Path) -> None:
    d = tmp_path / "backups"
    d.mkdir()
    payload = json.dumps({"meta": {"created": "2026-11-02T00:15:00", "plates_total": 0}, "cameras": []}, indent=2)
    (d / "parking-backup-20261102-001500.json").write_bytes(payload.encode())
    items = client.get("/v1/backups", headers=AUTH).json()["items"]
    assert [i["file"] for i in items] == ["parking-backup-20261102-001500.json"]
    r = client.get("/v1/backups/parking-backup-20261102-001500.json", headers=AUTH)
    assert r.status_code == 200 and r.content == payload.encode(), "файл — байт в байт"
    assert client.get("/v1/backups/missing.json", headers=AUTH).status_code == 404
    assert client.get("/v1/backups/..%2Fparking.db", headers=AUTH).status_code in (400, 404)
    r = client.post(
        "/v1/backups/parking-backup-20261102-001500.json/restore",
        headers={**AUTH, "Idempotency-Key": "panel:backup-restore:example-4"},
        json={},
    )
    assert r.status_code == 200 and r.json()["dry_run"] is True
    st = client.patch("/v1/backup-settings", headers=AUTH, json={"time": "03:30", "keep": 5}).json()
    assert (st["time"], st["keep"]) == ("03:30", 5)
    assert client.get("/v1/import-files", headers=AUTH).json()["items"] == []


def test_sales_upstream_error_is_502(
    client: TestClient, service: ParkingService, monkeypatch: pytest.MonkeyPatch
) -> None:
    def fail(**kw: Any) -> dict[str, Any]:
        raise B24Error("bitrix-gateway недоступен (ConnectError)")

    monkeypatch.setattr(service, "sales_stats", fail)
    r = client.get("/v1/sales/stats?months=3", headers=AUTH)
    assert r.status_code == 502 and r.json()["code"] == "upstream_unavailable"
    assert client.get("/v1/sales/stats?months=-1", headers=AUTH).status_code == 400


def test_sales_stats_caching_and_refresh(service: ParkingService) -> None:
    cache_key = "sales_cache_0_1500"
    dummy_data = {
        "ok": True,
        "totals": {"amount": 262515.0, "count": 800, "services": 11},
        "cached_at": time.time(),
        "services": [],
    }
    service.store.set_setting(cache_key, json.dumps(dummy_data))

    # Fresh cache returns immediately
    res = service.sales_stats(months=0, refresh=False)
    assert res["from_cache"] is True
    assert res["totals"]["count"] == 800

    # Refresh with existing cache returns cached data immediately while starting background thread
    res2 = service.sales_stats(months=0, refresh=True)
    assert res2["from_cache"] is True
    assert res2["totals"]["count"] == 800
