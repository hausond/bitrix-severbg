"""Маскирование персональных данных (госномера, телефоны) для логов."""

import re

# Буквы, используемые в российских госномерах (латиница и кириллица)
_PLATE_LETTERS = "ABEKMHOPCTYXАВЕКМНОРСТУХ"
_PLATE_RE = re.compile(
    rf"^([{_PLATE_LETTERS}])(\d{{3}})([{_PLATE_LETTERS}]{{2}})(\d{{2,3}})$",
    re.IGNORECASE,
)


def mask_plate(plate: str) -> str:
    """Маскирует госномер для вывода в журнал (A000AA00 -> A000**00)."""
    if not plate:
        return ""
    p = plate.strip().upper()
    m = _PLATE_RE.match(p)
    if m:
        return f"{m.group(1)}{m.group(2)}**{m.group(4)}"
    if len(p) <= 4:
        return p[:1] + "**"
    return p[:3] + "**" + p[-2:]


def mask_phone(phone: str) -> str:
    """Маскирует номер телефона (+7 900 000-11-22 -> +7 900 ***-**-22)."""
    digits = re.sub(r"\D", "", phone)
    if len(digits) >= 10:
        return f"+{digits[:-10]} {digits[-10:-7]} ***-**-{digits[-2:]}".strip()
    return "***"
