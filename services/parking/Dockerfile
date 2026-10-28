# Dockerfile для сервиса парковок и панели управления (parking / panel)
# Соответствует стандартам разработки docs/engineering-standards.md §14 (Docker)

FROM python:3.12.9-slim

# Установка системных утилит:
# - iputils-ping: для ICMP-пинга камер изнутри контейнера (cameras.py ping_icmp)
# - curl: для healthcheck-проверок
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        iputils-ping \
        curl && \
    rm -rf /var/lib/apt/lists/*

# Создание непривилегированного пользователя appuser (UID=10001, GID=10001)
RUN groupadd -g 10001 appgroup && \
    useradd -u 10001 -g appgroup -s /bin/sh -m appuser

# Рабочий каталог приложения
WORKDIR /app

# Каталоги для монтирования Docker-томов (данные SQLite, бэкапы, шаблоны и логи)
RUN mkdir -p /data /backups /import-for-camera /intercom-logs && \
    chown -R appuser:appgroup /app /data /backups /import-for-camera /intercom-logs

# Настройки окружения по умолчанию
ENV PYTHONUNBUFFERED=1 \
    PORT=8080 \
    HOST=0.0.0.0 \
    DATA_DIR=/data \
    DB_PATH=/data/dashboard.db \
    BACKUP_DIR=/backups \
    IMPORT_DIR=/import-for-camera \
    INTERCOM_LOGS_DIR=/intercom-logs \
    SESSION_FILE=/data/.session_cookie

# Копирование исходного кода проекта (только стандартная библиотека Python)
COPY --chown=appuser:appgroup dashboard/ ./dashboard/
COPY --chown=appuser:appgroup scripts/ ./scripts/
COPY --chown=appuser:appgroup intercom/ ./intercom/
COPY --chown=appuser:appgroup docs/ ./docs/
COPY --chown=appuser:appgroup .env.example ./

# Переключение на непривилегированного пользователя
USER appuser

# Объявление точек монтирования томов
VOLUME ["/data", "/backups", "/import-for-camera", "/intercom-logs"]

# Экспорт порта панели / API
EXPOSE 8080

# Проверка работоспособности (liveness probe)
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD curl -f http://127.0.0.1:${PORT}/healthz || exit 1

# Точка входа: запуск сервера управления парковками
CMD ["python", "dashboard/app.py"]
