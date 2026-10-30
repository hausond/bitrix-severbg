"""PaddleOCR (кириллица) — отдельный процесс сервиса.

Конфликтует с основным набором зависимостей по numpy и opencv.
"""

import os
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import numpy as np
from PIL import Image

from documents.domain.lines import Item, group_lines

RECOGNITION_MODEL = "eslav_PP-OCRv5_mobile_rec"  # кириллица (ru/uk/be)
DOC_ORIENTATION_MODEL = "PP-LCNet_x1_0_doc_ori"


def cache_dir() -> Path:
    """Кэш моделей PaddleX: PADDLE_PDX_CACHE_HOME (в образе — /opt/paddlex) или ~/.paddlex."""
    home = os.environ.get("PADDLE_PDX_CACHE_HOME")
    return Path(home) if home else Path.home() / ".paddlex"


@dataclass(frozen=True, slots=True)
class PaddleOptions:
    det_model: str
    # oneDNN (mkldnn): на Intel N100 (paddle 3.0, paddleocr 3.2, 2026-10-23) фото 12 Мп,
    # уменьшенное до 2000 px, — 16 с против 56 с без него, текст тот же.
    mkldnn: bool
    cpu_threads: int


class PaddleModel:
    """Модель PaddleOCR; вызывать под блокировкой движка (не потокобезопасна)."""

    def __init__(self, opts: PaddleOptions) -> None:
        self._opts = opts
        self._engine: Any = None

    def load(self) -> None:
        if self._engine is not None:
            return
        # Импорт лениво: PaddleOCR есть только в наборе paddle.
        from paddleocr import PaddleOCR

        models = {
            "doc_orientation_classify": DOC_ORIENTATION_MODEL,  # модель по умолчанию PaddleOCR
            "text_detection": self._opts.det_model,
            "text_recognition": RECOGNITION_MODEL,
        }
        kwargs: dict[str, Any] = {}
        for role, name in models.items():
            kwargs[f"{role}_model_name"] = name
            # Скачанная модель — каталогом: иначе PaddleX ищет её через хостинги моделей и
            # падает, если ни один не ответил за 1 с, хотя файлы уже в кэше.
            cached = cache_dir() / "official_models" / name
            if cached.is_dir():
                kwargs[f"{role}_model_dir"] = str(cached)
        self._engine = PaddleOCR(
            use_doc_orientation_classify=True,  # фото бывают повёрнуты на 90/180°
            use_doc_unwarping=False,
            use_textline_orientation=False,
            enable_mkldnn=self._opts.mkldnn,
            cpu_threads=self._opts.cpu_threads,
            **kwargs,
        )

    def recognize(self, images: list[Image.Image]) -> list[str]:
        self.load()
        pages: list[str] = []
        for img in images:
            arr = np.asarray(img)[:, :, ::-1]  # PaddleOCR ждёт BGR
            lines: list[str] = []
            for res in self._engine.predict(arr):
                items: list[Item] = []
                for text, box in zip(res["rec_texts"], res["rec_boxes"], strict=False):
                    x1, y1, _x2, y2 = (float(v) for v in box)
                    items.append((y1, y2, x1, text))
                lines.extend(group_lines(items))
            pages.append("\n".join(lines))
        return pages
