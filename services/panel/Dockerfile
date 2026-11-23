# syntax=docker/dockerfile:1.7
# Сборка — из корня репозитория (нужны clients/python/*):
#   docker build -f services/panel/Dockerfile -t panel .
# Соответствует docs/engineering-standards.md §14 (Docker).

ARG PYTHON_IMAGE=python:3.12.9-slim-bookworm
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.6
# Версия и дата сборки (передаются из compose/CI): показываются в шапке UI и /healthz.
ARG BUILD_VERSION=dev
ARG BUILD_DATE=

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS builder
COPY --from=uv /uv /usr/local/bin/uv
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never UV_PROJECT_ENVIRONMENT=/app/.venv

WORKDIR /workspace
# Клиенты и сервис сохраняют структуру монорепозитория для путей ../../clients/python/...
COPY clients/python/parking /workspace/clients/python/parking
COPY clients/python/video_access /workspace/clients/python/video_access
COPY clients/python/bitrix_gateway /workspace/clients/python/bitrix_gateway
COPY services/panel/pyproject.toml services/panel/uv.lock services/panel/README.md services/panel/CHANGELOG.md /workspace/services/panel/

WORKDIR /workspace/services/panel
RUN uv sync --frozen --no-dev --no-install-project

COPY services/panel/src/ /workspace/services/panel/src/
COPY services/panel/intercom/ /workspace/services/panel/intercom/
RUN uv sync --frozen --no-dev --no-editable

FROM ${PYTHON_IMAGE} AS runtime
RUN groupadd -g 10001 panel && \
    useradd -u 10001 -g panel -M -s /usr/sbin/nologin panel

WORKDIR /app
ARG BUILD_VERSION=dev
ARG BUILD_DATE=
ENV PATH=/app/.venv/bin:$PATH PYTHONPATH=/app/src:/app/intercom PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 \
    PANEL_HOST=0.0.0.0 PANEL_PORT=8080 PANEL_DATA_DIR=/data \
    PANEL_DB_PATH=/data/panel.db PANEL_INTERCOM_LOGS_DIR=/intercom-logs \
    INTERCOM_BACKUP_DIR=/intercom-backups INTERCOM_IMPORT_DIR=/intercom-import \
    PANEL_BUILD_VERSION=${BUILD_VERSION} PANEL_BUILD_DATE=${BUILD_DATE}

COPY --from=builder /app/.venv /app/.venv
COPY --from=builder /workspace/services/panel/src /app/src
COPY --from=builder /workspace/services/panel/intercom /app/intercom
COPY --from=builder /workspace/services/panel/pyproject.toml /workspace/services/panel/README.md /workspace/services/panel/CHANGELOG.md ./

RUN mkdir -p /data /intercom-logs /intercom-backups /intercom-import && \
    chown -R panel:panel /app /data /intercom-logs /intercom-backups /intercom-import

USER panel
VOLUME ["/data", "/intercom-logs", "/intercom-backups", "/intercom-import"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["python", "-c", "import os, urllib.request; urllib.request.urlopen('http://127.0.0.1:%s/healthz' % os.environ.get('PANEL_PORT', '8080'), timeout=3)"]

ENTRYPOINT ["python", "-m", "panel.main"]
