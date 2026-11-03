"""Настройки сервиса parking из окружения (стандарт §8).

Секреты — только переменные окружения (или `.env` в корне сервиса при запуске из рабочей копии).
Переменные прежних парковок без префикса (`B24_TRANSPORT`, `REDLINE_TRANSPORT`, `CAMERA_*`,
`B24_WEBHOOK_URL`, `B24_WRITE_WHITELIST`, `PARKING_BITRIX_GW_*`, `PARKING_REDLINE_GW_*`) читают адаптеры
и проверяет check_startup (адаптеры — без изменений с 10.7a).
"""

from __future__ import annotations

import os
from collections.abc import Mapping
from pathlib import Path

from pydantic import Field, ValidationError, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

from parking.adapters.cameras import load_env_file

# Корень сервиса при запуске из рабочей копии (src/parking/config.py → services/parking).
# В образе пакет установлен в .venv, и каталоги задаёт ENV Dockerfile.
SERVICE_ROOT = Path(__file__).resolve().parents[2]

TOKEN_PREFIX = "PARKING_TOKEN_"  # noqa: S105 — префикс имени переменной, не секрет


class ConfigError(Exception):
    """Настройка неверна: сервис не стартует. Текст называет параметр, но не значение секрета."""


class Settings(BaseSettings):
    model_config = SettingsConfigDict(extra="ignore", populate_by_name=True)

    host: str = Field(default="127.0.0.1", alias="PARKING_HOST")
    port: int = Field(default=8081, alias="PARKING_PORT", ge=1, le=65535)
    data_dir: Path = Field(default=SERVICE_ROOT / "data", alias="PARKING_DATA_DIR")
    db_path: Path | None = Field(default=None, alias="PARKING_DB_PATH")
    # Пауза монитора камер и тихого обновления заявок, с.
    monitor_interval: int = Field(default=60, alias="PARKING_MONITOR_INTERVAL", ge=10, le=3600)
    # Запуск в безопасном теневом режиме (принудительный dry-run).
    dry_run: bool = Field(default=True, alias="PARKING_DRY_RUN")
    # Читать номера при каждой проверке камер (как --with-plates у прежней панели): лишние входы в камеры.
    check_with_plates: bool = Field(default=False, alias="PARKING_CHECK_WITH_PLATES")
    # Запускать монитор камер и расписание бэкапов вместе с API (для проверок — false).
    background: bool = Field(default=True, alias="PARKING_BACKGROUND")
    log_level: str = Field(default="info", alias="PARKING_LOG_LEVEL")

    @field_validator("log_level")
    @classmethod
    def _level(cls, v: str) -> str:
        v = v.strip().lower()
        if v not in ("debug", "info", "warning", "error"):
            raise ValueError("ожидается debug, info, warning или error")
        return v

    @property
    def database(self) -> Path:
        return self.db_path or self.data_dir / "parking.db"


def caller_tokens(environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """Токены вызывающих: PARKING_TOKEN_<CALLER> → {"panel": "..."} (имя — в нижнем регистре, `_` → `-`)."""
    env = os.environ if environ is None else environ
    out: dict[str, str] = {}
    for key, val in env.items():
        if key.startswith(TOKEN_PREFIX) and val.strip():
            out[key[len(TOKEN_PREFIX) :].strip().lower().replace("_", "-")] = val.strip()
    return out


def load_settings() -> Settings:
    """Читает .env (не перезаписывая окружение) и проверяет настройки. Ошибка — ConfigError."""
    load_env_file()
    try:
        return Settings()
    except ValidationError as exc:
        names = ", ".join(str(e["loc"][0]) if e.get("loc") else "?" for e in exc.errors(include_input=False))
        raise ConfigError(f"неверные настройки: {names}") from None


def default_dir(env: str, name: str) -> str:
    """Каталог из переменной окружения или <корень сервиса>/<name> (бэкапы, файлы импорта)."""
    return os.environ.get(env, "").strip() or str(SERVICE_ROOT / name)
