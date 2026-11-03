# parking-integration

Интеграция парковочной / распознающей системы (ANPR, Redline Client) с **Битрикс24 (облако)**.

## Цель

1. **Автоматическое добавление номеров в камеры по заявкам** из Битрикс24.
2. **Полная выгрузка всех номеров** (сейчас сохраняется только текущая страница списка).

## Ключевая архитектура

```
┌─────────────────┐     REST API      ┌──────────────────────┐     LAN      ┌──────────────────┐
│  Битрикс24      │ <==== HTTPS ====> │  MIDDLEWARE (VPS/ПК  │ <==========> │  Redline Client  │
│  (облако)       │   webhook/API     │  в сети парковки)    │  любой протокол│  / ANPR-камера   │
└─────────────────┘                   └──────────────────────┘              └──────────────────┘
        заявки на номера                    синхронизация                       whitelist
```

> **Облачный Битрикс24 не имеет доступа к локальной сети парковки.**
> Поэтому прямое подключение «Битрикс → камера» невозможно — обязателен
> посредник (middleware), размещённый в одной сети с Redline/камерой.

## Состав проекта

- [`docs/01_camera_access_options.md`](docs/01_camera_access_options.md) — варианты подключения к камере (A–F).
- [`docs/02_export_pagination_problem.md`](docs/02_export_pagination_problem.md) — проблема выгрузки «только одна страница».
- [`docs/03_plan.md`](docs/03_plan.md) — поэтапный план работ.
- [`docs/04_middleware_placement.md`](docs/04_middleware_placement.md) — где разместить посредник.
- [`docs/05_architecture.md`](docs/05_architecture.md) — детальная архитектура middleware (диаграммы, потоки, стек).
- [`docs/06_redline_api.md`](docs/06_redline_api.md) — **карта и протокол REST API камеры Redline** (Digest-логин, эндпоинты номеров).
- [`docs/07_field_mapping.md`](docs/07_field_mapping.md) — карта полей `PlateInfo` и персональные данные жильцов (ФИО/телефон/e-mail).
- [`docs/08_business_process.md`](docs/08_business_process.md) — процесс заявок (добавить/удалить/сменить номер) и проверка права владения.
- [`docs/09_existing_bitrix_service.md`](docs/09_existing_bitrix_service.md) — существующий Go-сервис `ipeye-access`: методы Битрикс24, архитектура и точка интеграции камеры.
- [`docs/10_camera_integration_plan.md`](docs/10_camera_integration_plan.md) — **план встраивания камеры** в сервис (файлы, шаги, связь с PASS и houses.yaml).
- [`docs/11_parking_bitrix_fields.md`](docs/11_parking_bitrix_fields.md) — **воронка «ПАРКИНГ-автооткрытие», поля и определение услуги** (живые данные портала).
- [`docs/12_verification.md`](docs/12_verification.md) — **отчёт проверки**: доступность 3 камер, API, Битрикс, артефакты.
- [`docs/13_plate_format_rules.md`](docs/13_plate_format_rules.md) — **формат госномера**: нормализация, требования к форме Битрикс24.
- [`scripts/b24_client.py`](scripts/b24_client.py) — **клиент API Битрикс24** и выбор транспорта (`B24_TRANSPORT`, раздел «Битрикс24 и данные видео: переключатели»):
  - Token Bucket Rate Limiter: 1 запрос/с по умолчанию (`PARKING_B24_RATE`, не больше 2) — переходный лимит, пока `bitrix-gateway` тоже работает с 1 запросом/с.
  - Защита белым списком (`B24_WRITE_WHITELIST`) перед любыми мутирующими операциями — только в режиме `direct`.
  - Идемпотентность (`verify_idempotent`): автоматическая верификация через `get_deal` при сетевых таймаутах и ошибках HTTP 504.
