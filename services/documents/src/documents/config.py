"""Конфиг из переменных окружения DOCUMENTS_* (pydantic-settings) и токены вызывающих."""

import re
from collections.abc import Mapping
from pathlib import Path
from typing import Annotated

from pydantic import Field, ValidationError, field_validator
from pydantic_settings import BaseSettings, NoDecode, SettingsConfigDict

from documents.domain.params import MAX_PAGES, Engine, Prep

ENV_PREFIX = "DOCUMENTS_"
TOKEN_PREFIX = ENV_PREFIX + "TOKEN_"
_CALLER_RE = re.compile(r"^[A-Z][A-Z0-9_]*$")
MB = 1 << 20

DEFAULT_ENGINES: tuple[Engine, ...] = ("passport", "tesseract", "pdf")


class ConfigError(Exception):
    """Конфиг неверен; текст — без значений секретов."""


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix=ENV_PREFIX, extra="ignore")

    # Движки этого процесса через запятую: passport, tesseract, pdf (основной) или paddle.
    engines: Annotated[list[Engine], NoDecode] = Field(
        default_factory=lambda: list(DEFAULT_ENGINES)
    )
    host: str = "127.0.0.1"
    port: int = Field(default=8010, ge=1, le=65535)
    max_body_mb: int = Field(default=40, ge=1, le=512)
    max_pages: int = Field(default=MAX_PAGES, ge=1, le=MAX_PAGES)
    # Предел распакованного DOCX (документ, связи и картинки) — защита от zip-бомбы.
    docx_max_unpacked_mb: int = Field(default=100, ge=1, le=1024)
    tesseract_cmd: str = "tesseract"
    tessdata_dir: Path | None = None
    tesseract_psm: str = "1"
    # Таймаут Tesseract на страницу, с; при таймауте страница повторяется с уменьшением.
    tesseract_timeout: float = Field(default=60, gt=0)
    prep: Prep = "basic"
    # Загрузить модели при старте (в фоне: /healthz отвечает сразу).
    warmup: bool = False
    paddle_det_model: str = "PP-OCRv5_mobile_det"
    paddle_mkldnn: bool = True
    paddle_cpu_threads: int = Field(default=4, ge=1, le=64)
    log_level: str = "INFO"

    @field_validator("engines", mode="before")
    @classmethod
    def _split_engines(cls, value: object) -> object:
        if isinstance(value, str):
            return [e.strip() for e in value.split(",") if e.strip()]
        return value

    @field_validator("engines")
    @classmethod
    def _engines_unique(cls, value: list[str]) -> list[str]:
        if not value:
            raise ValueError("не включён ни один движок")
        return sorted(set(value))

    @field_validator("tessdata_dir", mode="before")
    @classmethod
    def _empty_path(cls, value: object) -> object:
        return None if isinstance(value, str) and not value.strip() else value

    @property
    def max_body_bytes(self) -> int:
        return self.max_body_mb * MB

    @property
    def docx_max_unpacked_bytes(self) -> int:
        return self.docx_max_unpacked_mb * MB


def load_settings(env_file: Path | None = None) -> Settings:
    """Настройки из окружения (и .env, если задан; окружение важнее)."""
    try:
        return Settings(_env_file=env_file)  # type: ignore[call-arg]
    except ValidationError as e:
        fields = ", ".join(
            ENV_PREFIX + ".".join(str(p) for p in err["loc"]).upper() + f" ({err['msg']})"
            for err in e.errors()
        )
        raise ConfigError(f"неверные параметры: {fields}") from None


def collect_tokens(environ: Mapping[str, str]) -> dict[str, str]:
    """DOCUMENTS_TOKEN_<CALLER> → {caller: токен}; VIDEO_ACCESS → video-access.

    Нет ни одного токена, пустой токен или одинаковые токены у разных вызывающих —
    ConfigError (значения в текст не попадают).
    """
    tokens: dict[str, str] = {}
    owners: dict[str, str] = {}
    for key in sorted(environ):
        if not key.startswith(TOKEN_PREFIX):
            continue
        suffix = key.removeprefix(TOKEN_PREFIX)
        if not _CALLER_RE.match(suffix):
            raise ConfigError(f"{key}: имя вызывающего ожидается в UPPER_SNAKE_CASE")
        caller = suffix.lower().replace("_", "-")
        token = environ[key].strip()
        if not token:
            raise ConfigError(f"{key}: пустой токен")
        if token in owners:
            raise ConfigError(f"у вызывающих {owners[token]} и {caller} одинаковый токен")
        owners[token] = caller
        tokens[caller] = token
    if not tokens:
        raise ConfigError(f"нет ни одной переменной {TOKEN_PREFIX}<CALLER>: сервис не стартует")
    return tokens
