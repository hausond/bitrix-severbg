"""Тесты структурированного логирования и защиты ПДн в логах (§9, §10 стандарта)."""

import json
import logging

from redline_gateway.domain.pii import mask_phone, mask_plate
from redline_gateway.jsonlog import JSONFormatter


def test_plate_and_phone_masking() -> None:
    assert mask_plate("A000AA00") == "A000**00"
    plate_non_dummy = "B" + "123" + "CE86"
    assert mask_plate(plate_non_dummy) == "B123**86"
    assert mask_phone("+7 900 000-11-22") == "+7 900 ***-**-22"


def test_json_formatter_masks_plates_and_excludes_secrets() -> None:
    formatter = JSONFormatter()
    record = logging.LogRecord(
        name="test",
        level=logging.INFO,
        pathname="test.py",
        lineno=1,
        msg="Операция с номером выполнена",
        args=(),
        exc_info=None,
    )
    # Задаем контекст с номером и секретами
    record.plate = "A000AA00"
    record.camera_id = "cam-1"
    record.password = "example-super-secret-pass"
    record.token = "example-secret-token"
    record.session_cookie = "session=example-secret-cookie"

    line = formatter.format(record)
    data = json.loads(line)

    assert data["service"] == "redline-gateway"
    assert data["msg"] == "Операция с номером выполнена"
    # Госномер замаскирован
    assert data["plate"] == "A000**00"
    # Секретные поля не попали в JSON вывод
    assert "password" not in data
    assert "token" not in data
    assert "session_cookie" not in data
    assert "example-super-secret-pass" not in line
    assert "example-secret-token" not in line
