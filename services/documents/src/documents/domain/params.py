"""Параметры распознавания и их проверка."""

from typing import Literal, get_args

from documents.domain.errors import BadInputError

Engine = Literal["passport", "tesseract", "paddle", "pdf"]
TextEngine = Literal["tesseract", "paddle"]
Prep = Literal["basic", "deskew", "norm", "adaptive"]
Layout = Literal["auto", "rows"]

ENGINES: tuple[str, ...] = get_args(Engine)
PREP_MODES: tuple[str, ...] = get_args(Prep)
LAYOUT_MODES: tuple[str, ...] = get_args(Layout)

# Страниц PDF и картинок DOCX в одном запросе (как в ocrsvc).
MAX_PAGES = 10


def parse_pages(raw: str | None, max_pages: int = MAX_PAGES) -> frozenset[int] | None:
    """«0,2» → {0, 2}; пусто — все страницы (None).

    Номера — с нуля; отрицательные, нечисловые и больше max_pages номеров — ошибка.
    """
    if raw is None or not raw.strip():
        return None
    parts = [p for p in raw.split(",") if p.strip()]
    if len(parts) > max_pages:
        raise BadInputError(f"pages: не больше {max_pages} номеров страниц", param="pages")
    try:
        pages = [int(p) for p in parts]
    except ValueError:
        raise BadInputError(
            "pages: ожидаются номера страниц через запятую", param="pages"
        ) from None
    if any(p < 0 for p in pages):
        raise BadInputError("pages: номера страниц — с нуля", param="pages")
    return frozenset(pages)
