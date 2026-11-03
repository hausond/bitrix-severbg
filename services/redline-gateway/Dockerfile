# syntax=docker/dockerfile:1.7
ARG PYTHON_IMAGE=python:3.12.9-slim-bookworm
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.6

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS builder
COPY --from=uv /uv /usr/local/bin/uv
WORKDIR /app
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never UV_PROJECT_ENVIRONMENT=/app/.venv
COPY pyproject.toml uv.lock README.md ./
RUN uv sync --frozen --no-dev --no-install-project
COPY src/ src/
RUN uv sync --frozen --no-dev --no-editable

FROM ${PYTHON_IMAGE} AS runtime
RUN groupadd -g 10001 gateway && useradd -u 10001 -g gateway -M -s /usr/sbin/nologin gateway
WORKDIR /app
ENV PATH=/app/.venv/bin:$PATH PYTHONPATH=/app/src PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 \
    REDLINE_GW_HOST=0.0.0.0 REDLINE_GW_PORT=8086 REDLINE_GW_DB_PATH=/data/redline_gateway.db
COPY --from=builder /app/.venv /app/.venv
COPY --from=builder /app/src /app/src
COPY cameras.example.yaml /app/cameras.example.yaml
RUN mkdir -p /data && chown -R gateway:gateway /data /app
USER gateway
EXPOSE 8086
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["python", "-c", "import os, urllib.request; urllib.request.urlopen('http://127.0.0.1:%s/healthz' % os.environ.get('REDLINE_GW_PORT', '8086'), timeout=3)"]
ENTRYPOINT ["python", "-m", "redline_gateway.main"]
