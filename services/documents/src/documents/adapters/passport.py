"""Паспорт РФ — модель распознавания RussianDocsOCR (ONNX, CPU).

Модель грузится лениво при первом запросе (или прогревом при старте). Наружу
отдаётся только то, что нужно для сверки ФИО: вид документа, ФИО, MRZ.
"""

import math
from typing import Any

import numpy as np
from PIL import Image

from documents.domain.results import PassportDocument, QualityValue


class PassportModel:
    """Пайплайн RussianDocsOCR; вызывать под блокировкой движка (не потокобезопасен)."""

    def __init__(self) -> None:
        self._pipeline: Any = None

    def load(self) -> None:
        if self._pipeline is None:
            # Импорт лениво: модель тяжёлая и нужна только процессу с движком passport.
            from document_processing import Pipeline

            pipeline = Pipeline(model_format="ONNX", device="cpu", ocr="accurate")
            pipeline.warmup()
            self._pipeline = pipeline

    def recognize(self, images: list[Image.Image]) -> list[PassportDocument]:
        from document_processing.validation import validate_mrz

        self.load()
        docs: list[PassportDocument] = []
        for page_no, img in enumerate(images):
            # Поворот на 90°/180° пайплайн определяет и исправляет сам.
            for res in self._pipeline.process_frame(np.asarray(img)):
                ocr = res.ocr or {}
                mrz = _text(ocr.get("MRZ"))
                checksum: bool | None = None
                if mrz is not None:
                    try:
                        checksum = bool(validate_mrz(mrz).get("ok"))
                    except Exception:
                        checksum = False
                quality = {str(k): _jsonable(v) for k, v in (res.quality or {}).items()}
                docs.append(
                    PassportDocument(
                        page=page_no,
                        doc_type=res.doctype or "NONE",
                        last_name=_text(ocr.get("Last_name_ru")),
                        first_name=_text(ocr.get("First_name_ru")),
                        middle_name=_text(ocr.get("Middle_name_ru")),
                        mrz=mrz,
                        mrz_checksum=checksum,
                        quality=quality,
                    )
                )
        return docs


def _text(value: object) -> str | None:
    """Строка без пробелов по краям; пусто или нет — None (контракт: null, не пустая строка)."""
    text = str(value or "").strip()
    return text or None


def _jsonable(value: object) -> QualityValue:
    """Оценка качества → значение JSON; нечисловые float (NaN, ∞) — None."""
    if isinstance(value, float):
        return value if math.isfinite(value) else None
    if isinstance(value, str | int | bool) or value is None:
        return value
    try:
        number = float(value)  # type: ignore[arg-type]
    except Exception:
        return str(value)
    return number if math.isfinite(number) else None
