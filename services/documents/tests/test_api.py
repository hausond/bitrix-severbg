"""HTTP-слой: авторизация, X-Request-ID, ошибки problem+json, предел тела, null, метрики, журнал."""

import json
import logging
import uuid
from collections.abc import Iterator

import pytest
from fastapi.testclient import TestClient

from documents import jsonlog
from documents.api.metrics import Metrics
from documents.main import create_app
from tests.fakes import OTHER_TOKEN, TOKEN, FakeRecognizer, settings

AUTH = {"Authorization": f"Bearer {TOKEN}"}
MB = 1 << 20


def client(
    engines: frozenset[str] = frozenset({"passport", "tesseract", "pdf"}),
    fail: Exception | None = None,
    **overrides: object,
) -> tuple[TestClient, FakeRecognizer, Metrics]:
    metrics = Metrics()
    rec = FakeRecognizer(engines, fail, observe=metrics.observe_recognition)
    app = create_app(
        settings(**overrides),
        {"video-access": TOKEN, "tools": OTHER_TOKEN},
        recognizer=rec,
        metrics=metrics,
    )
    return TestClient(app, raise_server_exceptions=False), rec, metrics


def problem(resp: object) -> dict[str, object]:
    assert resp.headers["content-type"] == "application/problem+json"  # type: ignore[attr-defined]
    body: dict[str, object] = resp.json()  # type: ignore[attr-defined]
    assert body["type"] == "about:blank"
    assert body["request_id"] == resp.headers["x-request-id"]  # type: ignore[attr-defined]
    return body


def test_service_endpoints_without_auth() -> None:
    c, _, _ = client()
    r = c.get("/healthz")
    assert r.status_code == 200
    assert r.json() == {"status": "ok"}
    assert uuid.UUID(r.headers["x-request-id"]).version == 7
    r = c.get("/readyz")
    assert r.status_code == 200
    assert r.json() == {"status": "ok", "engines": ["passport", "pdf", "tesseract"]}
    assert c.get("/metrics").status_code == 200


def test_readyz_unavailable() -> None:
    c, _, _ = client(engines=frozenset())
    r = c.get("/readyz")
    assert r.status_code == 503
    assert r.json()["problems"] == ["не включён ни один движок"]


def test_request_id_kept_or_replaced() -> None:
    c, _, _ = client()
    rid = "0192c3a4-5b6c-7d8e-9f00-112233445566"
    assert c.get("/healthz", headers={"X-Request-ID": rid}).headers["x-request-id"] == rid
    other = c.get("/healthz", headers={"X-Request-ID": "not-a-uuid"}).headers["x-request-id"]
    assert other != "not-a-uuid"
    assert uuid.UUID(other).version == 7


@pytest.mark.parametrize(
    "headers",
    [{}, {"Authorization": "Bearer wrong"}, {"Authorization": TOKEN}, {"Authorization": "Basic x"}],
)
def test_unauthorized(headers: dict[str, str]) -> None:
    c, rec, _ = client()
    r = c.post("/v1/passport", content=b"x", headers=headers)
    assert r.status_code == 401
    assert r.headers["www-authenticate"] == "Bearer"
    assert problem(r)["code"] == "unauthorized"
    assert rec.calls == []


def test_second_caller_token_accepted() -> None:
    c, _, _ = client()
    r = c.post("/v1/pdf/text", content=b"%PDF-", headers={"Authorization": f"bearer {OTHER_TOKEN}"})
    assert r.status_code == 200


def test_passport_nulls_and_optional_fields() -> None:
    c, rec, _ = client()
    r = c.post("/v1/passport?max_side=1600", content=b"img", headers=AUTH)
    assert r.status_code == 200
    doc = r.json()["documents"][0]
    assert doc["last_name"] is None
    assert doc["middle_name"] is None
    assert doc["mrz"] is None
    assert "mrz_checksum" not in doc
    assert doc["first_name"] == "Тест"
    assert set(r.json()) == {"documents", "images", "load_ms", "ms"}
    assert rec.calls == [("passport", 3, 1600)]


def test_ocr_params_and_retries() -> None:
    c, rec, _ = client()
    r = c.post("/v1/ocr?layout=rows&max_side=2500&pages=0,2", content=b"img", headers=AUTH)
    assert r.status_code == 200
    assert r.json()["retries"] == 0
    # prep не задан — из конфига (basic).
    assert rec.calls == [("text", "tesseract", "basic", "rows", 2500, frozenset({0, 2}))]


def test_ocr_paddle_has_no_retries() -> None:
    c, _, _ = client(engines=frozenset({"paddle"}))
    r = c.post("/v1/ocr?engine=paddle", content=b"img", headers=AUTH)
    assert r.status_code == 200
    assert "retries" not in r.json()


