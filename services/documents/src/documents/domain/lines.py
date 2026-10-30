"""Сборка строк текста из слов с координатами (Tesseract TSV, PaddleOCR).

Алгоритм перенесён из ocrsvc без изменений: от него зависит разбор выписок ЕГРН.
"""

# Слово или фрагмент строки: (y1, y2, x1, текст).
Item = tuple[float, float, float, str]


def group_lines(items: list[Item]) -> list[str]:
    """Слова с координатами → строки текста сверху вниз, слева направо.

    Порядок items меняется (сортировка на месте, как в ocrsvc).
    """
    items.sort(key=lambda it: (it[0] + it[1]) / 2)
    rows: list[tuple[float, list[tuple[float, str]]]] = []
    for y1, y2, x1, text in items:
        cy = (y1 + y2) / 2
        h = max(y2 - y1, 1)
        if rows and abs(rows[-1][0] - cy) < h * 0.5:
            rows[-1][1].append((x1, text))
        else:
            rows.append((cy, [(x1, text)]))
    return [" ".join(t for _, t in sorted(words)) for _, words in rows]


def tsv_rows(tsv: str) -> str:
    """TSV Tesseract → текст строками страницы.

    Tesseract режет таблицу выписки на блоки-колонки и выдаёт сначала все
    подписи, потом все значения. Здесь строки Tesseract (block/par/line)
    собираются в строки страницы по вертикали и идут слева направо — подпись
    и значение снова оказываются рядом (как у PaddleOCR).
    """
    lines: dict[tuple[str, str, str, str], _Line] = {}
    for row in tsv.splitlines()[1:]:
        f = row.split("\t")
        if len(f) < 12 or f[0] != "5" or not f[11].strip():
            continue
        key = (f[1], f[2], f[3], f[4])
        left, top, height = int(f[6]), int(f[7]), int(f[9])
        ln = lines.setdefault(key, _Line(x=left, y1=top, y2=top + height))
        ln.x = min(ln.x, left)
        ln.y1 = min(ln.y1, top)
        ln.y2 = max(ln.y2, top + height)
        ln.words.append((left, f[11]))
    items: list[Item] = []
    for ln in lines.values():
        text = " ".join(w for _, w in sorted(ln.words))
        items.append((ln.y1, ln.y2, ln.x, text))
    return "\n".join(group_lines(items))


class _Line:
    """Строка Tesseract: левый край, верх и низ, слова (x, текст)."""

    __slots__ = ("words", "x", "y1", "y2")

    def __init__(self, x: int, y1: int, y2: int) -> None:
        self.x = x
        self.y1 = y1
        self.y2 = y2
        self.words: list[tuple[int, str]] = []
