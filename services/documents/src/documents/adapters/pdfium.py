"""Доступ к pdfium (pypdfium2) и текстовый слой PDF.

pdfium не потокобезопасен на уровне процесса: все обращения к нему — под одной
блокировкой (растеризация для OCR и текстовый слой).
"""

import threading

import pypdfium2 as pdfium
from PIL import Image

from documents.domain.errors import BadInputError
from documents.domain.results import ImageInfo, PDFTextResult

PDFIUM_LOCK = threading.Lock()

PDF_DPI = 300


def is_pdf(data: bytes) -> bool:
    return data[:5] == b"%PDF-"


def render_pages(
    data: bytes,
    max_side: int,
    pages: frozenset[int] | None,
    max_pages: int,
    info: list[ImageInfo],
) -> list[Image.Image]:
    """Страницы PDF → RGB-изображения (300 dpi или сразу уменьшенные до max_side).

    Берутся первые max_pages страниц; pages — только эти номера (с нуля).
    """
    with PDFIUM_LOCK:
        pdf = _open(data)
        out: list[Image.Image] = []
        try:
            for i in range(min(len(pdf), max_pages)):
                if pages is not None and i not in pages:
                    continue
                page = pdf[i]
                scale = PDF_DPI / 72
                w, h = page.get_size()
                src = (int(w * scale), int(h * scale))
                if max_side and max(w, h) * scale > max_side:
                    scale = max_side / max(w, h)
                img = page.render(scale=scale).to_pil()
                # to_pil() уже отдаёт RGB (для формата BGR); convert("RGB") в этом
                # случае — лишняя полная копия растра (до ~26 МБ на A4/300 dpi).
                if img.mode != "RGB":
                    img = img.convert("RGB")
                page.close()
                info.append(ImageInfo(i, src[0], src[1], img.size[0], img.size[1]))
                out.append(img)
        finally:
            pdf.close()
    return out


def extract_text(data: bytes, max_pages: int) -> PDFTextResult:
    """Текстовый слой первых max_pages страниц и общее число страниц."""
    if not is_pdf(data):
        raise BadInputError("это не PDF")
    with PDFIUM_LOCK:
        pdf = _open(data)
        pages: list[str] = []
        try:
            for i in range(min(len(pdf), max_pages)):
                page = pdf[i]
                tp = page.get_textpage()
                pages.append(str(tp.get_text_range()))
                tp.close()
                page.close()
            count = len(pdf)
        finally:
            pdf.close()
    return PDFTextResult(pages=pages, page_count=count)


def _open(data: bytes) -> pdfium.PdfDocument:
    try:
        return pdfium.PdfDocument(data)
    except Exception as e:
        raise BadInputError(f"PDF не открывается: {type(e).__name__}") from None
