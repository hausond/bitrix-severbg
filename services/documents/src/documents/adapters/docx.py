"""Картинки из DOCX: word/media в порядке появления в документе, только в памяти.

Порядок: сначала изображения в порядке ссылок из word/document.xml (как их видит
человек, листая документ), затем остальные файлы word/media (например, только из
колонтитулов) — по имени с учётом чисел (image2 раньше image10). XML не
разбирается парсером: ссылки ищутся регулярными выражениями — так нет риска
атак на XML-парсер (сущности, «миллиард смехов»).

Защита от zip-бомбы: до распаковки складываются объявленные размеры
document.xml, связей и выбранных картинок; больше предела — ошибка. Чтение
каждого файла zipfile ограничивает его объявленным размером.
"""

import io
import re
import zipfile
from pathlib import PurePosixPath

from documents.domain.errors import BadInputError

DOCUMENT = "word/document.xml"
RELS = "word/_rels/document.xml.rels"
MEDIA_DIR = "word/media/"
# Растровые форматы, которые читает Pillow; EMF/WMF/SVG (значки, схемы) пропускаются.
RASTER_SUFFIXES = frozenset(
    {".png", ".jpg", ".jpeg", ".jpe", ".bmp", ".tif", ".tiff", ".gif", ".webp"}
)

_REF_RE = re.compile(rb'\br:(?:embed|id|link)="([^"]+)"')
_REL_RE = re.compile(rb"<Relationship\b[^>]*>")
_ATTR_RE = re.compile(rb'\b(Id|Target|TargetMode)="([^"]*)"')
_DIGITS_RE = re.compile(r"(\d+)")


def is_zip(data: bytes) -> bool:
    return data[:4] == b"PK\x03\x04"


def extract_images(data: bytes, max_pages: int, max_unpacked: int) -> list[bytes]:
    """Первые max_pages растровых картинок DOCX (байты файлов) в порядке документа."""
    try:
        zf = zipfile.ZipFile(io.BytesIO(data))
    except (zipfile.BadZipFile, ValueError) as e:
        raise BadInputError(f"DOCX не открывается: {type(e).__name__}") from None
    with zf:
        infos = {i.filename: i for i in zf.infolist() if not i.is_dir()}
        if DOCUMENT not in infos:
            raise BadInputError("ZIP-архив не является документом DOCX")
        budget = _Budget(max_unpacked)
        document = _read(zf, infos[DOCUMENT], budget)
        rels = _read(zf, infos[RELS], budget) if RELS in infos else b""
        names = _media_order(document, rels, infos)[:max_pages]
        if not names:
            raise BadInputError("в DOCX нет изображений")
        return [_read(zf, infos[n], budget) for n in names]


def _media_order(document: bytes, rels: bytes, infos: dict[str, zipfile.ZipInfo]) -> list[str]:
    targets = _relationship_targets(rels)
    ordered: list[str] = []
    seen: set[str] = set()
    for ref in _REF_RE.findall(document):
        name = targets.get(ref)
        if name and name in infos and name not in seen and _is_raster(name):
            ordered.append(name)
            seen.add(name)
    rest = [n for n in infos if n.startswith(MEDIA_DIR) and n not in seen and _is_raster(n)]
    rest.sort(key=_natural_key)
    return ordered + rest


def _relationship_targets(rels: bytes) -> dict[bytes, str]:
    """Id связи → путь файла в архиве (только внутренние ссылки на word/media)."""
    out: dict[bytes, str] = {}
    for tag in _REL_RE.findall(rels):
        attrs = dict(_ATTR_RE.findall(tag))
        rel_id, target = attrs.get(b"Id"), attrs.get(b"Target")
        if not rel_id or not target or attrs.get(b"TargetMode") == b"External":
            continue
        path = target.decode("utf-8", errors="replace")
        resolved = path.lstrip("/") if path.startswith("/") else f"word/{path}"
        name = str(PurePosixPath(resolved))
        if name.startswith(MEDIA_DIR):
            out[rel_id] = name
    return out


def _is_raster(name: str) -> bool:
    return PurePosixPath(name).suffix.lower() in RASTER_SUFFIXES


def _natural_key(name: str) -> list[int | str]:
    return [int(p) if p.isdigit() else p.lower() for p in _DIGITS_RE.split(name)]


class _Budget:
    """Остаток предела распакованного размера."""

    def __init__(self, limit: int) -> None:
        self.left = limit

    def take(self, size: int) -> None:
        self.left -= size
        if self.left < 0:
            raise BadInputError("DOCX: распакованный размер больше предела")


def _read(zf: zipfile.ZipFile, info: zipfile.ZipInfo, budget: _Budget) -> bytes:
    budget.take(info.file_size)
    try:
        return zf.read(info)
    except (zipfile.BadZipFile, NotImplementedError, RuntimeError, OSError, EOFError) as e:
        raise BadInputError(f"DOCX не читается: {type(e).__name__}") from None