- [`scripts/b24_gateway.py`](scripts/b24_gateway.py) — тот же интерфейс воронки 1 через `bitrix-gateway` (клиент `clients/python/bitrix_gateway`).
- [`dashboard/video_source.py`](dashboard/video_source.py) — данные видео для панели: база `video-access` или его API (`VIDEO_DATA_SOURCE`).
- [`dashboard/`](dashboard/README.md) — **панель управления и воркер парковок**:
  - `domain.py`: чистая доменная бизнес-логика (нормализация номеров, правила стадий, вычисление дельт add/remove/change, маскирование ПДн), 100% покрыта тестами `test_domain.py`.
  - `redline_manager.py`: централизованный менеджер сессий и подключений к камерам Redline (in-memory сессии, мьютекс сериализации на камеру, защита от бана IP на 180 с), покрыт тестами `test_redline_manager.py`.
  - `services.py`: изоляция фоновых служб (`BackgroundMonitor`, координатор `BackgroundServices`, планировщик бэкапов), покрыта тестами `test_services.py`.
  - `sync.py`: движок автодобавления номеров в камеры (воркер-оркестратор, идемпотентная обработка перевода сделок).
  - `app.py`: HTTP-сервер, REST API v1, аутентификация и RBAC, сессии.
  - `test_b24_limiter.py`: интеграционные и юнит-тесты Rate Limiter и идемпотентности.
  - `test_env_config.py`: тесты конфигурации через окружение, кроссплатформенности и Docker-готовности.
  - `test_openapi_spec.py`: тесты контракта OpenAPI 3.1 и эндпоинта метрик Prometheus.
  - `structured_logger.py`: структурированное JSON-логирование в stdout, генератор UUIDv7 и маскирование ПДн (../../docs/engineering-standards.md §9, §10).
  - `test_structured_logging.py`: тесты валидности UUIDv7, JSON-логов и фильтрации ПДн.
- [`../../api/panel.v1.yaml`](../../api/panel.v1.yaml) — **спецификация OpenAPI 3.1.0**: формальное описание REST API v1, схемы RFC 9457 и RBAC.
- [`Dockerfile`](Dockerfile) и [`deploy/docker-compose.parking.yml`](deploy/docker-compose.parking.yml) — контейнеризация для Linux/Docker (../../docs/engineering-standards.md §14).

## Модернизация и интеграция (Шаг 1: REST API v1 и подготовка к One Dashboard)

Проект приведён в соответствие со стандартами репозитория [`docs/engineering-standards.md`](../../docs/engineering-standards.md) для подготовки к объединению с сервисом видеонаблюдения:

1. **Версионирование REST API (`/api/v1/parking/...`):**
   * Все эндпоинты дашборда теперь имеют стандартный префикс `/api/v1/parking/*` для бесшовной маршрутизации через API Gateway.
   * Сохранена 100% обратная совместимость со старыми эндпоинтами `/api/*`.
2. **Трассировка запросов (`X-Request-ID`):**
   * Сервер считывает входящий заголовок `X-Request-ID` или автоматически генерирует UUIDv4.
   * Идентификатор возвращается в заголовках ответов и фиксируется во всех системных логах.
3. **Стандарт ошибок RFC 9457 Problem Details:**
   * Все ошибки возвращаются в формате `application/problem+json` с полями `type`, `title`, `status`, `code`, `detail`, `request_id`.
4. **Служебные проверки здоровья (§6.6):**
   * `GET /healthz` — liveness-проба (процесс запущен и принимает HTTP-запросы).
   * `GET /readyz` — readiness-проба (проверка работоспособности SQLite-хранилища и фонового воркера).
5. **Безопасность параллельного доступа SQLite:**
   * Включены `PRAGMA journal_mode=WAL;`, `PRAGMA busy_timeout=5000;`, `PRAGMA foreign_keys=ON;` для устранения риска взаимных блокировок базы данных.
