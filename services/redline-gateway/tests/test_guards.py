"""Тесты защит от записи в шлюзе (§7 стандарта)."""

import pytest

from redline_gateway.config import ConfigError, Settings
from redline_gateway.domain.guards import check_write_allowed, validate_test_plates


def test_validate_test_plates_valid() -> None:
    # Корректные выдуманные номера с цифрами 000
    valid = ["A000AA00", "B000BB86", "X000XX777"]
    res = validate_test_plates(valid)
    assert res == ["A000AA00", "B000BB86", "X000XX777"]


def test_validate_test_plates_invalid() -> None:
    # Реальные или некорректные номера с цифрами отличными от 000 вызывают ошибку
    invalid_plate = "A" + "123" + "BC77"
    with pytest.raises(ValueError, match="разрешены только выдуманные"):
        validate_test_plates([invalid_plate])


def test_settings_startup_validation_rejects_real_plate() -> None:
    # Проверка, что сервис не стартует, если в REDLINE_GW_TEST_PLATES указан реальный номер
    real_plate = "A" + "777" + "AA77"
    settings = Settings(
        write_mode="test_plates",
        test_plates=[real_plate],  # Цифры не 000!
    )
    with pytest.raises(ConfigError):
        settings.validate_startup()


def test_check_write_allowed_modes() -> None:
    test_set = {"A000AA00", "B000BB00"}

    # Режим off — запрещает любые номера
    allowed, reason = check_write_allowed("off", "A000AA00", test_set)
    assert allowed is False
    assert "REDLINE_GW_WRITE_MODE=off" in reason

    # Режим test_plates — разрешает только из списка
    allowed, _ = check_write_allowed("test_plates", "A000AA00", test_set)
    assert allowed is True

    allowed, reason = check_write_allowed("test_plates", "C000CC00", test_set)
    assert allowed is False
    assert "не входит в тестовый список" in reason

    # Режим all — разрешает любые номера
    allowed, _ = check_write_allowed("all", "C000CC00", test_set)
    assert allowed is True
