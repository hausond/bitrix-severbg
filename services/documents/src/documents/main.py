"""Создание приложения FastAPI и запуск (один процесс Uvicorn).

Пример:
  documents                      # настройки — DOCUMENTS_* из окружения и ./.env
"""

import logging
import os
import sys
import threading
from collections.abc import AsyncIterator, Mapping
from contextlib import asynccontextmanager
from pathlib import Path

import uvicorn
from dotenv import dotenv_values
from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import Response
from starlette.exceptions import HTTPException

from documents import jsonlog
from documents.adapters.paddle import PaddleOptions
from documents.adapters.tesseract import Tesseract
from documents.api import problems
from documents.api.auth import Authenticator
from documents.api.metrics import Metrics
from documents.api.middleware import RequestMiddleware
from documents.api.routes import Context, recognition, service
from documents.config import ConfigError, Settings, collect_tokens, load_settings
from documents.domain.errors import BadInputError
from documents.recognition import Limits, Recognizer

log = logging.getLogger("documents")

ENV_FILE = Path(".env")


def new_recognizer(settings: Settings, metrics: Metrics) -> Recognizer:
    return Recognizer(
        engines=frozenset(settings.engines),
        tesseract=Tesseract(
            cmd=settings.tesseract_cmd,
            tessdata=settings.tessdata_dir,
            psm=settings.tesseract_psm,
            timeout=settings.tesseract_timeout,
        ),
        paddle=PaddleOptions(
            det_model=settings.paddle_det_model,
            mkldnn=settings.paddle_mkldnn,
            cpu_threads=settings.paddle_cpu_threads,
        ),
        limits=Limits(max_pages=settings.max_pages, max_unpacked=settings.docx_max_unpacked_bytes),
        observe=metrics.observe_recognition,
    )


def create_app(
    settings: Settings,
    tokens: Mapping[str, str],
    recognizer: Recognizer | None = None,
    metrics: Metrics | None = None,
) -> FastAPI:
    metrics = metrics or Metrics()
    recognizer = recognizer or new_recognizer(settings, metrics)
    ctx = Context(
        recognizer=recognizer,
        auth=Authenticator(dict(tokens)),
        metrics=metrics,
        max_body_bytes=settings.max_body_bytes,
        default_prep=settings.prep,
    )

    @asynccontextmanager
    async def lifespan(_app: FastAPI) -> AsyncIterator[None]:
        if settings.warmup:
            # Прогрев в фоне: /healthz и /readyz отвечают сразу, первый запрос ждёт модель.
            threading.Thread(target=_warmup, args=(recognizer,), daemon=True).start()
        yield

    # Контракт — api/documents.v1.yaml; встроенная схема FastAPI не публикуется.
    app = FastAPI(
        title="documents", lifespan=lifespan, openapi_url=None, docs_url=None, redoc_url=None
    )
    app.state.ctx = ctx
    app.include_router(service)
    app.include_router(recognition)
    app.add_exception_handler(problems.ProblemError, _problem_handler)  # type: ignore[arg-type]
    app.add_exception_handler(BadInputError, _bad_input_handler)  # type: ignore[arg-type]
    app.add_exception_handler(RequestValidationError, _validation_handler)  # type: ignore[arg-type]
    app.add_exception_handler(HTTPException, _http_handler)  # type: ignore[arg-type]
    app.add_middleware(RequestMiddleware, metrics=metrics)
    return app


def _warmup(recognizer: Recognizer) -> None:
    try:
        recognizer.warmup()
    except Exception as e:
        log.error("модели не загружены при старте", extra={"error_type": type(e).__name__})
        return
    log.info("модели загружены", extra={"engines": sorted(recognizer.engines)})


def _respond(request: Request, problem: problems.ProblemError) -> Response:
    rid = getattr(request.state, "request_id", None)
    return Response(
        problems.body(problem, rid),
        status_code=problem.status,
        media_type=problems.PROBLEM_JSON,
        headers=problem.headers,
    )


async def _problem_handler(request: Request, exc: problems.ProblemError) -> Response:
    return _respond(request, exc)


async def _bad_input_handler(request: Request, exc: BadInputError) -> Response:
    return _respond(request, problems.validation_failed(str(exc), exc.param))


async def _validation_handler(request: Request, exc: RequestValidationError) -> Response:
    # Только имя параметра и что ожидалось — без присланного значения.
    errors = exc.errors()
    first = errors[0] if errors else {}
    loc = [str(p) for p in first.get("loc", ())]
    param = loc[-1] if loc else "request"
    detail = f"{param}: {first.get('msg', 'неверное значение')}"
    return _respond(request, problems.validation_failed(detail, param))


async def _http_handler(request: Request, exc: HTTPException) -> Response:
    if exc.status_code == 404:
        problem = problems.ProblemError(404, "route_not_found", "Маршрут не найден")
    elif exc.status_code == 405:
        problem = problems.ProblemError(405, "method_not_allowed", "Метод не поддерживается")
    else:
        problem = problems.ProblemError(exc.status_code, "http_error", "Ошибка запроса")
    return _respond(request, problem)


def main() -> None:
    env_file = ENV_FILE if ENV_FILE.is_file() else None
    environ = {k: v for k, v in (dotenv_values(env_file) if env_file else {}).items() if v}
    environ.update(os.environ)
    try:
        settings = load_settings(env_file)
        jsonlog.configure(settings.log_level)
        tokens = collect_tokens(environ)
    except ConfigError as e:
        jsonlog.configure("INFO")
        log.error("сервис не запущен", extra={"error": str(e)})
        sys.exit(2)
    app = create_app(settings, tokens)
    log.info(
        "сервис запущен",
        extra={
            "addr": f"{settings.host}:{settings.port}",
            "engines": settings.engines,
            "callers": sorted(tokens),
        },
    )
    uvicorn.run(app, host=settings.host, port=settings.port, log_config=None, access_log=False)


if __name__ == "__main__":
    main()
