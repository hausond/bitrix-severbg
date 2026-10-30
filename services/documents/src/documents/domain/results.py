"""Результаты распознавания (внутренние типы; наружу их переводит api.schemas)."""

from dataclasses import dataclass, field

# Значение оценки качества от модели паспорта: число, строка, флаг или None.
QualityValue = str | int | float | bool | None


@dataclass(frozen=True, slots=True)
class ImageInfo:
    """Размер страницы до и после уменьшения (без содержимого)."""

    page: int
    src_w: int
    src_h: int
    w: int
    h: int


@dataclass(frozen=True, slots=True)
class PassportDocument:
    """Документ, найденный на странице; ФИО и MRZ — ПДн, None — не распознано."""

    page: int
    doc_type: str
    last_name: str | None
    first_name: str | None
    middle_name: str | None
    mrz: str | None
    mrz_checksum: bool | None
    quality: dict[str, QualityValue] = field(default_factory=dict)


@dataclass(frozen=True, slots=True)
class PassportResult:
    documents: list[PassportDocument]
    images: list[ImageInfo]
    load_ms: int


@dataclass(frozen=True, slots=True)
class OCRResult:
    """Текст страниц по порядку; retries — только у Tesseract (у PaddleOCR — None)."""

    pages: list[str]
    images: list[ImageInfo]
    load_ms: int
    retries: int | None


@dataclass(frozen=True, slots=True)
class PDFTextResult:
    pages: list[str]
    page_count: int
