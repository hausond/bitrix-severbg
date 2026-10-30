"""Маршруты и параметры запроса совпадают с контрактом api/documents.v1.yaml."""

from pathlib import Path
from typing import Any

import yaml
from fastapi.routing import APIRoute

from documents.api.routes import recognition, service

CONTRACT = Path(__file__).resolve().parents[3] / "api" / "documents.v1.yaml"


def _contract() -> dict[str, Any]:
    spec: dict[str, Any] = yaml.safe_load(CONTRACT.read_text(encoding="utf-8"))
    return spec


def _query_params(spec: dict[str, Any], op: dict[str, Any]) -> set[str]:
    names: set[str] = set()
    for p in op.get("parameters", []):
        if "$ref" in p:
            p = spec["components"]["parameters"][p["$ref"].rsplit("/", 1)[-1]]
        if p["in"] == "query":
            names.add(p["name"])
    return names


def test_routes_match_contract() -> None:
    spec = _contract()
    routes = {
        (r.path, m.lower()): r
        for r in [*service.routes, *recognition.routes]
        if isinstance(r, APIRoute)
        for m in r.methods or ()
    }
    assert {p for p, _ in routes if p.startswith("/v1/")} <= {
        r.path for r in recognition.routes if isinstance(r, APIRoute)
    }
    want = {
        (path, method)
        for path, item in spec["paths"].items()
        for method in item
        if method != "parameters"
    }
    assert set(routes) == want
    for (path, method), route in routes.items():
        op = spec["paths"][path][method]
        got = {p.name for p in route.dependant.query_params}
        assert got == _query_params(spec, op), path
        secured = op.get("security", spec["security"]) != []
        # Bearer — у роутера recognition (require_caller), у service его нет.
        assert secured == (route in recognition.routes), path


def test_problem_codes_documented() -> None:
    codes = _contract()["components"]["schemas"]["ProblemDetails"]["properties"]["code"][
        "description"
    ]
    for code in ("validation_failed", "unauthorized", "payload_too_large", "internal"):
        assert code in codes
