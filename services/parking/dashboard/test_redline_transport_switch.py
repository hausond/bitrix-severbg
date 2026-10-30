"""Тесты переключателя транспорта камер Redline (REDLINE_TRANSPORT=direct|gateway)."""

from __future__ import annotations

import json
import os
from unittest.mock import MagicMock, patch

from actions import apply_op
from cameras import api_plates, api_plates_details
from parking_backup import make_backup
from redline_gateway_adapter import is_gateway_mode


def test_default_transport_mode() -> None:
    with patch.dict(os.environ, {}, clear=True):
        assert not is_gateway_mode()


def test_gateway_transport_mode_flag() -> None:
    with patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}):
        assert is_gateway_mode()

    with patch.dict(os.environ, {"REDLINE_TRANSPORT": "direct"}):
        assert not is_gateway_mode()


def test_api_plates_routes_via_gateway() -> None:
    mock_plates = ["A000AA00", "B000BB00"]

    with (
        patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}),
        patch("redline_gateway_adapter.gateway_api_plates", return_value=(mock_plates, "")) as mock_gw,
    ):
        plates, err = api_plates("192.0.2.18", 80, 1, "admin", "example-pass", camera_id="cam-mkr17-1")
        assert err == ""
        assert plates == mock_plates
        mock_gw.assert_called_once_with("cam-mkr17-1", 1)


def test_api_plates_details_routes_via_gateway() -> None:
    mock_details = [{
        "Id": "A000AA00",
        "Owner": "Тест Т.Т.",
        "Phone": "+7 900 000-11-22",
        "PlateColor": 0,
        "Color": "Синий",
        "GrpId": 1,
        "CarType": "",
        "CarBrand": "",
        "Remark": "",
    }]

    with (
        patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}),
        patch("redline_gateway_adapter.gateway_api_plates_details", return_value=(mock_details, "")) as mock_gw,
    ):
        details, err = api_plates_details(
            "192.0.2.18", 80, 1, ["A000AA00"], "admin", "example-pass", camera_id="cam-mkr17-1"
        )
        assert err == ""
        assert details == mock_details
        mock_gw.assert_called_once_with("cam-mkr17-1", 1, ["A000AA00"])


def test_apply_op_add_routes_via_gateway() -> None:
    gw_result = {
        "ok": True,
        "result": "ok",
        "message": "добавлен A000AA00",
        "plate": "A000AA00",
        "new_plate": "",
        "camera_id": "cam-mkr17-1",
    }

    with (
        patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}),
        patch("redline_gateway_adapter.gateway_apply_op", return_value=gw_result) as mock_op,
    ):
        res = apply_op(
            cam_id="cam-mkr17-1",
            op="add",
            plate="A000AA00",
            place="12",
            owner="Тест",
            phone="+7 900 000-11-22",
            deal_id="8671",
        )
        assert res["ok"] is True
        assert res["result"] == "ok"
        assert "добавлен" in res["message"]
        mock_op.assert_called_once()
        _args, kwargs = mock_op.call_args
        assert kwargs["cam_id"] == "cam-mkr17-1"
        assert kwargs["op"] == "add"
        assert kwargs["plate"] == "A000AA00"
        assert kwargs["deal_id"] == "8671"


def test_apply_op_dry_run_does_not_call_gateway() -> None:
    with (
        patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}),
        patch("redline_gateway_adapter.gateway_apply_op") as mock_op,
    ):
        res = apply_op(
            cam_id="cam-mkr17-1",
            op="add",
            plate="A000AA00",
            dry_run=True,
        )
        assert res["ok"] is True
        assert "[теневой]" in res["message"]
        mock_op.assert_not_called()


def test_make_backup_routes_via_gateway(tmp_path) -> None:
    store = MagicMock()
    store.get_setting.return_value = str(tmp_path)

    mock_plates = ["A000AA00"]
    mock_details = [{
        "Id": "A000AA00",
        "Owner": "Тест",
        "Phone": "+7 900 000-11-22",
        "PlateColor": 0,
        "Color": "Синий",
        "GrpId": 1,
        "CarType": "",
        "CarBrand": "",
        "Remark": "",
    }]

    with (
        patch.dict(os.environ, {"REDLINE_TRANSPORT": "gateway"}),
        patch("redline_gateway_adapter.gateway_api_plates", return_value=(mock_plates, "")),
        patch("redline_gateway_adapter.gateway_api_plates_details", return_value=(mock_details, "")),
    ):
        res = make_backup(store, out_dir=str(tmp_path))
        assert res["ok"] is True
        assert res["cameras_ok"] > 0
        with open(res["file"], encoding="utf-8") as fh:
            data = json.load(fh)
            assert len(data["cameras"]) > 0
            for cam in data["cameras"]:
                assert cam["ok"] is True
                assert cam["plates"] == mock_plates
                assert len(cam["details"]) == 1
