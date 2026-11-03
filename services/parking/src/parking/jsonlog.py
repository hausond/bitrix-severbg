"""
jsonlog.py — структурированное JSON-логирование, генерация UUIDv7 и фильтр маскирования ПДн.
(Шаг 7 миграции к целевой архитектуре, docs/engineering-standards.md §9, §10).
"""

from __future__ import annotations

import contextvars
import datetime
import json
import logging
import re
import secrets
import sys
import time
import uuid
from typing import Any, TextIO

SERVICE_NAME = "parking"
SERVICE_VERSION = "1.0.0"

# Контекстная переменная для сквозной передачи request_id между вызовами в потоке
_CURRENT_REQUEST_ID: contextvars.ContextVar[str] = contextvars.ContextVar("current_request_id", default="")


def set_current_request_id(req_id: str) -> None:
    """Устанавливает request_id для текущего контекста выполнения."""
    _CURRENT_REQUEST_ID.set(req_id)


def get_current_request_id() -> str:
    """Возвращает request_id текущего контекста или пустую строку."""
    return _CURRENT_REQUEST_ID.get() or ""


def generate_uuidv7() -> str:
    """Генерирует криптографически стойкий UUID версии 7 по стандарту RFC 9562.

    Структура 128 бит:
    - 48 бит: Unix timestamp в миллисекундах (монотонное время);
    - 4 бита: версия 7 (0b0111);
    - 12 бит: псевдослучайные данные (rand_a);
    - 2 бита: вариант RFC 4122 (0b10);
    - 62 бита: псевдослучайные данные (rand_b).
    """
    ts_ms = int(time.time() * 1000) & 0xFFFFFFFFFFFF
    rand_a = secrets.randbits(12)
    rand_b = secrets.randbits(62)
    uuid_int = (ts_ms << 80) | (0x7 << 76) | (rand_a << 64) | (0x2 << 62) | rand_b
    return str(uuid.UUID(int=uuid_int))


# Регулярные выражения для фильтрации персональных данных (ПДн) и секретов
_RE_B24_TOKEN = re.compile(r"(/rest/\d+/)[a-zA-Z0-9_-]+(/?)")
_RE_EMAIL = re.compile(r"\b([a-zA-Z0-9_.+-])[a-zA-Z0-9_.+-]*@([a-zA-Z0-9-]+\.[a-zA-Z0-9-.]+)\b")
_RE_PHONE = re.compile(r"(?:\+?7|8)[\s\-\(]*(\d{3})[\s\-\)]*(\d{3})[\s\-]*(\d{2})[\s\-]*(\d{2})")
_RE_PLATE = re.compile(r"\b([ABEKMHOPCTYXАВЕКМНОРСТУХ]\d{3})([ABEKMHOPCTYXАВЕКМНОРСТУХ]{2})(\d{2,3})\b")


def mask_text(text: str) -> str:
    """Автоматически маскирует персональные данные (ПДн) и секретные токены в произвольном тексте:

    - Токены вебхуков: /rest/1/secret/ -> /rest/1/***/
    - E-mail адреса: resident@example.com -> r***@example.com
    - Телефоны: +7 900 000-12-34 -> +7 999 *** ** 67
    - Госномера РФ: A000AA00 -> A123**77
    """
    if not text:
        return ""
    s = str(text)
    s = _RE_B24_TOKEN.sub(r"\1***\2", s)
    s = _RE_EMAIL.sub(r"\1***@\2", s)
    s = _RE_PHONE.sub(r"+7 \1 *** ** \4", s)
    s = _RE_PLATE.sub(r"\1**\3", s)
    return s


