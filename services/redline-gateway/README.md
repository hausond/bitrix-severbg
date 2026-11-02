# redline-gateway — Шлюз к камерам Redline (ANPR/LPR)

Микросервис шлюза для взаимодействия с контроллерами и камерами Redline (`services/redline-gateway`).
Реализует спецификацию REST API [api/redline-gateway.v1.yaml](../../api/redline-gateway.v1.yaml).

## Назначение

- Управление сессиями камер Redline в оперативной памяти (без файлов на диске).
- Строгая сериализация запросов к каждой камере (один запрос одновременно) под мьютексом для исключения гонок.
- Защита от аппаратной блокировки IP камеры на 180 секунд: контроль неудачных входов, кулдаун, ограничение автоматических повторов (не более 1 раза).
- Защита от непреднамеренной записи (`REDLINE_GW_WRITE_MODE=off|test_plates|all`).
- Идемпотентность мутирующих операций (`Idempotency-Key`) на базе локальной SQLite БД со сроком хранения не менее 24 часов.
- Предоставление стандартизованного REST API по стандарту проекта (§6) с форматом ошибок RFC 9457 (`application/problem+json`).

## Запуск сервиса

### Локально через uv:
```bash
cd services/redline-gateway
uv sync
uv run python -m redline_gateway.main
```

### Запуск тестов:
```bash
uv run pytest
```

### Проверка типов и линтеров:
```bash
uv run ruff check .
uv run mypy --strict src tests
```

## Переменные окружения

| Переменная | Описание | По умолчанию |
|---|---|---|
| `REDLINE_GW_HOST` | IP-адрес для прослушивания | `127.0.0.1` (в Docker `0.0.0.0`) |
| `REDLINE_GW_PORT` | Порт сервиса | `8086` |
| `REDLINE_GW_CAMERAS_PATH` | Путь к файлу со списком камер YAML | `cameras.yaml` |
| `REDLINE_GW_DB_PATH` | Путь к локальной SQLite БД идемпотентности | `data/redline_gateway.db` |
| `REDLINE_GW_CAMERA_USER` | Логин к камерам по умолчанию | `admin` |
| `REDLINE_GW_CAMERA_PASSWORD` | Пароль к камерам по умолчанию | — |
| `REDLINE_GW_WRITE_MODE` | Режим записи: `off`, `test_plates`, `all` | `off` |
| `REDLINE_GW_TEST_PLATES` | Список тестовых номеров (только с цифрами 000) | `A000AA00` |
| `REDLINE_GW_TOKEN_<CALLER>` | Bearer-токен вызывающего сервиса (например `REDLINE_GW_TOKEN_PARKING`) | — |
| `REDLINE_GW_LOG_LEVEL` | Уровень логирования (`DEBUG`, `INFO`, `WARN`, `ERROR`) | `INFO` |

## Специфика камер Redline

1. **HTTP Digest авторизация:** Камера ожидает стандартный Digest (MD5). Несмотря на `userhash="true"` в challenge, имя пользователя передаётся открыто (`userhash_mode="off"`).
2. **Сессионные токены:** При успешном логине возвращаются заголовок `X-csrftoken` и `Set-Cookie: session=...`. Оба значения должны передаваться во всех последующих запросах.
3. **Аппаратная блокировка IP:** После 3 неверных логинов камера блокирует IP клиента на 180 секунд (`login_failed_or_block`). Шлюз активирует кулдаун и возвращает 503 `upstream_unavailable` с заголовком `Retry-After`.
4. **Коды результатов:**
   - `Result: 0` — успешная операция.
   - `Result: -2` — номер уже существует (для добавления трактуется как успех с обновлением данных).
   - `Result: -10` — ошибка параметров.
