"""X-Request-ID: принять входящий UUID или создать UUIDv7."""

import os
import time
import uuid

HEADER = "x-request-id"


def new() -> str:
    """UUIDv7 (RFC 9562): 48 бит времени в мс, версия 7, вариант RFC, остальное — случайно."""
    ms = time.time_ns() // 1_000_000
    rand = int.from_bytes(os.urandom(10), "big")
    value = (ms & ((1 << 48) - 1)) << 80
    value |= 0x7 << 76
    value |= (rand >> 68) << 64  # 12 бит rand_a
    value |= 0b10 << 62
    value |= rand & ((1 << 62) - 1)  # 62 бита rand_b
    return str(uuid.UUID(int=value))


def valid(value: str | None) -> bool:
    if value is None or len(value) != 36:
        return False
    try:
        uuid.UUID(value)
    except ValueError:
        return False
    return True
