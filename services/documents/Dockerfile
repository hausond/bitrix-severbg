# syntax=docker/dockerfile:1.7
# Сборка — из каталога сервиса; две цели одного кода (наборы зависимостей конфликтуют):
#   docker build --target main   -t documents:main   services/documents   # паспорт, Tesseract, PDF (:8010)
#   docker build --target paddle -t documents:paddle services/documents   # PaddleOCR (:8011)
# Модели распознавания скачиваются при сборке, при старте сеть не нужна. Секретов в
# образе нет: токены вызывающих — переменные окружения контейнера (DOCUMENTS_TOKEN_<CALLER>).
# Файлы документов — только в памяти; /tmp в контейнере монтируется как tmpfs (compose).

ARG PYTHON_IMAGE=python:3.12.14-slim-trixie
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.6

FROM ${UV_IMAGE} AS uv

# ---------- зависимости: общий шаг ----------
FROM ${PYTHON_IMAGE} AS deps
COPY --from=uv /uv /usr/local/bin/uv
# git — для russian_docs_ocr (закреплён коммитом в uv.lock).
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates && \
    rm -rf /var/lib/apt/lists/*
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never UV_PROJECT_ENVIRONMENT=/app/.venv
WORKDIR /app
COPY pyproject.toml uv.lock README.md ./

# ---------- основной набор: RussianDocsOCR, Tesseract, PDF ----------
FROM deps AS build-main
RUN uv sync --frozen --no-dev --extra main --no-install-project
COPY src/ src/
RUN uv sync --frozen --no-dev --no-editable --extra main && \
    # Веса RussianDocsOCR: список и sha256 — в models.lock.json закреплённого коммита.
    /app/.venv/bin/rdocs-fetch-models
# rus.traineddata — tessdata_best, тег 4.1.0 (тот же файл, что в установке на Windows).
ADD --checksum=sha256:b617eb6830ffabaaa795dd87ea7fd251adfe9cf0efe05eb9a2e8128b7728d6b6 \
    https://raw.githubusercontent.com/tesseract-ocr/tessdata_best/e2aad9b983032bb1beff9133104a67cdbb87ca4d/rus.traineddata \
    /opt/tessdata/rus.traineddata

# ---------- набор PaddleOCR ----------
FROM deps AS build-paddle
# Загрузка моделей ниже импортирует cv2 (opencv-contrib-python, сборка с GUI) и paddle: те же системные
# библиотеки, что в итоговом образе paddle.
RUN apt-get update && apt-get install -y --no-install-recommends libgomp1 libgl1 libglib2.0-0t64 && \
    rm -rf /var/lib/apt/lists/*
RUN uv sync --frozen --no-dev --extra paddle --no-install-project
COPY src/ src/
ENV PADDLE_PDX_CACHE_HOME=/opt/paddlex
RUN uv sync --frozen --no-dev --no-editable --extra paddle && \
    # Модели PaddleOCR (те же имена, что в adapters/paddle.py) — в /opt/paddlex.
    /app/.venv/bin/python -c "from documents.adapters.paddle import PaddleModel, PaddleOptions; \
PaddleModel(PaddleOptions(det_model='PP-OCRv5_mobile_det', mkldnn=True, cpu_threads=1)).load()"

# ---------- общий вид итоговых образов ----------
FROM ${PYTHON_IMAGE} AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends libgomp1 && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 10001 documents && useradd -u 10001 -g documents -M -s /usr/sbin/nologin documents
WORKDIR /app
# MALLOC_ARENA_MAX=2: ограничивает число glibc-арен. При многопоточном
# распознавании растры (десятки МБ) выделяются в разных аренах, и освобождённая
# память не возвращается ОС — RSS «прилипает» к пику. Двух арен достаточно.
ENV PATH=/app/.venv/bin:$PATH PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 TMPDIR=/tmp \
    MALLOC_ARENA_MAX=2 DOCUMENTS_HOST=0.0.0.0
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD ["python", "-c", "import os, urllib.request; urllib.request.urlopen('http://127.0.0.1:%s/healthz' % os.environ['DOCUMENTS_PORT'], timeout=3)"]
ENTRYPOINT ["python", "-m", "documents.main"]

FROM runtime AS paddle
# opencv-contrib-python (зависимость PaddleX) — сборка с GUI: нужны libGL и glib.
RUN apt-get update && apt-get install -y --no-install-recommends libgl1 libglib2.0-0t64 &&     rm -rf /var/lib/apt/lists/*
COPY --from=build-paddle /app/.venv /app/.venv
COPY --from=build-paddle /opt/paddlex /opt/paddlex
ENV DOCUMENTS_ENGINES=paddle DOCUMENTS_PORT=8011 DOCUMENTS_WARMUP=true \
    PADDLE_PDX_CACHE_HOME=/opt/paddlex
USER documents:documents
EXPOSE 8011

# Последняя цель — сборка без --target даёт основной образ.
FROM runtime AS main
# Tesseract из Debian (trixie — 5.5) с eng и osd; rus — из tessdata_best.
RUN apt-get update && apt-get install -y --no-install-recommends tesseract-ocr && \
    rm -rf /var/lib/apt/lists/*
COPY --from=build-main /opt/tessdata/rus.traineddata /opt/tessdata/rus.traineddata
RUN cp /usr/share/tesseract-ocr/5/tessdata/eng.traineddata /usr/share/tesseract-ocr/5/tessdata/osd.traineddata \
    /opt/tessdata/
COPY --from=build-main /app/.venv /app/.venv
ENV DOCUMENTS_ENGINES=passport,tesseract,pdf DOCUMENTS_PORT=8010 DOCUMENTS_WARMUP=true \
    DOCUMENTS_TESSERACT_CMD=tesseract DOCUMENTS_TESSDATA_DIR=/opt/tessdata
USER documents:documents
EXPOSE 8010
