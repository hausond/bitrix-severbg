"""Конфигурация сервиса redline-gateway из переменных окружения и cameras.yaml."""

from __future__ import annotations

import os
from collections.abc import Mapping
from pathlib import Path
from typing import Annotated, Any

import yaml
from pydantic import BaseModel, Field, field_validator
from pydantic_settings import BaseSettings, NoDecode, SettingsConfigDict

from redline_gateway.domain.guards import validate_test_plates

ENV_PREFIX = "REDLINE_GW_"
TOKEN_PREFIX = ENV_PREFIX + "TOKEN_"


class ConfigError(Exception):
    """Ошибка конфигурации шлюза (без вывода значений секретов)."""


class CameraConfig(BaseModel):
    """Конфигурация одной камеры из cameras.yaml."""

    id: str
    name: str
    park: str
    addr: str
    host: str
    port: int = 80
    group: int = 1
    user_env: str = ""
    pass_env: str = ""


class Settings(BaseSettings):
    """Настройки сервиса redline-gateway."""

    model_config = SettingsConfigDict(env_prefix=ENV_PREFIX, extra="ignore")

    host: str = "127.0.0.1"
    port: int = Field(default=8086, ge=1, le=65535)
    cameras_path: Path = Path("cameras.yaml")
    db_path: Path = Path("data/redline_gateway.db")

    camera_user: str = "admin"
    camera_password: str = ""

    write_mode: str = "off"
    test_plates: Annotated[list[str], NoDecode] = Field(default_factory=list)

    log_level: str = "INFO"
    request_timeout: float = Field(default=10.0, gt=0)
    connect_timeout: float = Field(default=3.0, gt=0)
    block_remain_time: float = Field(default=180.0, gt=0)

    @field_validator("write_mode")
    @classmethod
    def _validate_write_mode(cls, v: str) -> str:
        mode = v.strip().lower()
        if mode not in ("off", "test_plates", "all"):
            raise ValueError(f"Недопустимый режим записи: '{v}'. Допустимы: off, test_plates, all")
        return mode

    @field_validator("test_plates", mode="before")
    @classmethod
    def _parse_test_plates(cls, v: Any) -> list[str]:
        if isinstance(v, str):
            parts = [p.strip().strip("[]'\"") for p in v.split(",") if p.strip().strip("[]'\"")]
            return parts
        if isinstance(v, list):
            cleaned: list[str] = []
            for p in v:
                s = str(p).strip().strip("[]'\"")
                if s:
                    cleaned.append(s)
            return cleaned
        return []

    def validate_startup(self) -> None:
        """Проверка конфигурации перед стартом сервиса."""
        if self.write_mode == "test_plates" and not self.test_plates:
            raise ConfigError("REDLINE_GW_WRITE_MODE='test_plates', но REDLINE_GW_TEST_PLATES пуст")

        if self.test_plates:
            try:
                self.test_plates = validate_test_plates(self.test_plates)
            except ValueError as exc:
                raise ConfigError(str(exc)) from exc

        if self.write_mode == "all":
            from redline_gateway.deployrole import load_deploy_role

            role_res = load_deploy_role()
            if not role_res.allows_live_all:
                msg = (
                    f"Режим записи REDLINE_GW_WRITE_MODE='all' разрешён только на машине "
                    f"с ролью reference или production (текущая роль: {role_res.role})"
                )
                raise ConfigError(msg)


def load_caller_tokens(environ: Mapping[str, str] | None = None) -> dict[str, str]:
    """Загружает токены вызывающих сервисов (REDLINE_GW_TOKEN_<CALLER>=<token>)."""
    env = os.environ if environ is None else environ
    tokens: dict[str, str] = {}
    for key, val in env.items():
        if key.startswith(TOKEN_PREFIX) and val.strip():
            caller = key[len(TOKEN_PREFIX) :].strip().upper()
            if caller:
                tokens[caller] = val.strip()
    return tokens


def load_cameras_file(path: Path) -> list[CameraConfig]:
    """Читает список камер из YAML-файла."""
    target_path = path
    if not target_path.is_file():
        # Если cameras.yaml не найден, проверяем cameras.example.yaml
        alt_path = target_path.parent / "cameras.example.yaml"
        if alt_path.is_file():
            target_path = alt_path
        else:
            return []

    try:
        with target_path.open(encoding="utf-8") as fh:
            raw = yaml.safe_load(fh)
    except Exception as exc:
        raise ConfigError(f"Ошибка чтения файла камер {target_path}: {exc}") from exc

    if not isinstance(raw, dict) or "cameras" not in raw:
        return []

    items = []
    for item in raw.get("cameras", []):
        try:
            items.append(CameraConfig(**item))
        except Exception as exc:
            raise ConfigError(f"Ошибка валидации камеры в {target_path}: {exc}") from exc
    return items