6. **Адаптация фронтенда (`ui.html`):**
   * Все вызовы интерфейса переведены на относительный префикс `API_BASE = '/api/v1/parking'`.
   * Каждый AJAX-запрос из браузера снабжается уникальным идентификатором `X-Request-ID`.

## Единый пульт управления One Dashboard (Шаг 2)

В интерфейсе реализовано разделение на ключевые подсистемы управляющей компании под единой шапкой:

1. **🅿️ Парковки:** белые списки камер Redline, мониторинг, синхронизация с Битрикс24 и бэкапы.
2. **📹 Видеонаблюдение:** онлайн-статус связки с Go-сервисом `services/video-access`, облаком IPEYE и OCR-движком (RussianDocs/PaddleOCR). Таблица верификации сделок (вердикты `PASS` / `REVIEW` / `FAIL`), реестр псевдопользователей IPEYE и журнал конечного автомата.
3. **🚪 Домофония:** SIP-панели Beward DKS20211, сбор логов событий и база распознавания лиц.
4. **⚙️ Система и Аудит:** сводный мониторинг всех задействованных портов и служб (Паркинг :8080, Видео :8082, OCR :8011, CRM) и сквозной журнал аудита.

## Разделение сервисов и шлюзы (шаг 10.7b)

В шаге 10.7b сервис парковок полностью отделён от веб-панели управления (`services/panel`):
- **Свой сервер и REST API:** FastAPI на порту **8081** (`PARKING_PORT`) по спецификации `api/parking.v1.yaml` (OpenAPI 3.1):
  - `GET /v1/cameras`, `GET /v1/cameras/{id}/plates` — снимок госномеров с камер;
  - `GET /v1/deals`, `GET /v1/operations` — заявки и журнал операций автодобавления;
  - `GET /v1/backups`, `GET /v1/backups/{filename}`, `POST /v1/backups`, `POST /v1/backups/{filename}/restore` — управление бэкапами;
  - `GET /v1/sync/status`, `POST /v1/sync/trigger` — управление фоновым воркером;
  - `POST /v1/actions/add`, `POST /v1/actions/remove`, `POST /v1/actions/change` — ручные операции с камерами;
  - `GET /v1/reports/sales`, `GET /v1/diagnostics` — отчеты по продажам парковок и диагностика.
- **Своя база данных (`data/parking.db`):** SQLite в режиме WAL (`src/parking/store/migrations/0001_init.sql`).
- **Переход на `bitrix-gateway`:** `sales.py` (статистика продаж парковочных мест) и `diagnostics.py` (проверка прав и доступности CRM) переведены на вызовы `bitrix-gateway` через Python-клиент `clients/python/bitrix_gateway`. Прямых обращений к порталу больше нет.
- **Исправление проверки C1:WON:** если перед переводом заявки в `C1:WON` не удалось прочитать стадию сделки из Битрикс24, заявка **не помечается** выполненной, а остаётся в очереди для повторной обработки в следующем цикле.
- **Авторизация:** Bearer-токен `PARKING_TOKEN_PANEL` (панель передаёт его как `PANEL_PARKING_TOKEN`).

### Быстрый старт сервиса парковок:

```bash
cd services/parking
uv sync
.venv/Scripts/python -m parking.main
```

### Запуск фонового воркера отдельно (теневой / разовый):

```bash
.venv/Scripts/python -m parking.sync --once --dry-run --stage all --limit 50
```

### Перенос данных из прежней `dashboard.db`:

```bash
.venv/Scripts/python -m parking.tools.import_dashboard_db --src path/to/dashboard.db
```

## Битрикс24 и данные видео: переключатели (шаг 10.7a)

Два переключателя, оба по умолчанию в прежнем поведении. Проверяются при старте панели (`dashboard/app.py`) и
`dashboard/sync.py`: ошибка настройки — процесс не стартует (код 2) и пишет, какой параметр неверен (без значения
секрета); недоступный сервис — только предупреждение, панель работает.

