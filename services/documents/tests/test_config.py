from pathlib import Path

import pytest

from documents.config import ConfigError, Settings, collect_tokens, load_settings


def test_defaults() -> None:
    s = Settings()
    assert s.engines == ["passport", "pdf", "tesseract"]
    assert (s.host, s.port) == ("127.0.0.1", 8010)
    assert s.max_body_bytes == 40 << 20
    assert s.max_pages == 10
    assert s.prep == "basic"
    assert s.tessdata_dir is None


def test_env_overrides(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("DOCUMENTS_ENGINES", "paddle")
    monkeypatch.setenv("DOCUMENTS_PORT", "8011")
    monkeypatch.setenv("DOCUMENTS_TESSDATA_DIR", "")
    monkeypatch.setenv("DOCUMENTS_PADDLE_MKLDNN", "0")
    s = load_settings()
    assert s.engines == ["paddle"]
    assert s.port == 8011
    assert s.tessdata_dir is None
    assert s.paddle_mkldnn is False


def test_env_file_and_environment_priority(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    env = tmp_path / ".env"
    env.write_text("DOCUMENTS_PORT=9001\nDOCUMENTS_PREP=norm\n", encoding="utf-8")
    monkeypatch.setenv("DOCUMENTS_PORT", "9002")
    s = load_settings(env)
    assert (s.port, s.prep) == (9002, "norm")


@pytest.mark.parametrize(
    ("name", "value"),
    [
        ("DOCUMENTS_ENGINES", "ocr"),
        ("DOCUMENTS_ENGINES", " , "),
        ("DOCUMENTS_MAX_PAGES", "11"),
        ("DOCUMENTS_PREP", "x"),
    ],
)
def test_invalid(monkeypatch: pytest.MonkeyPatch, name: str, value: str) -> None:
    monkeypatch.setenv(name, value)
    with pytest.raises(ConfigError) as e:
        load_settings()
    assert name in str(e.value)


def test_tokens() -> None:
    env = {
        "DOCUMENTS_TOKEN_VIDEO_ACCESS": " example-token-a ",
        "DOCUMENTS_TOKEN_TOOLS": "example-token-b",
        "DOCUMENTS_PORT": "1",
    }
    assert collect_tokens(env) == {"video-access": "example-token-a", "tools": "example-token-b"}


@pytest.mark.parametrize(
    ("env", "message"),
    [
        ({}, "нет ни одной переменной"),
        ({"DOCUMENTS_TOKEN_VIDEO_ACCESS": " "}, "пустой токен"),
        ({"DOCUMENTS_TOKEN_video": "example-token-a"}, "UPPER_SNAKE_CASE"),
        (
            {"DOCUMENTS_TOKEN_A": "example-token-a", "DOCUMENTS_TOKEN_B": "example-token-a"},
            "одинаковый токен",
        ),
    ],
)
def test_tokens_invalid(env: dict[str, str], message: str) -> None:
    with pytest.raises(ConfigError, match=message) as e:
        collect_tokens(env)
    assert "example-token" not in str(e.value)
