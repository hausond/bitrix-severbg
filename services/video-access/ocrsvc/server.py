"""Локальный сервис распознавания документов для ipeye-access.

Слушает только 127.0.0.1. Документы принимаются телом запроса, обрабатываются
в памяти и нигде не сохраняются; в лог пишутся только путь запроса, статус и
время — никакого содержимого.

Движки (включаются флагом --engines, каждый импортируется лениво):
  passport   — RussianDocsOCR (ФИО из паспорта РФ), POST /v1/passport
  tesseract  — Tesseract 5 (rus) через CLI,         POST /v1/ocr?engine=tesseract
  paddle     — PaddleOCR (кириллица),              POST /v1/ocr?engine=paddle
  pdf        — текстовый слой PDF (pypdfium2),      POST /v1/pdf/text

Параметры OCR текста и паспорта: max_side=N — уменьшить страницы до длинной
стороны N px; pages=0,2 — только эти страницы PDF. В ответе, кроме результата,
— размеры страниц (images: исходный и после уменьшения), ms, load_ms, retries.

Все POST принимают сырые байты файла: JPEG, PNG, WEBP, BMP, TIFF, HEIC/HEIF
(если установлен pillow-heif) или PDF (страницы растеризуются).

Пример:
  python -I server.py --port 8010 --engines passport,tesseract,pdf
"""
import argparse
import io
import json
import os
import shutil
import subprocess
import sys
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlparse

MAX_BODY = 40 * 1024 * 1024
PDF_DPI = 300
MAX_PDF_PAGES = 10

ARGS = None
_engines = {}


class BadInput(Exception):
    """Файл не удалось прочитать как изображение или PDF."""


# ---------- загрузка входных данных ----------

def _pil():
    from PIL import Image, ImageOps
    try:
        import pillow_heif  # noqa: F401
        pillow_heif.register_heif_opener()
    except ImportError:
        pass
    return Image, ImageOps


