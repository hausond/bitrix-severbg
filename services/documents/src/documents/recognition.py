"""Распознавание: включённые движки, ленивые модели, блокировки.

Методы синхронные и долгие — вызываются из пула потоков (api.routes). Модели
не считаются потокобезопасными: у каждого движка своя блокировка, вызовы одного
движка идут по очереди, разных — параллельно. Чтение файла (декодирование,
растеризация PDF) идёт вне блокировки движка; pdfium — под своей общей
блокировкой (adapters.pdfium).
"""

import logging
import threading
import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass

from PIL import Image

from documents.adapters import images, pdfium
from documents.adapters.paddle import PaddleModel, PaddleOptions
from documents.adapters.passport import PassportModel
from documents.adapters.tesseract import Tesseract
from documents.domain.errors import EngineDisabledError
from documents.domain.results import ImageInfo, OCRResult, PassportResult, PDFTextResult

log = logging.getLogger(__name__)

# Наблюдатель длительности распознавания: (движок, секунды).
DurationObserver = Callable[[str, float], None]


@dataclass(frozen=True, slots=True)
class Limits:
    max_pages: int
    max_unpacked: int  # байт: предел распакованного DOCX


class Recognizer:
    def __init__(
        self,
        engines: frozenset[str],
        tesseract: Tesseract,
        paddle: PaddleOptions,
        limits: Limits,
        observe: DurationObserver | None = None,
    ) -> None:
        self.engines = engines
        self._tesseract = tesseract
        self._passport = PassportModel()
        self._paddle = PaddleModel(paddle)
        self._limits = limits
        self._observe = observe or (lambda _engine, _seconds: None)
        self._locks = {e: threading.Lock() for e in ("passport", "tesseract", "paddle")}

    def readiness_problems(self) -> list[str]:
        """Что мешает обслуживать запросы. Модели грузятся лениво и здесь не проверяются."""
        problems: list[str] = []
        if not self.engines:
            problems.append("не включён ни один движок")
        if "tesseract" in self.engines and not self._tesseract.available():
            problems.append("не найден исполняемый файл Tesseract")
        return problems

    def warmup(self) -> None:
        """Загрузить модели включённых движков (паспорт, PaddleOCR)."""
        if "passport" in self.engines:
            with self._locks["passport"]:
                self._passport.load()
        if "paddle" in self.engines:
            with self._locks["paddle"]:
                self._paddle.load()

    def passport(self, data: bytes, max_side: int) -> PassportResult:
        with self._timed("passport"):
            pages, info, load_ms = self._load(data, max_side, None)
            with self._locks["passport"]:
                documents = self._passport.recognize(pages)
        return PassportResult(documents=documents, images=info, load_ms=load_ms)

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
            imgs, info, load_ms = self._load(data, max_side, pages)
            if engine == "paddle":
                with self._locks["paddle"]:
                    texts = self._paddle.recognize(imgs)
                return OCRResult(pages=texts, images=info, load_ms=load_ms, retries=None)
            with self._locks["tesseract"]:
                texts, retries = self._tesseract.recognize(imgs, info, prep, layout, max_side)
            return OCRResult(pages=texts, images=info, load_ms=load_ms, retries=retries)

    def pdf_text(self, data: bytes) -> PDFTextResult:
        with self._timed("pdf"):
            return pdfium.extract_text(data, self._limits.max_pages)

    @contextmanager
    def _timed(self, engine: str) -> Iterator[None]:
        if engine not in self.engines:
            raise EngineDisabledError(engine)
        started = time.monotonic()
        try:
            yield
        finally:
            self._observe(engine, time.monotonic() - started)

    def _load(
        self, data: bytes, max_side: int, pages: frozenset[int] | None
    ) -> tuple[list[Image.Image], list[ImageInfo], int]:
        started = time.time()
        imgs, info = images.load_images(
            data, max_side, pages, self._limits.max_pages, self._limits.max_unpacked
        )
        return imgs, info, int((time.time() - started) * 1000)
