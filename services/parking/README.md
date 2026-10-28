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
- `scaffold/` (перенесено в research/parking/scaffold-go) — **заготовка кода**: пакет `internal/redline` (клиент камеры), интерфейс `PlateRegistry`, конфиг `cameras`, индекс «дом → камера». Без боевых вызовов (теневой режим).
- [`scripts/b24_client.py`](scripts/b24_client.py) — **клиент API Битрикс24**:
  - Token Bucket Rate Limiter (строго <= 2 rps) для исключения HTTP 503 и блокировок облака Битрикс24.
  - Защита белым списком (`B24_WRITE_WHITELIST`) перед любыми мутирующими операциями.
  - Идемпотентность (`verify_idempotent`): автоматическая верификация через `get_deal` при сетевых таймаутах и ошибках HTTP 504.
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

## Панель мониторинга (быстрый старт)

```cmd
py -3 dashboard\app.py --port 8080
```
Открыть http://127.0.0.1:8080 — карточки камер, номера, журнал заявок.
Чтение номеров: добавьте `--with-plates` (учётные данные из окружения или сохранённая сессия).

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

- [`scripts/probe_device.py`](scripts/probe_device.py) — диагностика устройства (порты, вендор, API).
- [`scripts/http_fingerprint.py`](scripts/http_fingerprint.py) — HTTP-отпечаток (заголовки, тело).
- [`scripts/extract_web_api.py`](scripts/extract_web_api.py) — карта API из web-интерфейса.
- [`scripts/grep_context.py`](scripts/grep_context.py) — поиск по минифицированному JS.
- [`scripts/slice_text.py`](scripts/slice_text.py) — срез фрагментов минифицированного кода.
- [`scripts/redline_api.py`](scripts/redline_api.py) — **клиент API камеры Redline** (Digest-логин, номера).

## Быстрый старт диагностики

```bash
python scripts/probe_device.py 192.168.1.100
```

Скрипт определит открытые порты, вендора камеры и доступные API —
это определит, какой способ интеграции выбрать.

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
