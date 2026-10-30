import pytest

from documents.domain.errors import BadInputError, EngineDisabledError
from documents.domain.lines import group_lines, tsv_rows
from documents.domain.params import parse_pages


def test_group_lines_rows_top_to_bottom_left_to_right() -> None:
    items: list[tuple[float, float, float, str]] = [
        (52, 70, 200, "Иванов"),
        (10, 30, 300, "выписка"),
        (12, 28, 10, "Учебная"),
        (50, 72, 10, "Правообладатель:"),
    ]
    assert group_lines(items) == ["Учебная выписка", "Правообладатель: Иванов"]


def test_group_lines_empty() -> None:
    assert group_lines([]) == []


def _tsv(rows: list[tuple[int, int, int, int, int, int, str]]) -> str:
    head = "\t".join(
        [
            "level",
            "page_num",
            "block_num",
            "par_num",
            "line_num",
            "word_num",
            "left",
            "top",
            "width",
            "height",
            "conf",
            "text",
        ]
    )
    lines = [head, "1\t1\t0\t0\t0\t0\t0\t0\t1000\t1000\t-1\t"]
    for block, par, line, word, left, top, text in rows:
        lines.append(f"5\t1\t{block}\t{par}\t{line}\t{word}\t{left}\t{top}\t50\t20\t95\t{text}")
    return "\n".join(lines)


def test_tsv_rows_joins_label_and_value_columns() -> None:
    # Подписи — в блоке 1, значения — в блоке 2 (Tesseract читает колонками).
    tsv = _tsv(
        [
            (1, 1, 1, 1, 10, 100, "Адрес:"),
            (1, 1, 2, 1, 10, 200, "Вид:"),
            (2, 1, 1, 1, 300, 102, "Тестовая,"),
            (2, 1, 1, 2, 400, 101, "д. 9001"),
            (2, 1, 2, 1, 300, 201, "Квартира"),
            (1, 1, 3, 1, 10, 300, " "),
        ]
    )
    assert tsv_rows(tsv) == "Адрес: Тестовая, д. 9001\nВид: Квартира"


def test_tsv_rows_skips_short_and_non_word_rows() -> None:
    assert tsv_rows("head\n4\t1\t1\n5\t1\t1\t1\t1\t1\t1") == ""


@pytest.mark.parametrize(
    ("raw", "want"),
    [
        (None, None),
        ("", None),
        ("  ", None),
        ("0,2", frozenset({0, 2})),
        (" 1 , 1,", frozenset({1})),
    ],
)
def test_parse_pages(raw: str | None, want: frozenset[int] | None) -> None:
    assert parse_pages(raw) == want


@pytest.mark.parametrize("raw", ["a", "1,x", "-1", ",".join(str(i) for i in range(11))])
def test_parse_pages_invalid(raw: str) -> None:
    with pytest.raises(BadInputError) as e:
        parse_pages(raw)
    assert e.value.param == "pages"


def test_engine_disabled_is_validation_of_engine() -> None:
    e = EngineDisabledError("paddle")
    assert e.param == "engine"
    assert "paddle" in str(e)
