"""Структурированное логирование в формате JSON (стандарт §10)."""

from __future__ import annotations

import io
import json
import logging
import sys
from datetime import UTC, datetime
from typing import Any

from redline_gateway import SERVICE, VERSION
from redline_gateway.domain.pii import mask_plate

# Разрешенные поля контекста для вывода в журнал
FIELDS = (
    "request_id",
    "caller",
    "method",
    "path",
    "status",
    "duration_ms",
    "camera_id",
    "operation",
    "plate",
    "group",
    "error_type",
    "error",
)


class JSONFormatter(logging.Formatter):
    """Форматирует записи логов в JSON по одной строке."""

    def format(self, record: logging.LogRecord) -> str:
        entry: dict[str, Any] = {
            "time": datetime.fromtimestamp(record.created, tz=UTC).isoformat(
                timespec="milliseconds"
            ),
            "level": record.levelname,
            "msg": record.getMessage(),
            "service": SERVICE,
            "version": VERSION,
        }
        for name in FIELDS:
            value = getattr(record, name, None)
            if value is not None:
                if name == "plate" and isinstance(value, str):
                    entry[name] = mask_plate(value)
                else:
                    entry[name] = value

        if record.exc_info and record.exc_info[0] is not None and "error_type" not in entry:
            entry["error_type"] = record.exc_info[0].__name__

        return json.dumps(entry, ensure_ascii=False, default=str)


def configure(level: str = "INFO") -> None:
    """Настраивает корневой логгер для вывода в stdout в формате JSON."""
    if isinstance(sys.stdout, io.TextIOWrapper):
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")

    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(JSONFormatter())

    root = logging.getLogger()
    root.handlers.clear()
    root.addHandler(handler)
    root.setLevel(getattr(logging, level.upper(), logging.INFO))

    # Отключаем дефолтные логи доступа uvicorn, чтобы избежать дублирования
    logging.getLogger("uvicorn.access").handlers.clear()
    logging.getLogger("uvicorn.access").propagate = False