def load_images(data: bytes, max_side: int = 0, pages=None, info=None):
    """Байты файла -> список RGB-изображений PIL (страницы PDF — по одной).

    max_side > 0 — длинная сторона уменьшается до max_side (PDF сразу
    растеризуется в нужном размере, JPEG декодируется с уменьшением).
    pages — номера страниц PDF (с 0); None — все. info — список, куда
    дописываются размеры страниц: исходный и после уменьшения (без содержимого).
    """
    if data[:5] == b"%PDF-":
        import pypdfium2 as pdfium
        try:
            pdf = pdfium.PdfDocument(data)
        except Exception as e:  # noqa: BLE001
            raise BadInput("PDF не открывается: %s" % type(e).__name__)
        out = []
        try:
            for i in range(min(len(pdf), MAX_PDF_PAGES)):
                if pages is not None and i not in pages:
                    continue
                page = pdf[i]
                scale = PDF_DPI / 72
                w, h = page.get_size()
                src = (int(w * scale), int(h * scale))
                if max_side and max(w, h) * scale > max_side:
                    scale = max_side / max(w, h)
                img = page.render(scale=scale).to_pil().convert("RGB")
                page.close()
                _note(info, i, src, img.size)
                out.append(img)
        finally:
            pdf.close()
        return out
    Image, ImageOps = _pil()
    try:
        img = Image.open(io.BytesIO(data))
        src = img.size
        if img.getexif().get(0x0112, 1) in (5, 6, 7, 8):
            src = (src[1], src[0])  # поворот на 90° по EXIF
        if max_side and img.format == "JPEG" and max(src) > 2 * max_side:
            # Декодирование JPEG сразу в 1/2, 1/4… размера — в разы быстрее.
            w, h = img.size
            img.draft("RGB", (w * max_side // max(w, h), h * max_side // max(w, h)))
        img = ImageOps.exif_transpose(img)
        img = img.convert("RGB")
        if max_side and max(img.size) > max_side:
            k = max_side / max(img.size)
            img = img.resize((max(1, round(img.size[0] * k)), max(1, round(img.size[1] * k))), Image.LANCZOS)
        _note(info, 0, src, img.size)
        return [img]
    except Exception as e:  # noqa: BLE001
        raise BadInput("изображение не читается: %s" % type(e).__name__)


def _note(info, page, src, size):
    if info is not None:
        info.append({"page": page, "src_w": src[0], "src_h": src[1], "w": size[0], "h": size[1]})


def _query_int(q, name, default=0):
    try:
        return max(0, int((q.get(name) or [default])[0]))
    except ValueError:
        raise BadInput("%s: ожидается число" % name)


def _query_pages(q):
    raw = (q.get("pages") or [""])[0].strip()
    if not raw:
        return None
    try:
        return {int(p) for p in raw.split(",") if p.strip()}
    except ValueError:
        raise BadInput("pages: ожидаются номера страниц через запятую")


# ---------- паспорт: RussianDocsOCR ----------

def passport_engine():
    if "passport" not in _engines:
        from document_processing import Pipeline
        p = Pipeline(model_format="ONNX", device="cpu", ocr="accurate")
        p.warmup()
        _engines["passport"] = p
    return _engines["passport"]


NAME_KEYS = ("Last_name_ru", "First_name_ru", "Middle_name_ru")


def recognize_passport(data: bytes, max_side: int = 0):
    import numpy as np
    from document_processing.validation import validate_mrz

    pipeline = passport_engine()
    docs = []
    info = []
    t = time.time()
    images = load_images(data, max_side, info=info)
    load_ms = int((time.time() - t) * 1000)
    for page_no, img in enumerate(images):
        # Поворот на 90°/180° пайплайн определяет и исправляет сам.
        for res in pipeline.process_frame(np.asarray(img)):
            ocr = res.ocr or {}
            # Наружу отдаём только то, что нужно для сверки ФИО.
            d = {
                "page": page_no,
                "doc_type": res.doctype or "NONE",
                "last_name": (ocr.get("Last_name_ru") or "").strip(),
                "first_name": (ocr.get("First_name_ru") or "").strip(),
                "middle_name": (ocr.get("Middle_name_ru") or "").strip(),
                "mrz": (ocr.get("MRZ") or "").strip(),
            }
            if d["mrz"]:
                try:
                    d["mrz_checksum"] = bool(validate_mrz(d["mrz"]).get("ok"))
                except Exception:  # noqa: BLE001
                    d["mrz_checksum"] = False
            q = res.quality or {}
            d["quality"] = {k: _jsonable(v) for k, v in q.items()}
            docs.append(d)
    return {"documents": docs, "images": info, "load_ms": load_ms}


def _jsonable(v):
    if isinstance(v, (str, int, float, bool)) or v is None:
        return v
    try:
        return float(v)
    except Exception:  # noqa: BLE001
        return str(v)


# ---------- OCR текста: Tesseract ----------

PREP_MODES = ("basic", "deskew", "norm", "adaptive")
LAYOUT_MODES = ("auto", "rows")


def tesseract_ocr(data: bytes, prep: str = "basic", layout: str = "auto", max_side: int = 0, sel=None):
    pages = []
    info = []
    t = time.time()
    images = load_images(data, max_side, sel, info)
    load_ms = int((time.time() - t) * 1000)
    retries = 0
    for no, img in enumerate(images):
        try:
            out = _tesseract_page(img, prep, layout, max_side)
        except subprocess.TimeoutExpired:
            # На некоторых фото 12 Мп Tesseract зависает (больше 3 мин), а то же
            # фото, уменьшенное до 2500 px, читает за 5–12 с (2026-10-23).
            if max(img.size) <= TESS_RETRY_SIDE:
                raise
            k = TESS_RETRY_SIDE / max(img.size)
            img = img.resize((round(img.size[0] * k), round(img.size[1] * k)), _pil()[0].LANCZOS)
            out = _tesseract_page(img, prep, layout, TESS_RETRY_SIDE)
            info[no]["w"], info[no]["h"] = img.size
            retries += 1
        pages.append(out)
    return {"pages": pages, "images": info, "load_ms": load_ms, "retries": retries}


# Повтор страницы, на которой Tesseract не уложился в таймаут, — с уменьшением до этого размера.
TESS_RETRY_SIDE = 2500


def _tesseract_page(img, prep, layout, max_side):
    if prep == "basic":
        img = _prepare_for_ocr(img, max_side)
    else:
        img = _enhance_for_ocr(img, prep)
    buf = io.BytesIO()
    img.save(buf, format="PNG")
    cmd = [ARGS.tesseract, "stdin", "stdout", "-l", "rus+eng", "--psm", ARGS.psm]
    if prep != "basic":
        cmd += ["--dpi", "300"]
    if ARGS.tessdata:
        cmd += ["--tessdata-dir", ARGS.tessdata]
    if layout == "rows":
        # Не конфиг «tsv»: в своей папке tessdata (--tessdata-dir) нет configs/.
        cmd += ["-c", "tessedit_create_tsv=1"]
    proc = subprocess.run(cmd, input=buf.getvalue(), capture_output=True, timeout=ARGS.tesseract_timeout)
    if proc.returncode != 0:
        # stderr Tesseract содержит только служебные сообщения, но всё равно обрезаем.
        raise RuntimeError("tesseract завершился с кодом %d" % proc.returncode)
    out = proc.stdout.decode("utf-8", errors="replace")
    if layout == "rows":
        out = _tsv_rows(out)
    return out


def _tsv_rows(tsv: str) -> str:
    """TSV Tesseract -> текст строками страницы.

    Tesseract режет таблицу выписки на блоки-колонки и выдаёт сначала все
    подписи, потом все значения. Здесь строки Tesseract (block/par/line)
    собираются в строки страницы по вертикали и идут слева направо — подпись
    и значение снова оказываются рядом (как у PaddleOCR).
    """
    lines = {}
    for row in tsv.splitlines()[1:]:
        f = row.split("\t")
        if len(f) < 12 or f[0] != "5" or not f[11].strip():
            continue
        key = (f[1], f[2], f[3], f[4])
        left, top, width, height = int(f[6]), int(f[7]), int(f[8]), int(f[9])
        ln = lines.setdefault(key, {"x": left, "y1": top, "y2": top + height, "words": []})
        ln["x"] = min(ln["x"], left)
        ln["y1"] = min(ln["y1"], top)
        ln["y2"] = max(ln["y2"], top + height)
        ln["words"].append((left, f[11]))
    items = []
    for ln in lines.values():
        text = " ".join(w for _, w in sorted(ln["words"]))
        items.append((ln["y1"], ln["y2"], ln["x"], text))
    return "\n".join(_group_lines(items))


def _prepare_for_ocr(img, max_side=0):
    # Мелкие фото увеличиваем: Tesseract плохо читает текст ниже ~20 px
    # (но не больше max_side — его задают ради скорости).
    w, h = img.size
    long_side = max(w, h)
    target = min(2000, max_side) if max_side else 2000
    if long_side < target:
        k = target / long_side
        img = img.resize((int(w * k), int(h * k)))
    return img.convert("L")


def _enhance_for_ocr(img, mode):
    """Предобработка фото и сканов: увеличение, выравнивание наклона, бинаризация.

    deskew   — только увеличение и поворот, бинаризацию делает сам Tesseract;
    norm     — фон выравнивается делением на размытую копию (тени, неровный
               свет на фото), затем порог Otsu;
    adaptive — адаптивный порог по окрестности.
    """
    import cv2
    import numpy as np
    from PIL import Image

    gray = np.asarray(img.convert("L"))
    h, w = gray.shape
    # Мелкий текст Tesseract читает плохо: длинная сторона — не меньше 3000 px.
    long_side = max(w, h)
    if long_side < 3000:
        k = 3000 / long_side
        gray = cv2.resize(gray, (int(w * k), int(h * k)), interpolation=cv2.INTER_CUBIC)
    gray = _deskew(gray)
    if mode == "deskew":
        return Image.fromarray(gray)
    if mode == "adaptive":
        gray = cv2.medianBlur(gray, 3)
        bw = cv2.adaptiveThreshold(gray, 255, cv2.ADAPTIVE_THRESH_GAUSSIAN_C, cv2.THRESH_BINARY, 41, 15)
    else:
        # Фон — сильно размытая копия после закрытия (буквы «замазываются»).
        kernel = cv2.getStructuringElement(cv2.MORPH_RECT, (25, 25))
        bg = cv2.medianBlur(cv2.morphologyEx(gray, cv2.MORPH_CLOSE, kernel), 21)
        norm = cv2.divide(gray, bg, scale=255)
        _, bw = cv2.threshold(norm, 0, 255, cv2.THRESH_BINARY + cv2.THRESH_OTSU)
    return Image.fromarray(bw)


def _deskew(gray):
    """Поворот на малый угол (до 15°) по наклону строк текста.

    Угол — медиана наклонов длинных отрезков (HoughLinesP) по контурам
    текста; большие повороты (90°/180°) определяет сам Tesseract (--psm 1).
    """
    import cv2
    import numpy as np

    h, w = gray.shape
    small_k = 1500 / max(h, w)
    small = cv2.resize(gray, (int(w * small_k), int(h * small_k))) if small_k < 1 else gray
    _, inv = cv2.threshold(small, 0, 255, cv2.THRESH_BINARY_INV + cv2.THRESH_OTSU)
    # Склеиваем буквы в строки, чтобы получить длинные горизонтальные отрезки.
    inv = cv2.dilate(inv, cv2.getStructuringElement(cv2.MORPH_RECT, (15, 1)))
    edges = cv2.Canny(inv, 50, 150)
    lines = cv2.HoughLinesP(edges, 1, np.pi / 720, threshold=100,
                            minLineLength=small.shape[1] // 4, maxLineGap=10)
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


# ---------- OCR текста: PaddleOCR ----------

def paddle_engine():
    if "paddle" not in _engines:
        os.environ.setdefault("DISABLE_MODEL_SOURCE_CHECK", "True")
        from paddleocr import PaddleOCR
        # oneDNN (mkldnn): на Intel N100 (paddle 3.0, paddleocr 3.2, 2026-10-23) фото
        # 12 Мп, уменьшенное до 2000 px, — 16 с против 56 с без него, текст тот же.
        # В шаге 4 с ним маленькая картинка шла 180–460 с (на 2026-10-23 не
        # воспроизводится: мелкие файлы — ~8 с); если это вернётся — PADDLE_MKLDNN=0.
        _engines["paddle"] = PaddleOCR(
            text_detection_model_name=os.environ.get("PADDLE_DET_MODEL", "PP-OCRv5_mobile_det"),
            text_recognition_model_name="eslav_PP-OCRv5_mobile_rec",  # кириллица (ru/uk/be)
            use_doc_orientation_classify=True,  # фото бывают повёрнуты на 90/180°
            use_doc_unwarping=False,
            use_textline_orientation=False,
            enable_mkldnn=os.environ.get("PADDLE_MKLDNN", "1") == "1",
            cpu_threads=int(os.environ.get("PADDLE_CPU_THREADS", "4")),
        )
    return _engines["paddle"]


def paddle_ocr(data: bytes, max_side: int = 0, sel=None):
    import numpy as np
    engine = paddle_engine()
    pages = []
    info = []
    t = time.time()
    images = load_images(data, max_side, sel, info)
    load_ms = int((time.time() - t) * 1000)
    for img in images:
        arr = np.asarray(img)[:, :, ::-1]  # PaddleOCR ждёт BGR
        lines = []
        for res in engine.predict(arr):
            texts = res["rec_texts"]
            boxes = res["rec_boxes"]
            items = []
            for t, b in zip(texts, boxes):
                x1, y1, x2, y2 = [float(v) for v in b]
                items.append((y1, y2, x1, t))
            lines.extend(_group_lines(items))
        pages.append("\n".join(lines))
    return {"pages": pages, "images": info, "load_ms": load_ms}


def _group_lines(items):
    """Слова с координатами -> строки текста сверху вниз, слева направо."""
    items.sort(key=lambda it: (it[0] + it[1]) / 2)
    rows = []
    for y1, y2, x1, t in items:
        cy = (y1 + y2) / 2
        h = max(y2 - y1, 1)
        if rows and abs(rows[-1]["cy"] - cy) < h * 0.5:
            rows[-1]["items"].append((x1, t))
        else:
            rows.append({"cy": cy, "items": [(x1, t)]})
    return [" ".join(t for _, t in sorted(r["items"])) for r in rows]


# ---------- текстовый слой PDF ----------

def pdf_text(data: bytes):
    if data[:5] != b"%PDF-":
        raise BadInput("это не PDF")
    import pypdfium2 as pdfium
    try:
        pdf = pdfium.PdfDocument(data)
    except Exception as e:  # noqa: BLE001
        raise BadInput("PDF не открывается: %s" % type(e).__name__)
    pages = []
    try:
        for i in range(min(len(pdf), MAX_PDF_PAGES)):
            page = pdf[i]
            tp = page.get_textpage()
            pages.append(tp.get_text_range())
            tp.close()
            page.close()
        count = len(pdf)
    finally:
        pdf.close()
    return {"pages": pages, "page_count": count}


# ---------- HTTP ----------

ROUTES = {
    "/v1/passport": ("passport", lambda data, q: recognize_passport(data, _query_int(q, "max_side"))),
    "/v1/pdf/text": ("pdf", lambda data, q: pdf_text(data)),
}


def ocr_route(data, q):
    engine = (q.get("engine") or ["tesseract"])[0]
    if engine not in ARGS.engines:
        raise LookupError("движок %s не включён" % engine)
    if engine == "tesseract":
        prep = (q.get("prep") or [ARGS.prep])[0]
        if prep not in PREP_MODES:
            raise BadInput("неизвестная предобработка %s (ожидается: %s)" % (prep, ", ".join(PREP_MODES)))
        layout = (q.get("layout") or ["auto"])[0]
        if layout not in LAYOUT_MODES:
            raise BadInput("неизвестная раскладка %s (ожидается: %s)" % (layout, ", ".join(LAYOUT_MODES)))
        return tesseract_ocr(data, prep, layout, _query_int(q, "max_side"), _query_pages(q))
    if engine == "paddle":
        return paddle_ocr(data, _query_int(q, "max_side"), _query_pages(q))
    raise LookupError("неизвестный движок %s" % engine)


def readiness_problems():
    """Что мешает обслуживать запросы: нет движков или исполняемого файла Tesseract.
    Модели (passport, paddle) грузятся лениво и здесь не проверяются."""
    problems = []
    if not ARGS.engines:
        problems.append("не включён ни один движок")
    if "tesseract" in ARGS.engines and not shutil.which(ARGS.tesseract):
        problems.append("не найден исполняемый файл Tesseract")
    return problems


class Handler(BaseHTTPRequestHandler):
    server_version = "ipeye-ocrsvc/1"

    def log_message(self, fmt, *args):  # без тела и заголовков
        sys.stderr.write("%s %s\n" % (time.strftime("%H:%M:%S"), fmt % args))

    def _send(self, status, obj):
        body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        path = urlparse(self.path).path
        if path == "/healthz":  # процесс жив, зависимости не проверяются
            self._send(200, {"status": "ok"})
            return
        if path in ("/readyz", "/health"):  # /health — прежнее имя /readyz
            problems = readiness_problems()
            body = {"status": "ok" if not problems else "unavailable",
                    "engines": sorted(ARGS.engines)}
            if problems:
                body["problems"] = problems
            self._send(200 if not problems else 503, body)
            return
        self._send(404, {"error": "not found"})

    def do_POST(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        length = int(self.headers.get("Content-Length") or 0)
        if length <= 0 or length > MAX_BODY:
            self._send(413, {"error": "пустое тело или файл больше %d МБ" % (MAX_BODY >> 20)})
            return
        data = self.rfile.read(length)
        started = time.time()
        try:
            if u.path == "/v1/ocr":
                result = ocr_route(data, q)
            elif u.path in ROUTES:
                engine, fn = ROUTES[u.path]
                if engine not in ARGS.engines:
                    self._send(501, {"error": "движок %s не включён" % engine})
                    return
                result = fn(data, q)
            else:
                self._send(404, {"error": "not found"})
                return
        except BadInput as e:
            self._send(422, {"error": str(e)})
            return
        except LookupError as e:
            self._send(501, {"error": str(e)})
            return
        except Exception as e:  # noqa: BLE001
            # Текст исключения может содержать фрагменты данных — отдаём только тип.
            self._send(500, {"error": "внутренняя ошибка: %s" % type(e).__name__})
            return
        finally:
            del data
        result["ms"] = int((time.time() - started) * 1000)
        self._send(200, result)


def main():
    global ARGS
    # Консоль Windows по умолчанию в cp1251/cp866 — сообщения сервиса пишем в UTF-8.
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except AttributeError:
            pass
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8010)
    ap.add_argument("--engines", default="passport,tesseract,pdf")
    ap.add_argument("--tesseract", default=os.environ.get("TESSERACT_CMD", "tesseract"))
    ap.add_argument("--tessdata", default=os.environ.get("TESSDATA_PREFIX", ""))
    ap.add_argument("--psm", default="1", help="режим сегментации Tesseract (1 — авто с определением ориентации)")
    ap.add_argument("--tesseract-timeout", type=int, default=60,
                    help="таймаут Tesseract на страницу, с (обычно 5–40 с); при таймауте страница "
                         "повторяется с уменьшением до %d px" % TESS_RETRY_SIDE)
    ap.add_argument("--prep", default="basic", choices=PREP_MODES,
                    help="предобработка для Tesseract по умолчанию (запрос может задать ?prep=)")
    ap.add_argument("--warmup", action="store_true", help="загрузить модели при старте")
    ARGS = ap.parse_args()
    ARGS.engines = {e.strip() for e in ARGS.engines.split(",") if e.strip()}
    if ARGS.host not in ("127.0.0.1", "localhost", "::1"):
        sys.exit("сервис принимает персональные данные и слушает только localhost")
    if ARGS.warmup:
        if "passport" in ARGS.engines:
            passport_engine()
        if "paddle" in ARGS.engines:
            paddle_engine()
    srv = HTTPServer((ARGS.host, ARGS.port), Handler)
    sys.stderr.write("ocrsvc: http://%s:%d, движки: %s\n" % (ARGS.host, ARGS.port, ", ".join(sorted(ARGS.engines))))
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
