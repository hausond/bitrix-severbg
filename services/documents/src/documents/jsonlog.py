"""Журнал: JSON в stdout, одна запись на строку.

Пишутся только поля из белого списка; трассировки исключений не пишутся никогда
(в них могут оказаться фрагменты документа) — только тип исключения (error_type).
"""

import io
import json
import logging
import sys
import threading
from datetime import UTC, datetime
from types import TracebackType

from documents import SERVICE, VERSION

# Поля записи, кроме обязательных: значения — идентификаторы, коды и числа, без ПДн.
FIELDS = (
    "request_id",
    "method",
    "path",
    "status",
    "duration_ms",
    "caller",
    "engine",
    "engines",
    "callers",
    "error_type",
    "error",
    "addr",
)


class JSONFormatter(logging.Formatter):
    def format(self, record: logging.LogRecord) -> str:
        entry: dict[str, object] = {
            "time": datetime.fromtimestamp(record.created, tz=UTC).isoformat(
                timespec="milliseconds"
            ),
            "level": record.levelname,
            "msg": record.getMessage(),
            "service": SERVICE,
            "version": VERSION,
        }
        for name in FIELDS:
            value = record.__dict__.get(name)
            if value is not None:
                entry[name] = value
        if record.exc_info and record.exc_info[0] is not None and "error_type" not in entry:
            entry["error_type"] = record.exc_info[0].__name__
        return json.dumps(entry, ensure_ascii=False, default=str)


def configure(level: str) -> None:
    """Корневой журнал в stdout (JSON); журналы uvicorn — туда же, без журнала доступа."""
    # Консоль Windows по умолчанию не в UTF-8 — журнал пишется в UTF-8 всегда.
    if isinstance(sys.stdout, io.TextIOWrapper):
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    handler = logging.StreamHandler(sys.stdout)
    handler.setFormatter(JSONFormatter())
    root = logging.getLogger()
    root.handlers[:] = [handler]
    root.setLevel(level.upper())
    # Уровень — у своих логгеров, не только у корня: PaddleX при создании моделей
    # поднимает уровень корня до WARNING, и записи сервиса пропали бы.
    logging.getLogger("documents").setLevel(level.upper())
    for name in ("uvicorn", "uvicorn.error", "uvicorn.access"):
        lg = logging.getLogger(name)
        lg.handlers[:] = []
        lg.propagate = True
    logging.getLogger("uvicorn").setLevel(level.upper())
    logging.getLogger("uvicorn.access").disabled = True
    # Клиентские библиотеки пишут URL с query — в журнал сервиса не нужны.
    for name in ("httpx", "httpcore"):
        logging.getLogger(name).setLevel(logging.WARNING)
    sys.excepthook = _excepthook
    threading.excepthook = _thread_excepthook


def _excepthook(
    exc_type: type[BaseException], _exc: BaseException, _tb: TracebackType | None
) -> None:
    logging.getLogger("documents").error(
        "необработанное исключение", extra={"error_type": exc_type.__name__}
    )


def _thread_excepthook(args: threading.ExceptHookArgs) -> None:
    logging.getLogger("documents").error(
        "необработанное исключение в потоке", extra={"error_type": args.exc_type.__name__}
    )
