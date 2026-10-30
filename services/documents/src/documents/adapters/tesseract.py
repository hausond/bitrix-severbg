"""Tesseract 5 через CLI: PNG страницы — в stdin, текст — из stdout (без временных файлов)."""

import io
import shutil
import subprocess
from dataclasses import dataclass, replace
from pathlib import Path

from PIL import Image

from documents.adapters import enhance
from documents.domain.lines import tsv_rows
from documents.domain.results import ImageInfo

# Повтор страницы, на которой Tesseract не уложился в таймаут, — с уменьшением до этого
# размера: на некоторых фото 12 Мп Tesseract зависает (больше 3 мин), а то же фото,
# уменьшенное до 2500 px, читает за 5–12 с (2026-10-23).
RETRY_SIDE = 2500


class TesseractError(RuntimeError):
    """Tesseract завершился с ошибкой (stderr не передаётся: в нём могут быть служебные данные)."""


@dataclass(frozen=True, slots=True)
class Tesseract:
    cmd: str
    tessdata: Path | None
    psm: str
    timeout: float

    def available(self) -> bool:
        return shutil.which(self.cmd) is not None

    def recognize(
        self,
        images: list[Image.Image],
        info: list[ImageInfo],
        prep: str,
        layout: str,
        max_side: int,
    ) -> tuple[list[str], int]:
        """Текст страниц и число повторов с уменьшением; info обновляется после повтора."""
        pages: list[str] = []
        retries = 0
        for no, img in enumerate(images):
            try:
                out = self._page(img, prep, layout, max_side)
            except subprocess.TimeoutExpired:
                if max(img.size) <= RETRY_SIDE:
                    raise
                k = RETRY_SIDE / max(img.size)
                img = img.resize(
                    (round(img.size[0] * k), round(img.size[1] * k)), Image.Resampling.LANCZOS
                )
                out = self._page(img, prep, layout, RETRY_SIDE)
                info[no] = replace(info[no], w=img.size[0], h=img.size[1])
                retries += 1
            pages.append(out)
        return pages, retries

    def _page(self, img: Image.Image, prep: str, layout: str, max_side: int) -> str:
        img = (
            enhance.prepare_basic(img, max_side) if prep == "basic" else enhance.enhance(img, prep)
        )
        buf = io.BytesIO()
        img.save(buf, format="PNG")
        cmd = [self.cmd, "stdin", "stdout", "-l", "rus+eng", "--psm", self.psm]
        if prep != "basic":
            cmd += ["--dpi", "300"]
        if self.tessdata is not None:
            cmd += ["--tessdata-dir", str(self.tessdata)]
        if layout == "rows":
            # Не конфиг «tsv»: в своей папке tessdata (--tessdata-dir) нет configs/.
            cmd += ["-c", "tessedit_create_tsv=1"]
        proc = subprocess.run(  # noqa: S603 — путь к Tesseract задаёт конфиг, не запрос
            cmd, input=buf.getvalue(), capture_output=True, timeout=self.timeout, check=False
        )
        if proc.returncode != 0:
            raise TesseractError(f"tesseract завершился с кодом {proc.returncode}")
        out = proc.stdout.decode("utf-8", errors="replace")
        if layout == "rows":
            out = tsv_rows(out)
        return out