def mask_pii_value(val: Any) -> Any:
    """Рекурсивно маскирует ПДн в строках, словарях и списках."""
    if isinstance(val, str):
        return mask_text(val)
    if isinstance(val, dict):
        masked_dict = {}
        for k, v in val.items():
            k_lower = str(k).lower()
            if any(term in k_lower for term in ("password", "token", "secret", "cookie")):
                masked_dict[k] = "***"
            elif any(term in k_lower for term in ("phone", "tel")):
                masked_dict[k] = mask_text(str(v))
            elif any(term in k_lower for term in ("plate", "carnum", "car_no")):
                masked_dict[k] = mask_text(str(v))
            elif any(term in k_lower for term in ("fio", "owner")):
                masked_dict[k] = mask_text(str(v))
            else:
                masked_dict[k] = mask_pii_value(v)
        return masked_dict
    if isinstance(val, (list, tuple)):
        return [mask_pii_value(x) for x in val]
    return val


def format_log_entry(
    level: str,
    msg: str,
    service: str = SERVICE_NAME,
    version: str = SERVICE_VERSION,
    subsystem: str = "app",
    request_id: str | None = None,
    **kwargs: Any,
) -> dict[str, Any]:
    """Формирует каноническую структуру JSON-лога по стандарту docs/engineering-standards.md §10.1."""
    req_id = request_id or get_current_request_id() or None
    lvl = level.upper()

    entry: dict[str, Any] = {
        "time": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "level": lvl,
        "service": service,
        "version": version,
        "subsystem": subsystem,
        "msg": mask_text(msg),
    }

    if req_id:
        entry["request_id"] = req_id

    for k, v in kwargs.items():
        if v is not None:
            entry[k] = mask_pii_value(v)

    return entry


def log_event(
    level: str,
    msg: str,
    service: str = SERVICE_NAME,
    version: str = SERVICE_VERSION,
    subsystem: str = "app",
    request_id: str | None = None,
    stream: TextIO | None = None,
    **kwargs: Any,
) -> dict[str, Any]:
    """Форматирует событие в JSON и выводит одну строку в stdout (или переданный stream)."""
    entry = format_log_entry(
        level=level,
        msg=msg,
        service=service,
        version=version,
        subsystem=subsystem,
        request_id=request_id,
        **kwargs,
    )
    out_stream = stream or sys.stdout
    try:
        json_line = json.dumps(entry, ensure_ascii=False)
        out_stream.write(json_line + "\n")
        out_stream.flush()
    except Exception:
        pass
    return entry


class StructuredLogger:
    """Удобная обертка для структурированного логирования внутри конкретной подсистемы."""

    def __init__(self, subsystem: str, service: str = SERVICE_NAME) -> None:
        self.subsystem = subsystem
        self.service = service

    def debug(self, msg: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        return log_event("DEBUG", msg, self.service, SERVICE_VERSION, self.subsystem, request_id, **kwargs)

    def info(self, msg: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        return log_event("INFO", msg, self.service, SERVICE_VERSION, self.subsystem, request_id, **kwargs)

    def warn(self, msg: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        return log_event("WARN", msg, self.service, SERVICE_VERSION, self.subsystem, request_id, **kwargs)

    def warning(self, msg: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        return self.warn(msg, request_id, **kwargs)

    def error(self, msg: str, request_id: str | None = None, **kwargs: Any) -> dict[str, Any]:
        return log_event("ERROR", msg, self.service, SERVICE_VERSION, self.subsystem, request_id, **kwargs)


class JsonHandler(logging.Handler):
    """Записи стандартного logging (uvicorn, библиотеки) — в тот же JSON-формат stdout."""

    _LEVELS = {"WARNING": "WARN", "CRITICAL": "ERROR"}

    def emit(self, record: logging.LogRecord) -> None:
        try:
            log_event(self._LEVELS.get(record.levelname, record.levelname), record.getMessage(),
                      subsystem=record.name)
        except Exception:  # noqa: BLE001
            self.handleError(record)


def setup_logging(level: str = "info") -> None:
    """Корневой логгер и логгеры uvicorn пишут JSON (стандарт §10.1)."""
    handler = JsonHandler()
    root = logging.getLogger()
    root.handlers[:] = [handler]
    root.setLevel(level.upper())
    for name in ("uvicorn", "uvicorn.error", "uvicorn.access"):
        lg = logging.getLogger(name)
        lg.handlers[:] = []
        lg.propagate = True