| Переменная | Значения | Что делает |
|---|---|---|
| `B24_TRANSPORT` | `direct` (по умолчанию), `gateway` | воронка 1 (`sync.py`, обновление заявок в панели): напрямую по вебхуку или через `bitrix-gateway` |
| `PARKING_BITRIX_GW_URL` | `http://127.0.0.1:8083` | адрес `bitrix-gateway` (режим `gateway`) |
| `PARKING_BITRIX_GW_TOKEN` | — | токен парковок; у шлюза тот же — `BITRIX_GW_TOKEN_PARKING` (**секрет**) |
| `PARKING_BITRIX_GW_TIMEOUT` | `30` | таймаут запроса к шлюзу, с (шлюз сам ждёт слот лимита и сверяет стадию после сбоя записи) |
| `PARKING_B24_RATE` | `1` | лимит прямого клиента, запросов/с (больше 0, не больше 2) |
| `VIDEO_DATA_SOURCE` | `db` (по умолчанию), `api` | раздел «Видеонаблюдение» панели: база `video-access` или его API |
| `VIDEO_ACCESS_URL` | `http://127.0.0.1:8082` | адрес `video-access` |
| `PANEL_VIDEO_ACCESS_TOKEN` | — | токен панели; у `video-access` тот же — `VIDEO_ACCESS_TOKEN_PANEL` (**секрет**) |
| `PANEL_VIDEO_ACCESS_TIMEOUT` | `10` | таймаут запроса к `video-access`, с |

Режимы `gateway` и `api` используют сгенерированные клиенты `clients/python/bitrix_gateway` и
`clients/python/video_access` (берутся из монорепозитория, если пакеты не установлены). Им нужны `httpx` (BSD-3) и
`attrs` (MIT) — единственные сторонние зависимости парковок, только для этих режимов; в `direct`/`db` по-прежнему
хватает стандартной библиотеки:

```bash
py -3.12 -m pip install "httpx>=0.23.1,<0.29.0" "attrs>=22.2.0"
```

**`B24_TRANSPORT=gateway`.** Чтение воронки 1 — `listDeals` (одна страница до 50 сделок, как у прямого клиента),
`getDeal`, `getContact`; перевод в `C1:WON` — `PATCH /v1/deals/{id}/stage` с ключом
`parking:deal:<id>:move-stage-C1-WON:<попытка>`. Белый список сделок (`deal_ids`) и режим записи — в политике
шлюза для вызывающего `parking` (`services/bitrix-gateway/policy.example.yaml`: перевод в `C1:WON` разрешён, запись
`off`); `B24_WRITE_WHITELIST` в этом режиме не применяется — при старте подсказка перенести список в `deal_ids`. Отказ защиты шлюза (`403 forbidden_by_guard`) — аварийная остановка, как
отказ белого списка раньше. `504 outcome_unknown` и обрыв после отправки не повторяются: стадия сверяется чтением
сделки; совпала — успех, нет — аварийная остановка, а номер попытки (`deals.won_attempt`) увеличивается: шлюз хранит
ответ `504` под старым ключом 24 ч, и следующий запуск после разбора пойдёт с новым ключом. Лимит портала держит
шлюз.

Пока в портал напрямую ходят статистика продаж (`dashboard/sales.py`), диагностика (`dashboard/diagnostics.py`) и
домофония (`intercom/autoadd.py`) — им нужен `B24_WEBHOOK_URL` и в режиме `gateway`; они делят лимит
`PARKING_B24_RATE` (вместе со шлюзом ≤ 2 запросов/с).

**`VIDEO_DATA_SOURCE=api`.** `GET /v1/status` (счётчики, режим, зависимости), `GET /v1/requests` (все страницы,
сортировка по сделке — как в режиме `db`), `GET /v1/journal`, `POST /v1/cycles` (кнопка «запустить цикл»; ключ
`panel:cycle:<X-Request-ID запроса панели>:start`; цикл уже идёт — `409` с сообщением). Формат ответов панели тот же,
что в режиме `db` (`ui.html` не менялся). Отличия от `db`: коды причин — в порядке API (по алфавиту), в статусе есть
`deploy_role`, а подсистемы — по зависимостям из `/v1/status`. Режим `db` читает базу `video-access` только на
чтение и остаётся на время A/B.

