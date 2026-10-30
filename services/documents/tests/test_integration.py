"""Настоящие движки (запуск вручную: pytest -m integration).

Нужны Tesseract (DOCUMENTS_TESSERACT_CMD, DOCUMENTS_TESSDATA_DIR) и модели паспорта
в окружении набора main. Картинки с текстом рисуются в тесте.
"""

import io
from pathlib import Path

import pytest
from PIL import Image, ImageDraw, ImageFont

from documents.api.metrics import Metrics
from documents.config import load_settings
from documents.main import new_recognizer
from tests import synth

pytestmark = pytest.mark.integration

FONTS = (
    Path("C:/Windows/Fonts/arial.ttf"),
    Path("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"),
)


def _text_png(lines: list[str]) -> bytes:
    font_path = next((f for f in FONTS if f.is_file()), None)
    if font_path is None:
        pytest.skip("нет шрифта с кириллицей")
    font = ImageFont.truetype(str(font_path), 48)
    img = Image.new("RGB", (1400, 120 + 80 * len(lines)), "white")
    draw = ImageDraw.Draw(img)
    for i, line in enumerate(lines):
        draw.text((60, 60 + 80 * i), line, fill="black", font=font)
    buf = io.BytesIO()
    img.save(buf, format="PNG")
    return buf.getvalue()


@pytest.fixture(scope="module")
def recognizer():  # type: ignore[no-untyped-def]
    rec = new_recognizer(load_settings(), Metrics())
    if rec.readiness_problems():
        pytest.skip("; ".join(rec.readiness_problems()))
    return rec


def test_tesseract_reads_cyrillic(recognizer) -> None:  # type: ignore[no-untyped-def]
    data = _text_png(["УЧЕБНАЯ ВЫПИСКА", "Тестовая улица дом 9001"])
    for layout in ("auto", "rows"):
        result = recognizer.text(data, "tesseract", "basic", layout, 0, None)
        assert "ВЫПИСКА" in result.pages[0].upper()
        assert result.retries == 0


def test_tesseract_docx_pages(recognizer) -> None:  # type: ignore[no-untyped-def]
    page = _text_png(["СТРАНИЦА"])
    data = synth.docx({"image1.png": page, "image2.png": page}, order=["image2.png", "image1.png"])
    result = recognizer.text(data, "tesseract", "norm", "auto", 0, None)
    assert len(result.pages) == 2
    assert all("СТРАНИЦА" in p.upper() for p in result.pages)


def test_passport_model_loads(recognizer) -> None:  # type: ignore[no-untyped-def]
    if "passport" not in recognizer.engines:
        pytest.skip("движок passport не включён")
    result = recognizer.passport(synth.png((640, 480)), 1600)
    assert result.images[0].w == 640
    for doc in result.documents:
        assert doc.last_name is None or doc.last_name.strip() == doc.last_name
