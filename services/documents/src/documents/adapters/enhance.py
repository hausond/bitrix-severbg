"""Предобработка страниц перед Tesseract (перенесена из ocrsvc без изменений)."""

from typing import Any

import cv2
import numpy as np
from PIL import Image

# Мелкие фото увеличиваются: Tesseract плохо читает текст ниже ~20 px.
BASIC_TARGET_SIDE = 2000
ENHANCE_MIN_SIDE = 3000


def prepare_basic(img: Image.Image, max_side: int = 0) -> Image.Image:
    """prep=basic: увеличение мелких страниц (не больше max_side) и оттенки серого."""
    w, h = img.size
    long_side = max(w, h)
    target = min(BASIC_TARGET_SIDE, max_side) if max_side else BASIC_TARGET_SIDE
    if long_side < target:
        k = target / long_side
        img = img.resize((int(w * k), int(h * k)))
    return img.convert("L")


def enhance(img: Image.Image, mode: str) -> Image.Image:
    """Предобработка фото и сканов: увеличение, выравнивание наклона, бинаризация.

    deskew   — только увеличение и поворот, бинаризацию делает сам Tesseract;
    norm     — фон выравнивается делением на размытую копию (тени, неровный
               свет на фото), затем порог Otsu;
    adaptive — адаптивный порог по окрестности.
    """
    gray: Any = np.asarray(img.convert("L"))
    h, w = gray.shape
    # Мелкий текст Tesseract читает плохо: длинная сторона — не меньше 3000 px.
    long_side = max(w, h)
    if long_side < ENHANCE_MIN_SIDE:
        k = ENHANCE_MIN_SIDE / long_side
        gray = cv2.resize(gray, (int(w * k), int(h * k)), interpolation=cv2.INTER_CUBIC)
    gray = _deskew(gray)
    if mode == "deskew":
        return Image.fromarray(gray)
    if mode == "adaptive":
        gray = cv2.medianBlur(gray, 3)
        bw = cv2.adaptiveThreshold(
            gray, 255, cv2.ADAPTIVE_THRESH_GAUSSIAN_C, cv2.THRESH_BINARY, 41, 15
        )
    else:
        # Фон — сильно размытая копия после закрытия (буквы «замазываются»).
        kernel = cv2.getStructuringElement(cv2.MORPH_RECT, (25, 25))
        bg = cv2.medianBlur(cv2.morphologyEx(gray, cv2.MORPH_CLOSE, kernel), 21)
        norm = cv2.divide(gray, bg, scale=255)
        _, bw = cv2.threshold(norm, 0, 255, cv2.THRESH_BINARY + cv2.THRESH_OTSU)
    return Image.fromarray(bw)


def _deskew(gray: Any) -> Any:
    """Поворот на малый угол (до 15°) по наклону строк текста.

    Угол — медиана наклонов длинных отрезков (HoughLinesP) по контурам
    текста; большие повороты (90°/180°) определяет сам Tesseract (--psm 1).
    """
    h, w = gray.shape
    small_k = 1500 / max(h, w)
    small = cv2.resize(gray, (int(w * small_k), int(h * small_k))) if small_k < 1 else gray
    _, inv = cv2.threshold(small, 0, 255, cv2.THRESH_BINARY_INV + cv2.THRESH_OTSU)
    # Склеиваем буквы в строки, чтобы получить длинные горизонтальные отрезки.
    inv = cv2.dilate(inv, cv2.getStructuringElement(cv2.MORPH_RECT, (15, 1)))
    edges = cv2.Canny(inv, 50, 150)
    lines = cv2.HoughLinesP(
        edges, 1, np.pi / 720, threshold=100, minLineLength=small.shape[1] // 4, maxLineGap=10
    )
    if lines is None:
        return gray
    angles = []
    for x1, y1, x2, y2 in lines[:, 0]:
        a = np.degrees(np.arctan2(y2 - y1, x2 - x1))
        if abs(a) < 15:
            angles.append(a)
    if len(angles) < 5:
        return gray
    angle = float(np.median(angles))
    if abs(angle) < 0.3:
        return gray
    m = cv2.getRotationMatrix2D((w / 2, h / 2), angle, 1.0)
    return cv2.warpAffine(gray, m, (w, h), flags=cv2.INTER_CUBIC, borderMode=cv2.BORDER_REPLICATE)
