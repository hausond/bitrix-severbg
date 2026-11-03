# syntax=docker/dockerfile:1.7
# Сборка — из корня репозитория (нужны clients/python/*):
#   docker build -f services/parking/Dockerfile -t parking .
# Соответствует docs/engineering-standards.md §14 (Docker).

ARG PYTHON_IMAGE=python:3.12.9-slim-bookworm
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.6

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS builder
COPY --from=uv /uv /usr/local/bin/uv
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never UV_PROJECT_ENVIRONMENT=/app/.venv

WORKDIR /workspace
# Клиенты и сервис сохраняют структуру монорепозитория для путей ../../clients/python/...
COPY clients/python/bitrix_gateway /workspace/clients/python/bitrix_gateway
COPY clients/python/redline_gateway /workspace/clients/python/redline_gateway
COPY services/parking/pyproject.toml services/parking/uv.lock services/parking/README.md /workspace/services/parking/

WORKDIR /workspace/services/parking
RUN uv sync --frozen --no-dev --no-install-project

COPY services/parking/src/ /workspace/services/parking/src/
RUN uv sync --frozen --no-dev --no-editable

FROM ${PYTHON_IMAGE} AS runtime
RUN apt-get update && \
    apt-get install -y --no-install-recommends iputils-ping && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 10001 parking && \
    useradd -u 10001 -g parking -M -s /usr/sbin/nologin parking

WORKDIR /app
ENV PATH=/app/.venv/bin:$PATH PYTHONPATH=/app/src PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 \
    PARKING_HOST=0.0.0.0 PARKING_PORT=8081 PARKING_DATA_DIR=/data \
    PARKING_DB_PATH=/data/parking.db PARKING_BACKUP_DIR=/backups \
    PARKING_IMPORT_DIR=/import-for-camera

COPY --from=builder /app/.venv /app/.venv
COPY --from=builder /workspace/services/parking/src /app/src
COPY --from=builder /workspace/services/parking/pyproject.toml /workspace/services/parking/README.md ./

RUN mkdir -p /data /backups /import-for-camera && \
    chown -R parking:parking /app /data /backups /import-for-camera

USER parking
VOLUME ["/data", "/backups", "/import-for-camera"]
EXPOSE 8081

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["python", "-c", "import os, urllib.request; urllib.request.urlopen('http://127.0.0.1:%s/healthz' % os.environ.get('PARKING_PORT', '8081'), timeout=3)"]

ENTRYPOINT ["python", "-m", "parking.main"]
