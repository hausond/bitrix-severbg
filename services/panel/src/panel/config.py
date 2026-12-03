"""Настройки сервиса panel из окружения (стандарт §8).

Секреты — только переменные окружения (или `.env` в корне сервиса при запуске из рабочей копии).
"""

from __future__ import annotations

import os
from pathlib import Path

from pydantic import Field, ValidationError, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

# Корень сервиса: src/panel/config.py → services/panel
SERVICE_ROOT = Path(__file__).resolve().parents[2]


class ConfigError(Exception):
    """Настройка неверна: сервис не стартует. Текст называет параметр, но не значение секрета."""


def load_env_file() -> None:
    """Загружает .env из каталога сервиса или корня репозитория, не перезаписывая заданные переменные."""
    candidates = [
        SERVICE_ROOT / ".env",
        SERVICE_ROOT.parent.parent / ".env",
        SERVICE_ROOT.parent / "parking" / ".env",
    ]
    for env_path in candidates:
        if env_path.is_file():
            try:
                for line in env_path.read_text(encoding="utf-8").splitlines():
                    line = line.strip()
                    if not line or line.startswith("#") or "=" not in line:
                        continue
                    key, val = line.split("=", 1)
                    key = key.strip()
                    val = val.strip().strip("'\"")
                    if key and key not in os.environ:
                        os.environ[key] = val
            except OSError:
                pass


class Settings(BaseSettings):
    model_config = SettingsConfigDict(extra="ignore", populate_by_name=True)

    host: str = Field(default="127.0.0.1", alias="PANEL_HOST")
    port: int = Field(default=8080, alias="PANEL_PORT", ge=1, le=65535)
    data_dir: Path = Field(default=SERVICE_ROOT / "data", alias="PANEL_DATA_DIR")
    db_path: Path | None = Field(default=None, alias="PANEL_DB_PATH")

    # Сервис парковок (parking: воронка 1, камеры, бэкапы)
    parking_url: str = Field(default="http://127.0.0.1:8081", alias="PANEL_PARKING_URL")
    parking_token: str = Field(default="", alias="PANEL_PARKING_TOKEN")
    parking_timeout: float = Field(default=30.0, alias="PANEL_PARKING_TIMEOUT", ge=1.0, le=300.0)

    # Сервис видеонаблюдения (video-access: воронка 5, IPEYE)
    video_access_url: str = Field(default="http://127.0.0.1:8082", alias="VIDEO_ACCESS_URL")
    video_access_token: str = Field(default="", alias="PANEL_VIDEO_ACCESS_TOKEN")
    video_access_timeout: float = Field(default=10.0, alias="PANEL_VIDEO_ACCESS_TIMEOUT", ge=1.0, le=120.0)

    # Платформа «КТО-ТАМ» (коды доступа, жильцы; панели подключены к ней по SIP — SIP не трогаем).
    # Пусто — раздел «КТО-ТАМ» недоступен.
    ktotam_url: str = Field(default="https://kto-tam.com", alias="PANEL_KTOTAM_URL")
    ktotam_login: str = Field(default="", alias="PANEL_KTOTAM_LOGIN")
    ktotam_password: str = Field(default="", alias="PANEL_KTOTAM_PASSWORD")
    ktotam_timeout: float = Field(default=30.0, alias="PANEL_KTOTAM_TIMEOUT", ge=1.0, le=120.0)

    # Сервис администрирования ПК (pc-admin). Токен пуст — раздел «Администрирование ПК» отвечает 503.
    pc_admin_url: str = Field(default="http://127.0.0.1:8087", alias="PANEL_PC_ADMIN_URL")
    pc_admin_token: str = Field(default="", alias="PANEL_PC_ADMIN_TOKEN")
    # Опрос одной машины по SSH занимает до срока соединения и команды (по умолчанию 5 + 30 с).
    pc_admin_timeout: float = Field(default=60.0, alias="PANEL_PC_ADMIN_TIMEOUT", ge=1.0, le=300.0)

    # Сервис бота (max-gateway): состояние домофонов, оповещения в MAX. Токен пуст — раздел «Bot» отвечает 503.
    bot_url: str = Field(default="http://127.0.0.1:8085", alias="PANEL_BOT_URL")
    bot_token: str = Field(default="", alias="PANEL_BOT_TOKEN")
    bot_timeout: float = Field(default=30.0, alias="PANEL_BOT_TIMEOUT", ge=1.0, le=300.0)

    # Доступ и пользователи
    allowed_ips: str = Field(default="", alias="ALLOWED_IPS")
    admin_login: str = Field(default="admin", alias="PANEL_ADMIN_LOGIN")
    admin_password: str = Field(default="", alias="PANEL_ADMIN_PASSWORD")
    operator_login: str = Field(default="operator", alias="PANEL_OPERATOR_LOGIN")
    operator_password: str = Field(default="", alias="PANEL_OPERATOR_PASSWORD")
    session_ttl_hours: int = Field(default=8, alias="PANEL_SESSION_TTL_HOURS", ge=1, le=720)

    # Каталоги домофонии
    intercom_enabled: bool = Field(default=False, alias="INTERCOM_ENABLED")
    intercom_logs_dir: Path = Field(default=SERVICE_ROOT / "intercom-logs", alias="PANEL_INTERCOM_LOGS_DIR")

    # Сетевая шара (SMB) для автобекапов домофонов Beward. Пусто — выгрузка в шару недоступна.
    # Пример: \\11.100.0.250\techSB\BackUp\beward_backup → host=11.100.0.250, share=techSB,
    # smb_path=BackUp/beward_backup. Пароль — секрет: только .env, наружу не отдаётся.
    smb_host: str = Field(default="", alias="INTERCOM_SMB_HOST")
    smb_share: str = Field(default="", alias="INTERCOM_SMB_SHARE")
    smb_path: str = Field(default="", alias="INTERCOM_SMB_PATH")
    smb_user: str = Field(default="", alias="INTERCOM_SMB_USER")
    smb_password: str = Field(default="", alias="INTERCOM_SMB_PASSWORD")
    smb_domain: str = Field(default="", alias="INTERCOM_SMB_DOMAIN")
    smb_port: int = Field(default=445, alias="INTERCOM_SMB_PORT", ge=1, le=65535)
    smb_timeout: float = Field(default=30.0, alias="INTERCOM_SMB_TIMEOUT", ge=1.0, le=300.0)

    log_level: str = Field(default="info", alias="PANEL_LOG_LEVEL")

    # Версия сборки: тег/номер сборки и дата. Задаются при сборке образа (ARG/ENV),
    # показываются в шапке UI и в /v1/status.
    build_version: str = Field(default="dev", alias="PANEL_BUILD_VERSION")
    build_date: str = Field(default="", alias="PANEL_BUILD_DATE")

    # Баннер окружения в шапке UI (например «ТЕСТОВАЯ ПАНЕЛЬ»); пусто — баннера нет.
    env_banner: str = Field(default="", alias="PANEL_ENV_BANNER")

    @field_validator("log_level")
    @classmethod
    def _level(cls, v: str) -> str:
        v = v.strip().lower()
        if v not in ("debug", "info", "warning", "error"):
            raise ValueError("ожидается debug, info, warning или error")
        return v

    @property
    def database(self) -> Path:
        return self.db_path or self.data_dir / "panel.db"


