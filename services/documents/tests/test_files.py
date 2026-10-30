"""Чтение файлов: картинки, PDF, DOCX (порядок, предел распаковки), текстовый слой PDF."""

import pytest

from documents.adapters import docx, images, pdfium
from documents.domain.errors import BadInputError
from tests import synth

MB = 1 << 20


def load(data: bytes, max_side: int = 0, pages: frozenset[int] | None = None) -> tuple[int, list]:  # type: ignore[type-arg]
    imgs, info = images.load_images(data, max_side, pages, 10, 100 * MB)
    return len(imgs), info


def test_png_single_page() -> None:
    n, info = load(synth.png((120, 80)))
    assert n == 1
    assert (info[0].page, info[0].src_w, info[0].src_h, info[0].w, info[0].h) == (
        0,
        120,
        80,
        120,
        80,
    )


def test_jpeg_max_side_and_exif_rotation() -> None:
    # Ориентация 6 — поворот на 90°: исходный размер записывается с переставленными сторонами.
    n, info = load(synth.jpeg((1000, 400), orientation=6), max_side=250)
    assert n == 1
    assert (info[0].src_w, info[0].src_h) == (400, 1000)
    assert max(info[0].w, info[0].h) == 250
    assert info[0].h > info[0].w


def test_unreadable_image_is_bad_input() -> None:
    with pytest.raises(BadInputError, match="изображение не читается"):
        load(b"not an image at all")


def test_pdf_rasterized_at_300_dpi_and_page_selection() -> None:
    data = synth.pdf(3, size=(72, 144))  # 1 × 2 дюйма
    n, info = load(data, pages=frozenset({0, 2}))
    assert n == 2
    assert [i.page for i in info] == [0, 2]
    assert (info[0].src_w, info[0].src_h) == (300, 600)


def test_pdf_max_pages_limit() -> None:
    imgs, info = images.load_images(synth.pdf(12, size=(20, 20)), 0, None, 10, 100 * MB)
    assert len(imgs) == 10
    assert info[-1].page == 9


def test_pdf_broken_is_bad_input() -> None:
    with pytest.raises(BadInputError, match="PDF не открывается"):
        load(b"%PDF-1.4 broken")


def test_pdf_text_layer() -> None:
    result = pdfium.extract_text(synth.pdf(2), max_pages=10)
    assert result.page_count == 2
    assert result.pages == ["", ""]


def test_pdf_text_rejects_non_pdf() -> None:
    with pytest.raises(BadInputError, match="это не PDF"):
        pdfium.extract_text(synth.png(), max_pages=10)


def test_docx_order_by_document_then_by_name() -> None:
    media = {
        "image1.png": synth.png((10, 10)),
        "image2.png": synth.png((20, 20)),
        "image10.png": synth.png((30, 30)),
        "image3.emf": b"emf",
    }
    data = synth.docx(
        media,
        order=["image2.png", "image1.png"],
        extra={"word/media/image9.jpeg": synth.jpeg((40, 40))},
    )
    parts = docx.extract_images(data, max_pages=10, max_unpacked=10 * MB)
    sizes = [load(p)[1][0].w for p in parts]
    # Сначала по ссылкам документа (2, 1), затем остальные по имени (9, 10); EMF — нет.
    assert sizes == [20, 10, 40, 30]


def test_docx_pages_through_load_images() -> None:
    media = {f"image{i}.png": synth.png((10 + i, 10)) for i in range(1, 13)}
    data = synth.docx(media, order=list(media))
    n, info = load(data)
    assert n == 10
    assert [i.w for i in info] == [11, 12, 13, 14, 15, 16, 17, 18, 19, 20]
    n, info = load(data, pages=frozenset({1, 3}))
    assert [(i.page, i.w) for i in info] == [(1, 12), (3, 14)]


def test_docx_unpacked_limit() -> None:
    # Белая картинка жмётся в сотни раз: объявленный размер больше предела, архив — маленький.
    data = synth.docx({"image1.png": synth.png((3000, 3000))}, order=["image1.png"])
    with pytest.raises(BadInputError, match="распакованный размер"):
        docx.extract_images(data, max_pages=10, max_unpacked=4096)


def test_docx_without_images() -> None:
    with pytest.raises(BadInputError, match="нет изображений"):
        docx.extract_images(synth.docx({}, order=[]), max_pages=10, max_unpacked=MB)


def test_zip_not_docx() -> None:
    data = synth.docx({}, order=[])
    import io
    import zipfile

    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as zf:
        zf.writestr("readme.txt", "x")
    with pytest.raises(BadInputError, match="не является документом DOCX"):
        docx.extract_images(buf.getvalue(), max_pages=10, max_unpacked=MB)
    assert docx.is_zip(data)


def test_broken_zip() -> None:
    with pytest.raises(BadInputError, match="DOCX не открывается"):
        docx.extract_images(b"PK\x03\x04broken", max_pages=10, max_unpacked=MB)
