"""Маршруты: служебные (без авторизации) и распознавание (Bearer).

Распознавание синхронное и долгое — оно идёт в пуле потоков, а служебные
эндпоинты отвечают из цикла событий и во время распознавания.
"""

import time
from typing import Annotated

from fastapi import APIRouter, Depends, Query, Request
from fastapi.responses import JSONResponse, Response
from starlette.concurrency import run_in_threadpool

from documents.api import problems, schemas
from documents.api.auth import Authenticator
from documents.api.metrics import Metrics
from documents.domain.params import Layout, Prep, TextEngine, parse_pages
from documents.recognition import Recognizer

JSON = "application/json; charset=utf-8"


class Context:
    """Зависимости маршрутов (собираются в main.create_app)."""

    def __init__(
        self,
        recognizer: Recognizer,
        auth: Authenticator,
        metrics: Metrics,
        max_body_bytes: int,
        default_prep: Prep,
    ) -> None:
        self.recognizer = recognizer
        self.auth = auth
        self.metrics = metrics
        self.max_body_bytes = max_body_bytes
        self.default_prep: Prep = default_prep


def context(request: Request) -> Context:
    ctx: Context = request.app.state.ctx
    return ctx


Ctx = Annotated[Context, Depends(context)]


def require_caller(request: Request, ctx: Ctx) -> str:
    """Проверка Bearer до чтения тела; имя вызывающего — в журнал запроса."""
    caller = ctx.auth.caller(request.headers.get("authorization"))
    request.state.caller = caller
    return caller


async def read_document(request: Request, ctx: Ctx) -> bytes:
    """Тело запроса с пределом: по Content-Length — до чтения, без него — при чтении."""
    limit = ctx.max_body_bytes
    declared = request.headers.get("content-length")
    if declared is not None:
        try:
            size = int(declared)
        except ValueError:
            raise problems.validation_failed("неверный Content-Length", "body") from None
        if size > limit:
            raise problems.payload_too_large(limit >> 20)
    chunks: list[bytes] = []
    total = 0
    async for chunk in request.stream():
        total += len(chunk)
        if total > limit:
            raise problems.payload_too_large(limit >> 20)
        chunks.append(chunk)
    if total == 0:
        raise problems.validation_failed("пустое тело: ожидается файл документа", "body")
    return b"".join(chunks)


Document = Annotated[bytes, Depends(read_document)]
MaxSide = Annotated[int, Query(ge=0)]

service = APIRouter()
recognition = APIRouter(prefix="/v1", dependencies=[Depends(require_caller)])


@service.get("/healthz")
async def healthz() -> JSONResponse:
    return JSONResponse(schemas.Health().model_dump(mode="json"), media_type=JSON)


@service.get("/readyz")
async def readyz(ctx: Ctx) -> JSONResponse:
    found = ctx.recognizer.readiness_problems()
    body = schemas.Readiness(
        status="unavailable" if found else "ok",
        engines=sorted(ctx.recognizer.engines),
        problems=found or None,
    )
    return JSONResponse(
        body.model_dump(mode="json"), status_code=503 if found else 200, media_type=JSON
    )


@service.get("/metrics")
async def metrics(ctx: Ctx) -> Response:
    return Response(ctx.metrics.render(), media_type="text/plain; version=0.0.4; charset=utf-8")


@recognition.post("/passport")
async def passport(ctx: Ctx, data: Document, max_side: MaxSide = 0) -> JSONResponse:
    started = time.monotonic()
    result = await run_in_threadpool(ctx.recognizer.passport, data, max_side)
    return _json(schemas.passport(result, _ms(started)))


@recognition.post("/ocr")
async def ocr(
    ctx: Ctx,
    data: Document,
    engine: TextEngine = "tesseract",
    prep: Prep | None = None,
    layout: Layout = "auto",
    max_side: MaxSide = 0,
    pages: Annotated[str | None, Query()] = None,
) -> JSONResponse:
    selected = parse_pages(pages)
    started = time.monotonic()
    result = await run_in_threadpool(
        ctx.recognizer.text, data, engine, prep or ctx.default_prep, layout, max_side, selected
    )
    return _json(schemas.ocr(result, _ms(started)))


@recognition.post("/pdf/text")
async def pdf_text(ctx: Ctx, data: Document) -> JSONResponse:
    started = time.monotonic()
    result = await run_in_threadpool(ctx.recognizer.pdf_text, data)
    return _json(schemas.pdf_text(result, _ms(started)))


def _ms(started: float) -> int:
    return int((time.monotonic() - started) * 1000)


def _json(
    model: schemas.PassportResult | schemas.OCRResult | schemas.PDFTextResult,
) -> JSONResponse:
    return JSONResponse(model.model_dump(mode="json"), media_type=JSON)