def load_settings() -> Settings:
    """Читает .env и инициализирует валидированные настройки."""
    load_env_file()
    # Обратная совместимость с короткими именами переменных
    env_fallbacks = [
        ("PANEL_HOST", "HOST"),
        ("PANEL_PORT", "PORT"),
        ("PANEL_DATA_DIR", "DATA_DIR"),
        ("PANEL_DB_PATH", "DB_PATH"),
        ("PANEL_PARKING_URL", "PARKING_URL"),
        ("PANEL_PARKING_TOKEN", "PARKING_TOKEN_PANEL"),
        ("PANEL_VIDEO_ACCESS_TOKEN", "VIDEO_ACCESS_TOKEN_PANEL"),
        ("PANEL_ADMIN_LOGIN", "ADMIN_LOGIN"),
        ("PANEL_ADMIN_PASSWORD", "ADMIN_PASSWORD"),
        ("PANEL_OPERATOR_LOGIN", "OPERATOR_LOGIN"),
        ("PANEL_OPERATOR_PASSWORD", "OPERATOR_PASSWORD"),
        ("PANEL_INTERCOM_ENABLED", "INTERCOM_ENABLED"),
    ]
    for target, src in env_fallbacks:
        if target not in os.environ and src in os.environ:
            os.environ[target] = os.environ[src]

    try:
        return Settings()
    except ValidationError as exc:
        names = ", ".join(str(e["loc"][0]) if e.get("loc") else "?" for e in exc.errors(include_input=False))
        raise ConfigError(f"неверные настройки панели: {names}") from None
