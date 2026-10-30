"""Распознаватель-подделка для тестов HTTP-слоя: без моделей и Tesseract."""

import threading

from documents.adapters.paddle import PaddleOptions
from documents.adapters.tesseract import Tesseract
from documents.config import Settings
from documents.domain.results import (
    ImageInfo,
    OCRResult,
    PassportDocument,
    PassportResult,
    PDFTextResult,
)
from documents.recognition import DurationObserver, Limits, Recognizer

TOKEN = "example-token-documents-0001"  # noqa: S105 — выдуманный токен
OTHER_TOKEN = "example-token-documents-0002"  # noqa: S105


def settings(**overrides: object) -> Settings:
    base: dict[str, object] = {"engines": ["passport", "tesseract", "pdf"]}
    base.update(overrides)
    return Settings(**base)  # type: ignore[arg-type]


class FakeRecognizer(Recognizer):
    """Ответы фиксированные; release — блокировка «долгого» распознавания паспорта."""

    def __init__(
        self,
        engines: frozenset[str],
        fail: Exception | None = None,
        observe: DurationObserver | None = None,
    ) -> None:
        super().__init__(
            engines=engines,
            tesseract=Tesseract(cmd="tesseract", tessdata=None, psm="1", timeout=60),
            paddle=PaddleOptions(det_model="det", mkldnn=False, cpu_threads=1),
            limits=Limits(max_pages=10, max_unpacked=1 << 20),
            observe=observe,
        )
        self.fail = fail
        self.release: threading.Event | None = None
        self.started = threading.Event()
        self.calls: list[tuple[object, ...]] = []

    def readiness_problems(self) -> list[str]:
        return [] if self.engines else ["не включён ни один движок"]

    def passport(self, data: bytes, max_side: int) -> PassportResult:
        with self._timed("passport"):
            self.calls.append(("passport", len(data), max_side))
            self.started.set()
            if self.release is not None:
                self.release.wait(10)
            if self.fail is not None:
                raise self.fail
            doc = PassportDocument(
                page=0,
                doc_type="NONE",
                last_name=None,
                first_name="Тест",
                middle_name=None,
                mrz=None,
                mrz_checksum=None,
                quality={"blur": 0.5},
            )
            return PassportResult(documents=[doc], images=[ImageInfo(0, 10, 20, 10, 20)], load_ms=1)

    def text(
        self,
        data: bytes,
        engine: str,
        prep: str,
        layout: str,
        max_side: int,
        pages: frozenset[int] | None,
    ) -> OCRResult:
        with self._timed(engine):
            self.calls.append(("text", engine, prep, layout, max_side, pages))
            retries = None if engine == "paddle" else 0
            return OCRResult(pages=["строка"], images=[], load_ms=0, retries=retries)

    def pdf_text(self, data: bytes) -> PDFTextResult:
        with self._timed("pdf"):
            return PDFTextResult(pages=[""], page_count=1)