@pytest.mark.parametrize(
    ("url", "param"),
    [
        ("/v1/ocr?engine=paddle", "engine"),
        ("/v1/ocr?engine=other", "engine"),
        ("/v1/ocr?prep=sharp", "prep"),
        ("/v1/ocr?layout=cols", "layout"),
        ("/v1/ocr?max_side=-1", "max_side"),
        ("/v1/ocr?max_side=x", "max_side"),
        ("/v1/ocr?pages=0,1,2,3,4,5,6,7,8,9,10", "pages"),
        ("/v1/ocr?pages=a", "pages"),
    ],
)
def test_validation_failed(url: str, param: str) -> None:
    c, _, _ = client()
    r = c.post(url, content=b"img", headers=AUTH)
    assert r.status_code == 400
    body = problem(r)
    assert body["code"] == "validation_failed"
    assert body["param"] == param


def test_engine_disabled_passport() -> None:
    c, _, _ = client(engines=frozenset({"paddle"}))
    r = c.post("/v1/passport", content=b"img", headers=AUTH)
    assert r.status_code == 400
    assert problem(r)["param"] == "engine"


def test_empty_body() -> None:
    c, _, _ = client()
    r = c.post("/v1/passport", content=b"", headers=AUTH)
    assert r.status_code == 400
    assert problem(r)["param"] == "body"


def test_payload_too_large_by_content_length() -> None:
    c, rec, _ = client(max_body_mb=1)
    r = c.post("/v1/passport", content=b"x" * (MB + 1), headers=AUTH)
    assert r.status_code == 413
    body = problem(r)
    assert body["code"] == "payload_too_large"
    assert body["detail"] == "файл больше 1 МБ"
    assert rec.calls == []


def test_payload_too_large_without_content_length() -> None:
    c, rec, _ = client(max_body_mb=1)

    def chunks() -> Iterator[bytes]:
        for _ in range(3):
            yield b"x" * (MB // 2)

    r = c.post("/v1/passport", content=chunks(), headers=AUTH)
    assert "content-length" not in r.request.headers
    assert r.status_code == 413
    assert rec.calls == []


def test_unknown_route_is_problem() -> None:
    c, _, _ = client()
    r = c.get("/v1/other", headers=AUTH)
    assert r.status_code == 404
    assert problem(r)["code"] == "route_not_found"


def test_internal_error_without_details(capsys: pytest.CaptureFixture[str]) -> None:
    jsonlog.configure("INFO")
    marker = "ФИО-Тестовый-Маркер"
    c, _, _ = client(fail=RuntimeError(marker))
    r = c.post("/v1/passport", content=marker.encode(), headers=AUTH)
    assert r.status_code == 500
    body = problem(r)
    assert body["code"] == "internal"
    assert body["detail"] == "RuntimeError"
    out = capsys.readouterr().out
    assert marker not in out
    assert "Traceback" not in out
    records = [json.loads(line) for line in out.splitlines() if line.strip()]
    access = [x for x in records if x["msg"] == "запрос"]
    assert access[-1]["status"] == 500
    assert access[-1]["caller"] == "video-access"
    assert access[-1]["path"] == "/v1/passport"
    assert {"time", "level", "service", "version", "request_id", "duration_ms"} <= set(access[-1])
    errors = [x for x in records if x.get("error_type") == "RuntimeError"]
    assert errors


def test_access_log_has_path_without_query(capsys: pytest.CaptureFixture[str]) -> None:
    jsonlog.configure("INFO")
    c, _, _ = client()
    c.post("/v1/ocr?pages=0&max_side=10", content=b"img", headers=AUTH)
    out = capsys.readouterr().out
    assert "max_side" not in out
    assert '"path": "/v1/ocr"' in out


def test_metrics_counters_and_histogram() -> None:
    c, _, _ = client()
    c.post("/v1/passport", content=b"img", headers=AUTH)
    c.post("/v1/passport", content=b"img")
    c.get("/v1/unknown/123")
    text = c.get("/metrics").text
    assert 'documents_http_requests_total{path="/v1/passport",status="200"} 1.0' in text
    assert 'documents_http_requests_total{path="/v1/passport",status="401"} 1.0' in text
    assert 'documents_http_requests_total{path="other",status="404"} 1.0' in text
    assert 'documents_recognition_duration_seconds_count{engine="passport"} 1.0' in text


def test_json_formatter_drops_traceback() -> None:
    try:
        raise ValueError("секрет")
    except ValueError:
        record = logging.LogRecord(
            "x", logging.ERROR, __file__, 1, "сбой", None, __import__("sys").exc_info()
        )
    line = jsonlog.JSONFormatter().format(record)
    assert "секрет" not in line
    assert json.loads(line)["error_type"] == "ValueError"


def test_access_log_survives_root_level_change(capsys: pytest.CaptureFixture[str]) -> None:
    # PaddleX при создании моделей ставит корневому логгеру WARNING.
    jsonlog.configure("INFO")
    logging.getLogger().setLevel(logging.WARNING)
    c, _, _ = client()
    c.get("/healthz")
    assert '"msg": "запрос"' in capsys.readouterr().out
