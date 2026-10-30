"""Схемы ответов по контракту api/documents.v1.yaml.

Отсутствующее значение — null (не пустая строка). Поля, которые по контракту
бывают не всегда (mrz_checksum — только при mrz, retries — только у Tesseract),
при None в ответ не попадают.
"""

from typing import Any, ClassVar, Literal

from pydantic import BaseModel, SerializerFunctionWrapHandler, model_serializer

from documents.domain import results


class _OmitNone(BaseModel):
    """Модель, у которой поля из OPTIONAL при None опускаются."""

    OPTIONAL: ClassVar[frozenset[str]] = frozenset()

    @model_serializer(mode="wrap")
    def _omit(self, handler: SerializerFunctionWrapHandler) -> dict[str, Any]:
        data: dict[str, Any] = handler(self)
        for name in self.OPTIONAL:
            if data.get(name) is None:
                data.pop(name, None)
        return data


class Health(BaseModel):
    status: Literal["ok"] = "ok"


class Readiness(_OmitNone):
    OPTIONAL: ClassVar[frozenset[str]] = frozenset({"problems"})
    status: Literal["ok", "unavailable"]
    engines: list[str]
    problems: list[str] | None = None


class ImageInfo(BaseModel):
    page: int
    src_w: int
    src_h: int
    w: int
    h: int


class PassportDocument(_OmitNone):
    OPTIONAL: ClassVar[frozenset[str]] = frozenset({"mrz_checksum"})
    page: int
    doc_type: str
    last_name: str | None
    first_name: str | None
    middle_name: str | None
    mrz: str | None
    mrz_checksum: bool | None = None
    quality: dict[str, results.QualityValue]


class PassportResult(BaseModel):
    documents: list[PassportDocument]
    images: list[ImageInfo]
    load_ms: int
    ms: int


class OCRResult(_OmitNone):
    OPTIONAL: ClassVar[frozenset[str]] = frozenset({"retries"})
    pages: list[str]
    images: list[ImageInfo]
    load_ms: int
    retries: int | None = None
    ms: int


class PDFTextResult(BaseModel):
    pages: list[str]
    page_count: int
    ms: int


def _images(info: list[results.ImageInfo]) -> list[ImageInfo]:
    return [ImageInfo(page=i.page, src_w=i.src_w, src_h=i.src_h, w=i.w, h=i.h) for i in info]


def passport(r: results.PassportResult, ms: int) -> PassportResult:
    docs = [
        PassportDocument(
            page=d.page,
            doc_type=d.doc_type,
            last_name=d.last_name,
            first_name=d.first_name,
            middle_name=d.middle_name,
            mrz=d.mrz,
            mrz_checksum=d.mrz_checksum,
            quality=d.quality,
        )
        for d in r.documents
    ]
    return PassportResult(documents=docs, images=_images(r.images), load_ms=r.load_ms, ms=ms)


def ocr(r: results.OCRResult, ms: int) -> OCRResult:
    return OCRResult(
        pages=r.pages, images=_images(r.images), load_ms=r.load_ms, retries=r.retries, ms=ms
    )


def pdf_text(r: results.PDFTextResult, ms: int) -> PDFTextResult:
    return PDFTextResult(pages=r.pages, page_count=r.page_count, ms=ms)