Перегенерация клиента `video_access` (openapi-python-client 0.29.1 и `ruff` во временном venv; README клиента
привести к `example-token`, как у `bitrix_gateway`):

```bash
openapi-python-client generate --path api/video-access.v1.yaml --config services/parking/openapi-python-client.video-access.yaml --output-path clients/python/video_access --meta uv --overwrite
```

## Работа с номерами (проверено на живой камере)

```bash
HOST=11.100.24.18

# 1) Логин (один раз; сессия кэшируется в services/parking/.session_cookie)
py -3 scripts/redline_api.py $HOST login -U admin -P <пароль>

# 2) Полная выгрузка списка (решает проблему «одной страницы»)
py -3 scripts/redline_api.py $HOST read-all -U admin -P <пароль> --group 1

# 3) Полный бэкап всех групп (JSON + TXT + SHA-256)
py -3 scripts/backup.py $HOST -U admin -P <пароль> --out services/parking/backups

# 4) Добавить / удалить номер
py -3 scripts/redline_api.py $HOST plate-add -U admin -P <пароль> --num A000AA00 --group 1
py -3 scripts/redline_api.py $HOST plate-del -U admin -P <пароль> --num A000AA00 --group 1
```

> Сессия камеры (cookie `HttpOnly` + токен) кэшируется в `.session_cookie`, поэтому
> повторные запуски не выполняют логин заново (важно из-за лимита логинов ~180 c).

## Коды ответа `Plates/Add`

| Код | Значение |
|-----|----------|
| `0` | успех |
| `-2` | номер уже существует |
| `-10` | ошибка параметров |

## Результат диагностики

| Параметр | Значение |
|----------|----------|
| Камера | `11.100.24.18` — **Redline `RL-IP55P-VM-S.FD`** (ANPR/LPR) |
| Прошивка | `V21.45.8.2.3.4_230721`, HTTP API `V1.0` |
| ПК Redline Client | `11.100.0.171` (эта же машина), слушает `:50577` |
| Способ интеграции | **Вариант C — REST API камеры** (`POST /API/<endpoint>`) |

## Инструменты

Исследовательские скрипты (разбор веб-интерфейса камер, пробы домофонов) хранятся локально и в репозиторий не входят.

---

## Целевая архитектура и миграция

- [../../docs/TARGET_ARCHITECTURE.md](../../docs/TARGET_ARCHITECTURE.md) — целевая микросервисная архитектура (Docker Compose, fault isolation, Nginx gateway, роли оператор/админ).
- [docs/MIGRATION_TODO.md](docs/MIGRATION_TODO.md) — пошаговый план перехода к целевой архитектуре.
- [AGENTS.md](AGENTS.md) — локальные инженерные правила (защита от сетевого WAL, единые адаптеры Битрикс/Redline, RFC 9457).
- [docs/engineering-standards.md](../../docs/engineering-standards.md) — свод технических стандартов проекта.

### Статус реализации
- **Шаг 0 (Безопасность и данные):** ✅ Выполнен (секреты исключены в `.env.example`/`.gitignore`, добавлена защита от повреждения SQLite по SMB, настроен git-репозиторий).
- **Шаг 1 (Авторизация панели):** ✅ Выполнен (модуль `auth.py`, HttpOnly сессии, роли `operator`/`admin`, таблица `audit_log`, модальное окно входа и бейдж в `ui.html`).
- **Шаг 2 (Вынос адаптера Битрикс24):** ⏳ В очереди (лимит 2 rps, изоляция HTTP-клиента, проверка стадий).
