"""Байты файла → страницы-изображения RGB (PIL): картинка, PDF или картинки DOCX.

Логика перенесена из ocrsvc без изменений (уменьшение, поворот по EXIF, быстрый
декодер JPEG): от неё зависят результаты распознавания.
"""

import io

import pillow_heif
from PIL import Image, ImageOps

from documents.adapters import docx, pdfium
from documents.domain.errors import BadInputError
from documents.domain.results import ImageInfo

pillow_heif.register_heif_opener()

# Поворот на 90° по EXIF (ориентации 5–8): исходный размер — с переставленными сторонами.
_EXIF_ORIENTATION = 0x0112
_ROTATED = (5, 6, 7, 8)


def load_images(
    data: bytes,
    max_side: int,
    pages: frozenset[int] | None,
    max_pages: int,
    max_unpacked: int,
) -> tuple[list[Image.Image], list[ImageInfo]]:
    """Страницы файла и их размеры (исходный и после уменьшения), без содержимого.

    max_side > 0 — длинная сторона уменьшается до max_side. pages — номера
    страниц PDF или картинок DOCX (с 0); None — все (не больше max_pages).
    """
    info: list[ImageInfo] = []
    if pdfium.is_pdf(data):
        return pdfium.render_pages(data, max_side, pages, max_pages, info), info
    if docx.is_zip(data):
        out: list[Image.Image] = []
        for no, part in enumerate(docx.extract_images(data, max_pages, max_unpacked)):
            if pages is not None and no not in pages:
                continue
            img, src = _load_image(part, max_side)
            info.append(ImageInfo(no, src[0], src[1], img.size[0], img.size[1]))
            out.append(img)
        return out, info
    img, src = _load_image(data, max_side)
    info.append(ImageInfo(0, src[0], src[1], img.size[0], img.size[1]))
    return [img], info


def _load_image(data: bytes, max_side: int) -> tuple[Image.Image, tuple[int, int]]:
    try:
        img: Image.Image = Image.open(io.BytesIO(data))
        src = img.size
        if img.getexif().get(_EXIF_ORIENTATION, 1) in _ROTATED:
            src = (src[1], src[0])
        if max_side and img.format == "JPEG" and max(src) > 2 * max_side:
            # Декодирование JPEG сразу в 1/2, 1/4… размера — в разы быстрее.
            w, h = img.size
            img.draft("RGB", (w * max_side // max(w, h), h * max_side // max(w, h)))
        img = ImageOps.exif_transpose(img)
        img = img.convert("RGB")
        if max_side and max(img.size) > max_side:
            k = max_side / max(img.size)
            size = (max(1, round(img.size[0] * k)), max(1, round(img.size[1] * k)))
            img = img.resize(size, Image.Resampling.LANCZOS)
    except Exception as e:
        raise BadInputError(f"изображение не читается: {type(e).__name__}") from None
    return img, src
