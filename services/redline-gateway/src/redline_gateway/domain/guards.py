"""Защита от непреднамеренной записи в камеры Redline (§7 стандарта)."""

from __future__ import annotations

import re
from typing import Literal

from redline_gateway.domain.pii import mask_plate

WriteMode = Literal["off", "test_plates", "all"]

# Шаблон выдуманного тестового номера: цифровая часть строго 000
_DUMMY_PLATE_RE = re.compile(
    r"^[ABEKMHOPCTYXАВЕКМНОРСТУХ]000[ABEKMHOPCTYXАВЕКМНОРСТУХ]{2}\d{2,3}$",
    re.IGNORECASE,
)


def normalize_plate(plate: str) -> str:
    """Приводит госномер к верхнему регистру без пробелов."""
    return re.sub(r"\s+", "", (plate or "").strip().upper())


def validate_test_plates(plates: list[str]) -> list[str]:
    """Проверяет список тестовых номеров: допустимы ТОЛЬКО выдуманные номера с цифрами 000.

    При обнаружении любого реального номера или номера не формата 000 выбрасывает ValueError,
    что предотвращает старт сервиса с некорректной конфигурацией.
    """
    normalized = []
    for raw in plates:
        p = normalize_plate(raw)
        if not p:
            continue
        if not _DUMMY_PLATE_RE.match(p):
            msg = (
                f"Тестовый номер '{p}' недопустим: разрешены только "
                "выдуманные номера с цифрами 000 (например A000AA00)"
            )
            raise ValueError(msg)
        normalized.append(p)
    return normalized


def check_write_allowed(mode: str, plate: str, test_plates: set[str]) -> tuple[bool, str]:
    """Проверяет, разрешена ли мутирующая операция с указанным номером.

    Возвращает (разрешено, причина_отказа).
    """
    p = normalize_plate(plate)
    if mode == "off":
        return False, "запись в камеры запрещена: режим REDLINE_GW_WRITE_MODE=off"

    if mode == "test_plates":
        if p not in test_plates:
            msg = (
                f"запись номера {mask_plate(p)} запрещена: "
                "номер не входит в тестовый список REDLINE_GW_TEST_PLATES"
            )
            return False, msg
        return True, ""

    if mode == "all":
        return True, ""

    return False, f"неизвестный режим записи REDLINE_GW_WRITE_MODE='{mode}'"
