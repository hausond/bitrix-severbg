# Архитектура и план миграции Bitrix-auto

> **Статус:** проект, ждёт подтверждения решений из раздела 10.
> **Связь с другими документами:**
> - `docs/TARGET_ARCHITECTURE.md` — принципы и границы сервисов (утверждено);
> - `docs/engineering-standards.md` — правила кода, API, логов, Docker;
> - этот документ — конкретика: исходное состояние, уточнения целевой схемы, контракты, порядок миграции (шаг 10), кто какие каталоги ведёт.
>
> При расхождении с `TARGET_ARCHITECTURE.md` действует этот документ в пунктах, явно помеченных «уточнение».

---

## 1. Исходное состояние (28.10.2026)

### 1.1. `video_access` — Go, один бинарник `ipeye-access`

| Пакет | Строк (без тестов) | Зависит от | Роль |
|---|---|---|---|
| `internal/bitrix` | 2 398 | — (SDK b24gosdk, x/time/rate) | клиент Битрикс24: whitelist, лимит, ретраи, файлы, письма, дела, тестовые объекты |
| `internal/ipeye` | 2 352 | — (x/time/rate) | API IPEYE + веб-ЛК (создание псевдопользователя, права), защиты записи |
| `internal/docs` | 3 309 | — | разбор паспорта и ЕГРН, сверка, клиент `ocrsvc` |
| `internal/store` | 654 | — (modernc sqlite) | состояние заявок и журнал действий |
| `internal/config` | 643 | — | конфиг YAML + `.env` |
| `internal/houses` | 421 | `docs` | справочник домов `houses.yaml` |
| `internal/requests` | 252 | `bitrix` | модель заявки, фильтр форм по названию |
| `internal/actions` | 474 | `bitrix`, `ipeye`, `messages` | реализации изменений: CRM, ЛК, теневые |
| `internal/messages`, `internal/password` | 291 | — | шаблоны писем, генератор паролей |
| `internal/service` | 2 482 | все выше | конечный автомат, решения, HTTP `/healthz` `/metrics` |
| `cmd/ipeye-access` | 9 490 | все | рабочий цикл `run` и ~15 диагностических команд |

Что уже хорошо: пакеты-адаптеры (`bitrix`, `ipeye`, `docs`, `store`) — листья графа; автомат работает через интерфейсы `service.Portal`, `service.IPEYEReader`, `service.HealthChecker`, `actions.CRMWriter`, `actions.DealWriter`, `actions.Provisioner`, `actions.UserAdmin`, `actions.LKAdmin`. Вынос адаптеров в отдельные сервисы сводится к новым реализациям этих интерфейсов поверх HTTP-клиентов.

`ocrsvc` — Python 3.12, `http.server` из stdlib, два процесса: `:8010` (паспорт, Tesseract, PDF) и `:8011` (PaddleOCR, отдельный venv). Эндпоинты: `POST /v1/passport`, `POST /v1/ocr`, `POST /v1/pdf/text`, `GET /healthz`, `GET /readyz`. Установка и запуск — PowerShell-скрипты под Windows.

### 1.2. `front&python` — Python, один процесс `dashboard/app.py`

Один процесс совмещает панель (UI, вход, роли, аудит), воркер воронки 1 (`sync.py`), сессии камер Redline (`redline_manager.py`, `scripts/redline_api.py`), клиент Битрикс24 (`scripts/b24_client.py`), бэкапы белых списков. По `docs/MIGRATION_TODO.md` выполнены шаги 0–7: секреты в `.env`, вход и роли, лимитер Битрикс24 внутри процесса, менеджер сессий Redline, доменный слой `domain.py`, конфиг через окружение, `Dockerfile`, OpenAPI панели (`docs/openapi/panel-v1.yaml`), JSON-логи. 43 теста.

### 1.3. Проблемы, которые решает шаг 10

1. **Два независимых клиента Битрикс24** (Go и Python), у каждого свой лимит 2 запроса/с — вместе до 4 запросов/с на один портал.
   *Решено в 10.7a (раздел 3.5):* воронка 1 парковок ходит через `bitrix-gateway` при `B24_TRANSPORT=gateway`; прямой
   клиент парковок ограничен 1 запросом/с (`PARKING_B24_RATE`), шлюз — 1 запросом/с, вместе ≤ 2. Напрямую пока
   остаются статистика продаж, диагностика и домофония парковок.
2. **Панель читает чужую базу:** `dashboard/app.py` открывает `video_access/data/ipeye-access.db` и `video_access/out/shadow-step6.db` напрямую (нарушение §1.3 стандарта).
   *Решено в 10.7a (раздел 3.5):* при `VIDEO_DATA_SOURCE=api` панель берёт данные видео только из API `video-access`;
   чтение базы (`db`, только на чтение) остаётся по умолчанию на время A/B и удаляется в 10.7b.
3. **Защиты записи живут в клиентах**, а по стандарту (§7) — в шлюзе к внешней системе.
4. **Два вложенных git-репозитория:** корневой `Bitrix-auto` (локальный, без remote) и `video_access` (GitHub `hausond/bitrix-auto`), оба отслеживают одни и те же файлы.
5. **Исследовательские файлы смешаны с кодом:** `recon/` (дампы, JS-бандлы веб-интерфейса камер, пробные скрипты), `intercom/probe_*.py`, `scaffold/`.
6. **`ocrsvc` не готов к контейнеру:** Windows-venv, пути к Tesseract, PowerShell.

---

## 2. Целевые сервисы — уточнения к `TARGET_ARCHITECTURE.md` §4

Работа идёт двумя потоками: **«Видео»** — Go-сервисы и `documents`; **«Парковки»** — Python-сервисы парковок и панель. Каждый поток меняет только свои каталоги (раздел 5).

| Сервис | Язык | Поток работ | Источник кода | Порт (локально) | Хранилище |
|---|---|---|---|---|---|
| `panel` | Python + vanilla JS | Парковки | `services/panel/src/panel/main.py` (FastAPI UI, вход, аудит), `ui.html` | 8080 (наружу) | `panel.db` (сессии, аудит, домофония) |
| `parking` | Python | Парковки | `services/parking/src/parking/main.py` (FastAPI API, воркер), `sync.py`, `domain/`, `store/` | 8081 | `parking.db` (сделки, операции, снимки, бэкапы) |
| `video-access` | Go | Видео | `internal/service`, `store`, `docs` (разбор), `houses`, `requests`, `messages` | 8082 | `video-access.db` |
| `bitrix-gateway` | Go | Видео | `internal/bitrix` + методы парковок | 8083 | `bitrix-gateway.db` (ключи идемпотентности) |
| `ipeye-gateway` | Go | Видео | `internal/ipeye` (API + веб-ЛК) | 8084 | `ipeye-gateway.db` (ключи идемпотентности) |
| `redline-gateway` | Python | Парковки | `services/redline-gateway` (на базе `redline_manager.py`, `redline_api.py`) | 8086 | `redline_gateway.db` (ключи идемпотентности) |
| `documents` | Python | Видео | `ocrsvc/server.py` | 8010, 8011 (paddle) | нет (только память) |
| `pc-admin` | Go | Видео | новый (шаг 10.10, ADR 0002) | 8087 | `pc-admin.db` (реестр машин, аудит, ключи идемпотентности) |
| `KKT-Inventory` | PowerShell | — | без изменений, вне Docker | — | — |

Уточнения:

1. **`documents` — только распознавание (`ocrsvc`).** Разбор текста ЕГРН, классификация документа, сверка ФИО и адреса (`internal/docs`, кроме клиента OCR) остаются **библиотекой внутри `video-access`**: это бизнес-логика решения по заявке, а тяжёлая и изолируемая часть — OCR. Так не переносятся 3,3 тыс. строк и разобранные ПДн не гоняются по сети лишний раз. Пересмотреть можно позже, если появится второй потребитель распознавания.
2. **`ipeye-gateway` включает веб-ЛК IPEYE** (создание псевдопользователя и выдача прав «эфир+архив»), а не только Cloud API: через API создавать пользователей и выдавать права нельзя.
3. **Шлюзам нужна своя маленькая SQLite** для ключей идемпотентности (хранятся ≥ 24 ч и должны пережить перезапуск). В `TARGET_ARCHITECTURE.md` хранилище шлюзов указано как «in-memory» — уточняется.
4. **`redline-gateway` — Python** на основе работающих `redline_manager.py` и `redline_api.py`. Go-заготовка `scaffold/` уходит в архив.
5. **Один вебхук Битрикс24** — у `bitrix-gateway` (права `crm`, `user_basic`). Вебхуки в `video-access` и `parking` после перехода удаляются из их конфигов.

---

## 3. Контракты (сводно)

Полные спецификации — `api/<service>.v1.yaml` (OpenAPI 3.1), пишутся в подшаге 10.1 до кода. Общие правила — стандарт §6: префикс `/v1`, ресурсы kebab-case, JSON snake_case, ошибки RFC 9457 с кодами из §6.4, `X-Request-ID` (UUIDv7), `Idempotency-Key` на изменяющих запросах, `/healthz` `/readyz` `/metrics` без авторизации, остальное — `Authorization: Bearer`.

### 3.1. `bitrix-gateway`

Вызывающие: `video-access`, `parking`. Для каждого — своя политика в конфиге шлюза (какие эндпоинты, какие воронки, какие целевые стадии, режим записи `off | test_objects | all`). По умолчанию запись выключена.

**Чтение** (повторы при `QUERY_LIMIT_EXCEEDED`, `OPERATION_TIME_LIMIT`, 5xx, сети):

| Эндпоинт | Метод Битрикс24 | Кто |
|---|---|---|
| `GET /v1/categories` | `crm.category.list` | оба |
| `GET /v1/categories/{id}/stages` | `crm.status.list` | оба |
| `GET /v1/deal-fields` | `crm.item.fields` | оба |
| `GET /v1/deals?category_id=&stage_id=&select=&cursor=&limit=` | `crm.item.list` (`useOriginalUfNames=Y`, постраничный обход внутри шлюза) | оба |
| `GET /v1/deals/{id}` | `crm.item.get` | оба |
| `GET /v1/deals/{id}/files/{file_id}?field=` | `crm.controller.item.getFile` (поток, лимит размера) | video-access |
| `GET /v1/deals/{id}/activities?type=email` | `crm.activity.list` | video-access |
| `GET /v1/deals/{id}/product-rows` | `crm.deal.productrows.get` | parking |
| `GET /v1/stage-history?category_id=&stage_id=&since=` | `crm.stagehistory.list` | video-access |
| `GET /v1/contacts/{id}` | `crm.contact.get` | оба |
| `GET /v1/users/{id}`, `GET /v1/users/me` | `user.get`, `user.current` | video-access |

**Запись** (только с `Idempotency-Key`; без повторов; неоднозначный исход — `504 outcome_unknown`):

| Эндпоинт | Метод Битрикс24 | Особенности |
|---|---|---|
| `PATCH /v1/deals/{id}/stage` | `crm.item.update` (только `stageId`) | после неоднозначного исхода шлюз читает фактическую стадию: совпала — успех, нет — `outcome_unknown` (как `update_deal_stage` в `b24_client.py`) |
| `POST /v1/deals/{id}/comments` | `crm.timeline.comment.add` | |
| `POST /v1/deals/{id}/emails` | `crm.activity.add` (`TYPE_ID=4`, `DIRECTION=2`, `COMPLETED=Y`) | отправитель и ответственный — из политики вызывающего; копия себе выключена |
| `POST /v1/deals/{id}/todos` | `crm.activity.todo.add` | |
| `POST /v1/deals/{id}/todos/{todo_id}/complete` | `crm.activity.update` (`COMPLETED=Y`) | |
| `/v1/test/*` | `crm.contact.add/update/delete`, `crm.item.add/delete` | только при `BITRIX_GW_TEST_OBJECTS=on` и только для объектов из реестра тестовых объектов шлюза; документы в тестовые сделки шлюз копирует сам (`copy_files`) и только из сделок `BITRIX_GW_TEST_SOURCE_DEALS` (с 10.5b) |

Защиты в шлюзе: whitelist методов (как `allowedMethods` сейчас), политика вызывающего, общий лимит **2 запроса/с на портал** с очередью и таймаутом ожидания (`429 upstream_rate_limited` + `Retry-After`), маскирование вебхука, **тела запросов и ответов не логируются** (в письме с доступом — пароль жильца).

Клиенты: `clients/go/bitrix-gateway` (для `video-access`), `clients/python/bitrix_gateway` (для `parking` и домофонии
панели), оба генерируются из `api/bitrix-gateway.v1.yaml`.

### 3.2. `ipeye-gateway`

Вызывающий: `video-access`.

| Эндпоинт | Что делает |
|---|---|
| `GET /v1/snapshot` | псевдопользователи, камеры, группы (с восстановленными id), права пользователей; кэш на N секунд, `?refresh=true` |
| `GET /v1/pseudo-users/{login}` | права пользователя по камерам и признаки специальных прав |
| `POST /v1/pseudo-users` | создание через веб-ЛК (`login`, `password`, `user_group_id`), проверка после сохранения, что специальных прав нет |
| `POST /v1/pseudo-users/{login}/grants` | права «эфир+архив» на камеры (`devcodes`) через веб-ЛК |
| `PUT /v1/pseudo-users/{login}/password` | смена пароля через API |
| `DELETE /v1/pseudo-users/{login}` | удаление через API |

Защиты в шлюзе: режим записи `off | test_logins | all`; поля специальных прав (`sub_admin_access`, `devices_add_access`, `devices_access`, `accounting_access`, `balance_visibility`) **не отправляются никогда** — проверка в транспорте, как `lkGuardTransport` сейчас; одна сессия веб-ЛК, не чаще одного действия в 3 с; капча → `502 upstream_unavailable`; пароли не логируются; логин в пути (`/v1/pseudo-users/{login}…`) — ПДн, в журнале запросов шлюза путь пишется с маскированным логином (полностью — только `test_logins`). Документация API IPEYE конфиденциальна — в `api/ipeye-gateway.v1.yaml` описывается только **наш** контракт, без копий их документации.

### 3.3. `documents`

Вызывающий: `video-access`. Контракт сохраняет текущие эндпоинты `ocrsvc`:

| Эндпоинт | Что делает |
|---|---|
| `POST /v1/passport?max_side=` | распознавание паспорта (RussianDocsOCR) |
| `POST /v1/ocr?engine=tesseract\|paddle&prep=&layout=&max_side=&pages=` | текст со страниц |
| `POST /v1/pdf/text` | текстовый слой PDF |

Требования: Bearer; лимит размера тела (конфиг); файлы — только в памяти (`tmpfs` в контейнере), тексты документов не логируются; HEIC уже поддерживается (`pillow-heif`), добавить извлечение картинок из DOCX; PaddleOCR — отдельный контейнер того же сервиса. `russian_docs_ocr` сейчас ставится с ветки `main` без фиксации версии — в 10.4 закрепить конкретный коммит, иначе образ не воспроизводится.

Сделано в 10.4 (`services/documents`, README сервиса): FastAPI + Uvicorn, распознавание в пуле потоков с блокировкой на движок; один код и два набора зависимостей (extras `main` и `paddle` с `[tool.uv] conflicts`, один `uv.lock`) и две цели сборки Docker (`main` — :8010, `paddle` — :8011); `russian_docs_ocr` закреплён коммитом `65c8840`; DOCX — растровые картинки `word/media` в порядке документа, не больше 10, предел распакованного размера. Уточнение контракта (совместимое): у `400`/`413` есть поле `param` (`body` — файл жильца не подходит, иначе — имя параметра), по нему `video-access` отличает письмо жильцу от своей ошибки настройки. Переключатель в `video-access` — `run --ocr legacy|documents` (`documents.ocr_mode`), `ocrsvc` удаляется в 10.5. DOCX в `video-access` пока не отправляется (изменит решения).

### 3.4. `video-access` — API для панели

Вызывающий: `panel`. Только ID сделок, коды и статусы — без ПДн.

| Эндпоинт | Что отдаёт |
|---|---|
| `GET /v1/status` | режим, время и длительность последнего цикла, счётчики по статусам и вердиктам, готовность зависимостей (`bitrix-gateway`, `ipeye-gateway`, `documents`) |
| `GET /v1/requests?status=&verdict=&route=&cursor=&limit=` | `deal_id`, `form_id`, `status`, `verdict`, `reasons[]`, `route` (`auto`/`resident`/`staff`), `house_id`, `attempts`, `created_at`, `updated_at` |
| `GET /v1/requests/{deal_id}` | то же + журнал действий по сделке |
| `GET /v1/journal?deal_id=&cursor=&limit=` | `deal_id`, `step`, `state`, `result`, `mode`, `started_at`, `done_at` |
| `POST /v1/cycles` | запустить цикл сейчас (`202`) |

Ручные действия (повторить письмо, повторить попытку) — в шаге 11.

Сделано в 10.5b (`services/video-access`, README сервиса): сервер — oapi-codegen strict-server из
`api/video-access.v1.yaml`, Bearer `VIDEO_ACCESS_TOKEN_PANEL`, `X-Request-ID` и `problem+json` — `libs/go`; порт 8082
(в образе `0.0.0.0:8082`). `/healthz` — всегда `200`, `/readyz` — база и `/readyz` шлюзов и `documents` плюс итог
последнего цикла, `503` с перечнем. `POST /v1/cycles` — `202`, цикл идёт или поставлен — `409 conflict`; ключи
идемпотентности — в базе сервиса (миграция `0002_idempotency_keys`). Уточнение контракта (совместимое): поле
`deploy_role` в `GET /v1/status`. Поля заявки со свободным текстом в API не отдаются.

**Защита «боевой режим только на эталоне» (уточнение, 10.5b).** Роль машины — файл вне репозитория
(`DEPLOY_ROLE_FILE`; по умолчанию `%ProgramData%\bitrix-auto\deploy-role` на Windows и `/etc/bitrix-auto/deploy-role`
на Linux, в контейнер — только на чтение) со словом `reference` или `production`; нет файла или другое — `dev`. В
роли `dev` `bitrix-gateway` не стартует, если у вызывающего `write_mode: all` (режим записи — в файле политик, общей
переменной нет), `ipeye-gateway` — с `IPEYE_GW_WRITE_MODE=all`, `video-access` — с `service.mode: live`; режимы
`off`, `test_objects`, `test_logins` и живая проверка тестовых сделок разрешены везде. Роль — в журнале при старте и в
`GET /v1/status`. Чтение роли — общий пакет `libs/go/deployrole` (раздел 4).

### 3.5. `parking`, `redline-gateway`, `panel`

Контракты ведёт поток «Парковки»: `api/parking.v1.yaml`, `api/redline-gateway.v1.yaml`, `api/panel.v1.yaml` (сюда переезжает `docs/openapi/panel-v1.yaml`).

#### Спецификация `redline-gateway` (`api/redline-gateway.v1.yaml`):
- **Камеры**: `GET /v1/cameras`, `GET /v1/cameras/{camera_id}` — список камер и их состояние (доступность, сессия, защитный кулдаун; без учетных данных).
- **Номера**: `GET /v1/cameras/{camera_id}/plates` — список ID группы (`AddedPlates/GetId`), `POST /v1/cameras/{camera_id}/plates/details` — детали номеров (`AddedPlates/GetById`).
- **Мутации**: `POST /v1/cameras/{camera_id}/plates` (`Plates/Add`), `DELETE /v1/cameras/{camera_id}/plates/{plate}` (`Plates/Remove`), `POST /v1/cameras/{camera_id}/plates/{plate}/change` (замена номера).
- **Защита записи**: `REDLINE_GW_WRITE_MODE=off|test_plates|all` (по умолчанию `off`). Валидация выдуманных номеров с цифрами 000 (`A000AA00`) при старте сервиса.
- **Защита от блокировки IP камеры**: персональный мьютекс на камеру, Digest в памяти (без файлов cookie на диске), автоматический кулдаун 180 с при `login_failed_or_block`.
- **Идемпотентность**: заголовок `Idempotency-Key`, сохранение в локальной SQLite (`redline_gateway.db`) со сроком жизни не менее 24 ч. Проверка фактического состояния в камере перед возвратом 504 `outcome_unknown`.
- **Переключатель в парковках**: `REDLINE_TRANSPORT=direct|gateway` (по умолчанию `direct`). В режиме `gateway` сервисы парковок вызывают шлюз через Python-клиент `clients/python/redline_gateway`.

Требования с нашей стороны: `parking` ходит в Битрикс24 только через `bitrix-gateway` (воронка 1); `panel` берёт данные видео только из API `video-access` (3.4), чтение его базы убирается.

Сделано в 10.7a (`services/parking`, README — раздел «Битрикс24 и данные видео: переключатели»), физическое
разделение `panel` и `parking` — в 10.7b:

- **`B24_TRANSPORT=direct|gateway`** (по умолчанию `direct`). Один интерфейс воронки 1 (`list_deal_items`, `get_deal`,
  `contact_info`, `update_deal_stage`) у прямого клиента `scripts/b24_client.py` и адаптера `scripts/b24_gateway.py`
  (клиент `clients/python/bitrix_gateway`; `PARKING_BITRIX_GW_URL`, `PARKING_BITRIX_GW_TOKEN`). Эндпоинты шлюза:
  `listDeals` (одна страница до 50 сделок — как у прямого клиента), `getDeal`, `getContact`, `updateDealStage`;
  при старте — `listCategories` (проверка токена). Ключ идемпотентности —
  `parking:deal:<id>:move-stage-C1-WON:<попытка>`; после `504 outcome_unknown` стадия сверяется чтением сделки, запись
  не повторяется, следующая попытка — с новым номером (шлюз хранит `504` под ключом 24 ч). Белый список сделок и
  режим записи — только в политике шлюза: у `parking` разрешены `updateDealStage` и стадия `C1:WON`, запись `off`;
  белый список — новое совместимое поле политики `deal_ids` (нет или пусто — без ограничений; задано — запись только
  в эти сделки, иначе `403 forbidden_by_guard` без обращения к порталу). `B24_WRITE_WHITELIST` в режиме `gateway` не
  применяется — при старте подсказка перенести его в `deal_ids`. Нет токена или
  шлюз его не принимает (`401`) — панель и `sync.py` не стартуют с понятной ошибкой.
- **`VIDEO_DATA_SOURCE=db|api`** (по умолчанию `db`). Адаптер `dashboard/video_source.py`, клиент
  `clients/python/video_access` (`VIDEO_ACCESS_URL`, `PANEL_VIDEO_ACCESS_TOKEN`): `/v1/status`, `/v1/requests`,
  `/v1/requests/{deal_id}`, `/v1/journal`, `POST /v1/cycles` (ключ `panel:cycle:<X-Request-ID>:start`). Формат ответов
  панели прежний (`ui.html` не менялся); расширения контракта `video-access` не понадобились.
- **A/B (2026-11-02, только чтение):** `sync.py --once --dry-run --stage all --limit 50` — 50 заявок и 54
  запланированные операции в обоих режимах, хеши заявок и операций совпали; видео-эндпоинты панели `db` ↔ `api` —
  совпали по числу и составу записей (6 заявок, 24 записи журнала); отличия по контракту — порядок кодов причин (API —
  по алфавиту) и описания зависимостей в статусе.
- **Домофония панели и `bitrix-gateway` (10.8b):** тот же переключатель `B24_TRANSPORT` (по умолчанию `direct` —
  прямой вебхук панели). В режиме `gateway` домофония ходит через шлюз вызывающим `panel`
  (`PANEL_BITRIX_GW_URL`, `PANEL_BITRIX_GW_TOKEN`; у шлюза — `BITRIX_GW_TOKEN_PANEL`): `listDeals`
  (одна страница до 50, воронки 3 и 7), `getDeal`, `getContact` (ФИО, телефон, email), `listDealProductRows`
  (услуга — своя или автомаршал), `downloadDealFile` (фото жильца — байты без подписанной ссылки), `updateDealStage`
  (`C3:WON`/`C7:WON`) и `sendDealEmail` (код активации; отправитель и ответственный — из политики). Ключи
  идемпотентности — `panel:deal:<id>:<действие>:<попытка>`; после `504 outcome_unknown` запись не повторяется, стадия
  сверяется чтением сделки. Запись — в политике шлюза (`write_mode`, воронки, стадии, `deal_ids`), `B24_WRITE_WHITELIST`
  в этом режиме не применяется. Вынос домофонии в отдельный сервис `intercom` — будущий шаг.
#### Спецификация `parking` (`api/parking.v1.yaml`):
- **Камеры и номера:** `GET /v1/cameras`, `GET /v1/cameras/{camera_id}/plates` — снимок номеров камеры.
- **Заявки и операции:** `GET /v1/deals` — заявки автооткрытия паркингов, `GET /v1/operations` — журнал операций.
- **Бэкапы:** `GET /v1/backups` — список резервных копий белых списков, `GET /v1/backups/{filename}` — скачивание, `POST /v1/backups` — создание бэкапа, `POST /v1/backups/{filename}/restore` — восстановление.
- **Управление автодобавлением:** `GET /v1/sync/status`, `POST /v1/sync/trigger` — запуск/остановка фонового цикла.
- **Ручные операции:** `POST /v1/actions/add`, `POST /v1/actions/remove`, `POST /v1/actions/change`.
- **Обратная сверка:** `GET /v1/reconcile` — окно и последний отчёт, `POST /v1/reconcile` — прогон сейчас, `POST /v1/reconcile-set` — смена окна в днях. Сравнивает номера камер с заявками `C1:WON` за окно (по дате подачи) и только показывает расхождения (теневой режим).
- **Отчеты:** `GET /v1/reports/sales` (через bitrix-gateway), `GET /v1/diagnostics` (через bitrix-gateway).
- **Служебные:** `/healthz`, `/readyz`, `/metrics`.
- **Авторизация:** Bearer `PARKING_TOKEN_PANEL`.

- **Остаётся вне шлюзов:** вынос домофонии (`intercom/` в `services/panel`) в отдельный сервис — будущий шаг.
  В Битрикс24 домофония уже ходит через `bitrix-gateway` при `B24_TRANSPORT=gateway` (вызывающий `panel`, воронки 3 и 7,
  перевод в `C3:WON`/`C7:WON`, письмо с кодом и фото жильца).

**Учётные записи панели (шаг 10.12b).** Помимо встроенных `admin`, `operator`, `pc_admin` из окружения, пользователи
регистрируются сами (`POST /api/v1/auth/register`: ФИО, логин, пароль) и получают доступ только после назначения роли
администратором — встроенным или с ролью `admin` из таблицы (`/api/v1/admin/users`, раздел «Система и Аудит → Учётные
записи»; свою запись менять нельзя). Данные — таблица `users`
в `panel.db` (миграция 0002); ФИО — ПДн, видны только в списке для администраторов, в логах, аудите, метриках и
`X-Actor` нет. Решение и границы — `docs/adr/0002-pc-admin.md`, вопрос 3.

### 3.6. `pc-admin` — администрирование ПК

Решение и этапы — `docs/adr/0002-pc-admin.md`; контракт — `api/pc-admin.v1.yaml`; README сервиса — запуск, переменные,
защиты. Вызывающий: `panel` (раздел «Администрирование ПК», роль `pc_admin`). Сервис держит реестр машин (Windows,
20–100, без домена) и журнал аудита, а действия на машинах (с этапа а) выполняет по SSH одним служебным ключом из
каталога команд. Панель ключа не видит: она шлёт запросы с Bearer (`PC_ADMIN_TOKEN_PANEL`), `Idempotency-Key` и
`X-Actor` (имя администратора для аудита). Необязательный пароль машины (шаг 10.11г) панель принимает в форме
добавления/изменения и передаёт в pc-admin как есть; назад значение не возвращается — только признак
`ssh_password_set` и причина последнего неудачного опроса `last_error_code` (панель показывает, что машина
офлайн из-за пароля, а не просто «офлайн»).

| Эндпоинт | Что делает | Состояние (10.14) |
|---|---|---|
| `GET /v1/machines?group=&online=&cursor=&limit=` | список машин; `online` — по последнему снимку состояния | есть |
| `POST /v1/machines` | добавить машину (IP уникален) | есть |
| `GET/PATCH/DELETE /v1/machines/{machine_id}` | чтение, изменение (имя, IP, группа, ответственный, `read_only`), удаление из реестра | есть |
| `POST /v1/machines/import` | импорт CSV (`dry_run`) | есть |
| `GET /v1/audit?machine_id=&actor=&cursor=&limit=` | журнал аудита от новых записей к старым | есть |
| `GET /v1/info` | режим записи, роль машины, пользователь SSH, настроен ли служебный ключ (без секретов) | есть |
| `GET /v1/ssh/public-key` | публичный ключ сервиса (`404 ssh_key_not_found`, если не настроен) | есть |
| `GET /v1/poll`, `PUT /v1/poll` | автоопрос машин по расписанию (шаг 10.15): настройки, рабочее состояние, число машин в паузе, время тика; `PUT {"enabled"}` — рабочий выключатель (пауза/возобновление, `409` при выключенном настройкой автоопросе, `X-Actor` в аудит); `polling` есть и в `GET /v1/info` | есть (этап а, 10.15) |
| `GET /v1/onec`, `GET /v1/onec/machines`, `POST /v1/onec/check` | контроль версий платформы 1С (шаг 10.16a, `docs/adr/0003-onec-version-control.md`): эталон — наибольшая версия в каталоге обменки (SMB, только чтение), статусы машин (`current`, `outdated`, `ahead`, `no_data`, `none`) вычисляются при чтении по сохранённым спискам ПО; автопроверка по интервалу, при отказе учётной записи — остановка до ручной проверки; ответ без ответственного | есть (чтение) |
| `GET /v1/machines/{id}/onec/preflight`, `POST`/`GET /v1/machines/{id}/onec/update`, `GET /v1/onec/updates` | обновление платформы 1С на машине (шаг 10.16b, `docs/adr/0003-onec-version-control.md`): ставится текущий эталон; предпроверки (чтение по SSH) → манифест sha256 → копирование машиной с обменки (учётная запись только на чтение, через stdin) → проверка хэшей → `msiexec /qn /norestart` отдельным процессом → проверка по списку ПО; задача в фоне (`queued → running → succeeded/failed/unknown`), одна активная на машину; единый предохранитель обменки; без автоперезагрузки; старые версии не удаляются; панель — вкладка «1С», роли `pc_admin`/`admin` | есть (запись на машине: `PC_ADMIN_WRITE_MODE=all`, машина без `read_only`) |
| те же `POST …/onec/update`, `GET …/onec/preflight?kind=`, `GET /v1/onec/machines?status=none` | установка платформы 1С с нуля на машину без неё (шаг 10.16c): вид задачи `kind=install` определяет сервис по статусу `none`; дополнительно `server_os`/`os_unknown` (серверные ОС заблокированы, `PC_ADMIN_1C_ALLOW_SERVER_OS`) и `onec_already_present` (поиск 1С на самом ПК, повторно перед установкой); те же аргументы установщика; ни баз, ни лицензий, ни ярлыков; только по одной машине; панель — раздел «Нет 1С» | есть (запись на машине, те же условия) |
| `POST …/onec/bases/refresh`, `POST /v1/onec/bases/refresh`, `GET …/onec/bases`, `GET /v1/onec/bases/found(/machines)`, `/v1/onec/bases(/{id}|/from-found)` | базы 1С на машинах и каталог баз (шаг 10.17a, `docs/adr/0003-onec-version-control.md`): сбор — только чтение по SSH (общий список `CommonInfoBases` и пользовательский `ibases.v8i` по точному пути; в базе — только ключи белого списка, без учётных данных и имён профилей), сводка по ключу «сервер + база», каталог до 50 записей со строгой проверкой, автоопроса нет; назначение баз машинам — 10.17b (ниже) | есть (на машинах только чтение) |
| `GET /v1/onec/bases/machines`, `GET`/`PUT …/onec/bases/assigned`, `POST /v1/onec/bases/assignments/bulk`, `GET …/onec/bases/preview`, `POST …/onec/bases/apply`, `POST …/onec/bases/remove`, `GET …/onec/bases/verify`, `POST /v1/onec/bases/apply` | назначение баз машинам и запись общего списка `ibases.v8i` + `CommonInfoBases` в `1cestart.cfg` (шаг 10.17b, ADR 0003): запись только при `write_mode=all` и актуальной платформе; чужой общий список — `409 common_list_conflict`; неизвестный исход — `504`; массовое применение ≤50 машин в фоне | есть (запись на ПК не проверена на живой машине) |
| `GET /v1/machines/{id}/status` | последний снимок состояния и характеристик из базы, по SSH не ходит | есть (этап а) |
| `POST /v1/machines/{id}/status/refresh` | опрос одной машины по SSH (`system_status`), обновляет снимок | есть (этап а) |
| `POST /v1/machines/refresh` | опрос всех машин в фоне (`202`), пока идёт предыдущий — `409` | есть (этап а) |
| `POST /v1/machines/{id}/ssh/install-key` | положить на машину публичный ключ сервиса (запись: режим `all`, не `read_only`; проверочный вход по ключу; `504 outcome_unknown` при обрыве) | есть (этап а) |
| `POST /v1/machines/{id}/ssh/forget-host-key` | сбросить запомненный отпечаток ключа хоста (после переустановки ПК) | есть (этап а) |
| `GET /v1/machines/{id}/ports?proto=&scope=&q=&limit=&cursor=` | последний сохранённый список открытых портов из базы; у каждой точки `close_options` или `close_blocked` по защитному списку (по SSH не ходит) | есть (этап б, 10.14) |
| `POST /v1/machines/{id}/ports/refresh` | опрос портов одной машины (`ports_listening`, чтение), атомарная замена снимка | есть (этап б) |
| `POST /v1/ports/refresh` | опрос портов всех машин в фоне (`202`), пока идёт — `409` | есть (этап б) |
| `GET /v1/ports/search?port=&proto=` | на каких машинах слушается порт (по сохранённым снимкам); ответ без ответственного | есть (этап б) |
| `GET /v1/machines/{id}/firewall?direction=&action=&enabled=&q=` | профили и правила брандмауэра из базы — **только просмотр** (программа — имя файла) | есть (этап б) |
| `POST /v1/machines/{id}/firewall/refresh` | опрос профилей и правил (`firewall_rules`, чтение, до 60 с; нужны права администратора на машине) | есть (этап б) |
| `POST /v1/machines/{id}/ports/close` | закрыть порт остановкой службы или процесса (запись: режим `all`, не `read_only`, защитный список; владелец порта перепроверяется на машине; `504 outcome_unknown` при обрыве) | есть (этап б) |
| `POST /v1/machines/{id}/services/start` | запустить службу — откат закрытия порта (те же защиты) | есть (этап б) |
| `POST /v1/machines/{id}/firewall` | создание и удаление правил брандмауэра (этап б, часть 2) | `501` |
| `GET /v1/machines/{id}/software?q=&limit=&cursor=` | последний сохранённый список программ машины из базы (`collected_at`, `count`, `truncated`; по SSH не ходит) | есть (этап г) |
| `POST /v1/machines/{id}/software/refresh` | опрос списка ПО одной машины по SSH (`software_inventory`), атомарная замена списка; при ошибке прежний остаётся, причина в `error_code` | есть (этап г) |
| `POST /v1/software/refresh` | опрос списков ПО всех машин в фоне (`202`), пока идёт — `409`; офлайн-машины пропускается с записью причины | есть (этап г) |
| `GET /v1/software?q=&limit=&cursor=` | поиск программ по всем машинам: сгруппировано по названию, версии и число машин (`q` — подстрока без учёта регистра) | есть (этап г) |
| `GET /v1/software/machines?name=&version=` | на каких машинах стоит программа (точное название); ответ без ответственного | есть (этап г) |
| `POST /v1/machines/{id}/software` | установка ПО (этап в) | `501` |
| `GET/POST /v1/scans` | скан сети (этап д) | `501` |
| `GET /v1/machines/{id}/files?q=` | индекс файлов (этап е) | `501` |
| `GET`/`POST /v1/routers`, `GET`/`PATCH`/`DELETE /v1/routers/{id}`, `PUT …/credentials`, `POST …/check`, `POST …/host-key/accept`, `GET`/`POST /v1/routers/check`, `POST /v1/routers/import` | реестр роутеров MikroTik (шаг 10.18a, `docs/adr/0004-mikrotik-routers.md`): отдельная таблица `routers`; адрес — только IPv4, пароль шифруется (AES-256-GCM, ключ `PC_ADMIN_SECRET_KEY`) и только на запись; проверка связи — один SSH-вход по паролю и три команды `print` (идентификатор, ресурсы, плата), без записи на роутере; первый отказ пароля — пауза без повторов, не чаще раза в минуту, пакет до 50 с остановкой после двух отказов подряд; ключ хоста запоминается (TOFU), смена — пауза до подтверждения; панель — вкладка «Микротики», роли `pc_admin`/`admin`; автоопрос (10.18c) — позже | есть (чтение, на роутерах ничего не меняется) |
| `POST /v1/routers/{id}/collect`, `GET …/collect-status`, `GET …/clients`, `GET …/neighbors`, `GET`/`POST /v1/routers/collect`, `GET /v1/router-clients` | сбор подключённых устройств с роутеров (шаг 10.18b, `docs/adr/0004-mikrotik-routers.md`): один SSH-сеанс, четыре команды `print` (DHCP-аренды, ARP, хосты моста, соседи), снимок на роутер в базе pc-admin, объединение по MAC; частичный или неудачный сбор прежний снимок не трогает; те же защиты от блокировки, что у проверки связи (общий интервал, один сеанс на роутер, одна пачка за раз, остановка после двух отказов пароля); поиск устройства по MAC/IP/имени среди всех роутеров; MAC, IP и имена хостов не попадают в журналы, метрики и аудит; панель — те же роли | есть (чтение, на роутерах ничего не меняется) |
| `GET /v1/routers/summary`, `GET /v1/routers/poller`, `POST /v1/routers/poller/{resume,enable,disable}`, `POST /v1/routers/poll/{enable,disable}`, `GET /v1/router-events`, `POST /v1/router-events/ack`, `POST /v1/router-events/{id}/ack`, `GET …/export.csv` (события, реестр, устройства) | опрос роутеров по расписанию, события и выгрузки (шаги 10.18c, 10.21, `docs/adr/0004-mikrotik-routers.md`): планировщик `routerpoll` ходит на роутеры только на чтение через тот же `routers.Service` (те же команды и защиты) и решает, когда и кого опрашивать; `PC_ADMIN_ROUTER_POLL_*` шага 10.18c не менялись (30 минут, пауза после неудачи 2 часа), `poll_enabled=true` у всех роутеров; сеансы по умолчанию те же (одна проверка связи), сбор устройств/разделов/конфигурации — `PC_ADMIN_ROUTER_POLL_COLLECT=true`; расписание в базе, джиттер по id, общий предохранитель (остановка снимается только человеком), сетевая эвристика; события пишутся в той же транзакции, что снимок; устройства помечаются `present`/`gone_at`; выгрузки CSV потоком с защитой от формульной инъекции; роли панели: просмотр, подтверждение, выгрузка и включение опроса — `pc_admin`/`admin`, `resume` и рантайм-переключатель — `admin`; MAC, IP, имена и названия не попадают в журналы, метрики и аудит | есть (чтение, на роутерах ничего не меняется) |
| `POST /v1/routers/{id}/refresh`, `GET`/`POST /v1/routers/refresh`, `GET …/sections(/{section})`, `GET …/log`, `POST …/config/snapshot`, `GET …/config/snapshots(/{id}(/download))`, `GET …/config/diff` | данные роутера «как в Winbox» (шаг 10.19a, `docs/adr/0004-mikrotik-routers.md`): один SSH-сеанс — сведения, устройства и 11 разделов (интерфейсы, адреса, маршруты, DHCP, firewall filter и NAT, очереди, DNS, система, пользователи, сервисы) командами `print terse … proplist=…`; разделы заменяются независимо (упавший оставляет прежние данные, `stale`); `comment` аренд, ARP, Wi-Fi и пользователей не читается никогда, у объектов — только `PC_ADMIN_ROUTER_COLLECT_OBJECT_COMMENTS=true`; журнал `/log print` — по запросу и нигде не хранится; конфигурация `/export hide-sensitive` хранится шифрованной (последние 20 версий, версия — только при изменении нормализованного текста), дифф и скачивание (в аудит); те же защиты от блокировки, что у проверки и сбора, плюс `409 refresh_in_progress`; панель — карточка роутера с подвкладками, роли `pc_admin`/`admin` | есть (чтение, на роутерах ничего не меняется) |
| `POST /v1/routers/{id}/dhcp/lease-action`, `…/nat/forward`, `GET …/nat/owned`, `…/services/disable`, `PATCH /v1/routers/{id}` (`read_only`) | запись на роутерах (шаг 10.19b): аренды DHCP (задаются парой «адрес + MAC», без номеров объектов `*1A`), проброс портов NAT с меткой `pcadmin:` (действия по метке, список — `GET …/nat/owned`), отключение лишних сервисов; защиты — `PC_ADMIN_ROUTER_WRITE_MODE=all` (только роль машины `reference`/`production`) и `read_only=false` у роутера; предпроверка, снимок конфигурации «до», read-back, `504 outcome_unknown`, `Idempotency-Key`; значения команд — через жёсткие валидаторы, сырого терминала нет | есть (**запись на роутерах**, по умолчанию выключена) |
| `POST /v1/routers/{id}/clients/comment` | смена названия устройства — `comment` аренды DHCP на роутере по MAC (шаг 10.19, из списка устройств в панели); **без защиты записи** (решение владельца): остаётся роль машины, проверка названия и результата, аудит; без снимка «до» | есть (**запись на роутерах**) |
| `POST /v1/routers/{id}/access/install`, `POST`/`GET /v1/routers/access/install`, `POST …/access/restrict-ssh(/confirm)` | доступ по ключу и защита SSH (шаг 10.19c): пользователь `pcadmin` с минимальными политиками, ключ на роутер в `PC_ADMIN_ROUTER_KEY_DIR` (шифрован), проверка входа по ключу новым подключением до записи в реестр, стирание пароля администратора из реестра; ограничение SSH адресами сервиса с таймером отката на самом роутере (только роль `admin`) | есть (**запись на роутерах**) |
| `POST /v1/routers/{id}/backups`, `GET …/backups`, `GET`/`DELETE …/backups/{id}(/download)`, `POST …/reboot`, `GET …/maintenance`, `POST …/updates/{check,install,firmware}`, `GET /v1/routers/updates/status`, `PUT /v1/routers/updates/approved/{major}`, `POST …/access/maintenance` | обслуживание роутеров (шаг 10.22, `docs/adr/0004-mikrotik-routers.md`): бинарные бэкапы (`/system backup save`, файл забирается минимальным клиентом SCP поверх `x/crypto/ssh`, хранится шифрованным, скачивает только `admin`), перезагрузка с ожиданием возврата роутера, проверка обновлений, «разрешённая версия» по линейкам 6 и 7, обновление RouterOS и прошивки RouterBOARD; **запись на боевых шлюзах**: защита записи, права обслуживания у `pcadmin` (`reboot,test,ftp`, включаются отдельным действием), слово подтверждения — название объекта, общий замок парка (одна тяжёлая операция), кулдаун перезагрузки, снимок «до» и бэкап `pre-update` перед обновлением, событие «ожидает осмотра»; автоматического отката нет | есть (**запись на роутерах**, команды RouterOS частично не подтверждены) |

Защиты в сервисе:
- режим записи `PC_ADMIN_WRITE_MODE=off|all` (по умолчанию `off`) управляет действиями на машинах; `all` — только при
  роли машины `reference` или `production` (раздел 3.4, `libs/go/deployrole`); правки реестра режимом не ограничиваются;
- флаг `read_only` у машины: сервис на ней ничего не меняет (`403 forbidden_by_guard`);
- действия на машине — только из каталога команд (белый список PowerShell-скриптов с параметрами и типом «чтение» или
  «запись»); произвольных команд из панели нет;
- защитный список закрытия порта (`domain/portguard.go`, дубль в скриптах): `tcp/22` и `sshd`, системные службы и
  процессы, PID 0 и 4; порты ядра (SMB, WinRM) — только известной службой; владелец порта перепроверяется на машине
  (ADR 0002, шаг 10.14). Правила брандмауэра только читаются;
- поиск по содержимому файлов не реализуется до отдельного решения (152-ФЗ, ADR 0002, открытый вопрос 1);
- пароль машины (необязательный) хранится в базе сервиса шифрованным (AES-256-GCM, ключ `PC_ADMIN_SECRET_KEY` или
  `PC_ADMIN_SECRET_KEY_FILE` вне образа и git) и стирается после установки служебного ключа; без ключа шифрования
  пароль машине задать нельзя (шаг 10.12а, ADR 0002);
- вход по SSH: ключ, если у машины `ssh_key_installed`, иначе пароль машины, а нет его — пароль из окружения сервиса (`PC_ADMIN_SSH_PASSWORD`);
  молчаливого перехода между способами нет. Отпечаток ключа хоста запоминается при первом подключении (TOFU) и сверяется
  дальше; несовпадение — отказ `host_key_mismatch`, до сброса пароль на такой хост не уходит;
- каждое обращение по SSH пишется в аудит (результат `ok`/`denied`/`error`, без значений, вывода скриптов и секретов);
- ответ `501 not_implemented` для заготовок и коды SSH (`ssh_unreachable`, `ssh_auth_failed`, `host_key_mismatch`,
  `command_timeout`, `ssh_key_not_found`) — вне таблицы стандарта §6.4 (добавить в стандарт отдельным изменением).

С 10.11а (этап а, часть) сервис подключается к машинам по SSH: читает состояние и характеристики (`system_status`) и умеет
положить на машину свой публичный ключ (`install_service_key`); с 10.13 — список установленного ПО, с 10.14 — открытые
порты, правила брандмауэра (просмотр) и закрытие порта остановкой службы. Скан сети, установка ПО, создание правил
брандмауэра и индекс файлов — позже.

С 10.15 сервис сам опрашивает реестр по расписанию (только чтение; `PC_ADMIN_POLL_ENABLED`, по умолчанию выключено):
планировщик внутри сервиса, состояние — раз в 10 мин, порты — раз в 6 ч, ПО — раз в 24 ч, брандмауэр по желанию; тяжёлые виды
только у онлайн-машин; недоступная машина — пауза 1×, 2×, 4× до предела; **отказ во входе (`ssh_auth_failed`,
`host_key_mismatch`) останавливает автоопрос машины без повторов** (риск блокировки учётной записи на машине) до
ручного опроса, смены пароля, сброса отпечатка хоста или установки ключа; один SSH-сеанс на машину, один свободный слот
SSH остаётся ручным действиям. Панель показывает свежесть данных (`last_online_at`, `status_attempted_at`,
`poll_paused_reason`) и рабочий выключатель (`/api/v1/pcadmin/poll`). Оповещения о новых и пропавших устройствах — этап д.

---

## 4. Межсервисные соглашения

- **Токены.** Сервер: `<PREFIX>_TOKEN_<CALLER>` (например, `BITRIX_GW_TOKEN_VIDEO_ACCESS`, `BITRIX_GW_TOKEN_PARKING`). Клиент: `<PREFIX>_<TARGET>_URL` и `<PREFIX>_<TARGET>_TOKEN` (например, `VIDEO_ACCESS_BITRIX_GW_URL`). Префиксы: `BITRIX_GW_`, `IPEYE_GW_`, `DOCUMENTS_`, `VIDEO_ACCESS_`, `PARKING_`, `REDLINE_GW_`, `PANEL_`, `PC_ADMIN_`.
- **Ключ идемпотентности** — детерминированный: `<caller>:<entity>:<id>:<action>[:<attempt>]`, например `video-access:deal:8561:send-email:1`.
- **Таймауты клиентов:** по умолчанию 10 с; `documents` — до 300 с (конфиг).
- **`504 outcome_unknown`** — вызывающий не повторяет, а сверяет состояние (журнал автомата `video-access` уже так работает).
- **ПДн:** шлюзы не логируют тела; `documents` не логирует тексты; пароль жильца живёт только в памяти `video-access` и в теле запроса к шлюзу.
- **Общие Go-пакеты HTTP-инфраструктуры** — модуль `libs/go`: `problem` (RFC 9457), `reqid` (`X-Request-ID`), `bearer` (проверка токена за постоянное время), `accesslog`, а также `deployrole` — проверка роли машины при старте (с 10.5b, раздел 3.4). Бизнес-логики там нет. Это дополнение к §1 стандарта — внести в `engineering-standards.md` в подшаге 10.1.
- **Переходный лимит Битрикс24:** пока `parking` ходит в портал своим клиентом, лимит `bitrix-gateway` — 1 запрос/с и лимит `parking` — 1 запрос/с (вместе ≤ 2).

---

## 5. Структура монорепозитория

```
Bitrix-auto/                     # git: GitHub hausond/bitrix-auto (приватный)
├── README.md                    # обзор, схема, быстрый старт
├── Taskfile.yml                 # fmt, lint, test, gen, build, run
├── go.work                      # все Go-модули
├── .editorconfig .gitattributes .gitignore .golangci.yml
├── api/                         # OpenAPI — источник истины
├── clients/go/<service>/        # генерирует владелец контракта
├── clients/python/<service>/    # генерирует владелец контракта
├── libs/go/                     # problem, reqid, bearer, accesslog, deployrole
├── services/
│   ├── bitrix-gateway/          # поток «Видео»
│   ├── ipeye-gateway/           # поток «Видео»
│   ├── documents/               # поток «Видео»
│   ├── video-access/            # поток «Видео»
│   ├── pc-admin/                # поток «Видео»
│   ├── parking/                 # поток «Парковки»
│   ├── redline-gateway/         # поток «Парковки»
│   └── panel/                   # поток «Парковки»
├── deploy/                      # compose, .env.example (шаг 12)
└── docs/
    ├── architecture.md          # этот файл
    ├── TARGET_ARCHITECTURE.md
    ├── engineering-standards.md
    └── adr/NNNN-<title>.md
```

Модули Go: `bitrix-auto/services/<service>`, `bitrix-auto/clients/go/<service>`, `bitrix-auto/libs/go`.

**Не переносится в репозиторий** (остаётся на диске, в игноре, или удаляется): `recon/`, `intercom/probe_*.py`, `intercom-logs/`, `backups*/`, `import-for-camera/`, `.session_cookie*`, `scaffold/` (в архив), `front&python/CODE_STANDARDS.md` (заменён `docs/engineering-standards.md`), `video_access/docs/python-step-son/` (копия README парковок), копии `houses.yaml.bak*`, `ipeye-access.exe`, `desktop.ini`. Локальные служебные файлы (`*.local.md` и подобные) — только на диске, через `.git/info/exclude`.

---

## 6. Порядок миграции (шаг 10)

| Подшаг | Что | Поток | Зависит от | Готово, когда |
|---|---|---|---|---|
| **10.0a** | Эталон решений: выгрузка решений теневого прогона по архиву в CSV без ПДн, сравнение двух выгрузок, кэш распознавания для `run` | Видео | — | `out/baseline/decisions-pre-refactor.csv` есть, повторный прогон с кэшем даёт пустую разницу |
| **10.0b** | Монорепозиторий: история `video_access` переезжает в `services/video-access` (`git mv`), корень репозитория — `Bitrix-auto`, скелет каталогов, этот документ в `docs/` | Общий | 10.0a | `git status` чистый, сборка и тесты `video-access` проходят из нового места, push выполнен |
| **10.0c** | Импорт парковок: код `front&python` → `services/parking` (без исследовательских файлов), пароли домофонов — в `.env` | Парковки | 10.0b | тесты парковок проходят, в индексе нет секретов и ПДн |
| **10.1** | Контракты `api/*.v1.yaml` для `bitrix-gateway`, `ipeye-gateway`, `documents`, `video-access`; `libs/go`; правка §1 стандарта; поток «Парковки» сверяет потребности `parking` | Видео | 10.0b | спецификации проходят линтер, поток «Парковки» подтвердил методы парковок |
| **10.2** | `bitrix-gateway` + клиенты Go и Python; `video-access` переключается (старый адаптер остаётся за флагом) | Видео | 10.1 | A/B-прогон по архиву: решения через шлюз = решения напрямую; образ шлюза собирается и проходит healthcheck |
| **10.3** | `ipeye-gateway`; `video-access` переключается | Видео | 10.2 | A/B-прогон: разница пустая; защиты записи проверены тестами на запрет; образ собирается |
| **10.4** | `documents`: `ocrsvc` → `services/documents` (Bearer, лимиты, `/healthz` `/readyz`, Dockerfile, DOCX) | Видео | 10.1 | A/B-прогон с настоящим распознаванием: разница пустая |
| **10.5a** | `video-access` по стандарту: раскладка `internal/{app,config,httpapi,domain,store}`, `cmd/video-access` и `cmd/video-access-tools` (раздел 8), миграции SQL, конфиг из окружения; старые адаптеры и `ocrsvc` удаляются | Видео | 10.2–10.4 | итоговое сравнение с эталоном 10.0a; образы сервисов «Видео» собираются |
| **10.5b** | API для панели (3.4); защита «боевой режим только на эталоне»; живая проверка через оба шлюза на тестовых сделках | Видео | 10.5a | API отвечает по контракту; боевой режим на компьютере разработчика не включается; живая проверка пройдена |
| **10.6** | `redline-gateway` из кода парковок | Парковки | 10.0c | контракт OpenAPI 3.1, сервис на FastAPI/uv, клиент `clients/python/redline_gateway`, переключатель `REDLINE_TRANSPORT=direct|gateway`, A/B-верификация чтений и dry-run |
| **10.7** | Разделение `panel` и `parking`; `parking` → `bitrix-gateway`; `panel` → API `video-access` вместо чтения базы | Парковки | 10.2, 10.5b, 10.6 | панель показывает видео через API; лимит Битрикс24 общий; образы `panel` и `parking` собираются |
| **10.8a** | Docker для разработки, часть «Видео»: `deploy/compose.yaml` + `deploy/compose.dev.yaml` — `bitrix-gateway`, `ipeye-gateway`, `documents` (обе цели), `video-access`, Portainer; та же сборка на эталонном компьютере (клон, перенос локальных файлов скриптом, выкат по git-тегу) | Видео | 10.5b | `docker compose up -d` поднимает часть «Видео», все контейнеры healthy, весь стек в теневом режиме; на компьютере разработчика и на эталоне |
| **10.8b** | Полная сборка: в тот же compose добавляются `parking`, `panel`, `redline-gateway`, nginx с самоподписанным сертификатом | Видео (сервисы парковок — по образам потока «Парковки») | 10.7, 10.8a | `docker compose up -d` поднимает всё, все контейнеры healthy, панель открывается по HTTPS, весь стек в теневом режиме |
| **10.10** | `pc-admin`: каркас раздела «Администрирование ПК» — сервис (Go, :8087), контракт `api/pc-admin.v1.yaml`, ADR 0002, пустой раздел в панели; без подключений к машинам | Видео (раздел панели — по потоку «Парковки») | 10.8b | контракт проходит линтер, сервис отдаёт реестр и аудит, этапы а–е отвечают 501, тесты проходят |
| **10.11а** | `pc-admin`: SSH-подключение, состояние и характеристики машин (`system_status`), установка служебного ключа (`install_service_key`), TOFU отпечатков хостов; панель не затрагивается | Видео | 10.10 | тесты на поддельном SSH-сервере проходят, чтение `system_status` на тестовых машинах при `PC_ADMIN_WRITE_MODE=off` отвечает |
| **10.11б** | Панель: раздел «Администрирование ПК» работает через `pc-admin` (`/api/v1/pcadmin/*`, роли `pc_admin` и `admin`): реестр, импорт CSV, опрос по SSH, установка служебного ключа, журнал; учётная запись `pc_admin` из окружения | Парковки (панель), Видео (`pc-admin`) | 10.11а | тесты панели с поддельным `pc-admin` проходят, раздел открывается на эталоне, `PC_ADMIN_WRITE_MODE=off` |
| **10.11в** | `pc-admin` на эталоне в боевом режиме записи: `PC_ADMIN_WRITE_MODE=all`, служебный ключ SSH (файл вне git) и автоустановка ключа при добавлении машины (`PC_ADMIN_AUTO_INSTALL_KEY`); дальше вход на машины только по ключу | Видео (`pc-admin`), `deploy/` — по потоку «Парковки» | 10.11б | на тестовой машине ключ ставится сам, `ssh_key_installed=true`, повторный опрос идёт по ключу |
| **10.11г** | `pc-admin`: необязательный пароль на каждую машину (`password` при добавлении/изменении, миграция 0003; пусто — эталонный `PC_ADMIN_SSH_PASSWORD`) и явная причина офлайна в списке машин (`last_error_code`, панель показывает «пароль не принят» вместо просто «офлайн»); в CSV пароль не передаётся | Видео (`pc-admin`), Панель (раздел, форма) — по потоку «Парковки» | 10.11б | машина со своим паролем опрашивается без эталонного пароля, `ssh_auth_failed` виден в списке, секрет не появляется в ответах API и журналах |
| **10.13** | `pc-admin` и панель: инвентаризация ПО (этап г, только чтение) — команда каталога `software_inventory` (ветки реестра Uninstall, без `Win32_Product`), хранение (миграция 0005, атомарная замена списка), эндпоинты `…/software`, `…/software/refresh`, `/v1/software`, `/v1/software/machines`; в панели — блок «Программы» в карточке машины и вкладка поиска по всем машинам | Видео (`pc-admin`, `api/pc-admin.v1.yaml`), Парковки (панель, `api/panel.v1.yaml`) | 10.11г | тесты pc-admin (поддельный SSH) и панели проходят, `Win32_Product` нет ни в одном скрипте, названия программ не попадают в журнал/аудит/метрики, живая проверка опроса на локальной машине при `PC_ADMIN_WRITE_MODE=off` |

Каждый сервис получает свой `Dockerfile` в подшаге, где его выносят (стандарт §14): образ собирается, контейнер стартует и проходит healthcheck. К концу шага 10 (подшаг 10.8b) вся система запускается в Docker одной командой — дальше разработка ведётся на этой сборке. Шаг 12 — перенос той же сборки на боевой сервер (раздел 9).

Дальше — шаг 11 (панель для видео: очередь, причины, ручные действия) и шаг 12 (развёртывание, раздел 9).

### 6.1. Правила на время миграции

1. **Проверка поведения A/B:** в подшагах 10.2–10.4 старый адаптер остаётся доступен флагом; прогон по архиву делается двумя путями в один день, выгрузки решений сравниваются. Итоговое сравнение с эталоном 10.0a — в 10.5a (возможны объяснимые отличия из-за изменившихся данных CRM и IPEYE — каждое разбирается).
2. **Всё новое — сначала в теневом режиме**; запись в шлюзах по умолчанию выключена.
3. **Коммиты — по правилам репозитория, их делает один исполнитель.** После каждого подшага — коммиты и push.
4. **Каталоги разделены по потокам работ** (раздел 5). Общие файлы (`docs/architecture.md`, `go.work`, `Taskfile.yml`, `.gitignore`, `deploy/`) меняются только в подшаге, где это указано.
5. **На время 10.0b вся остальная работа в репозитории останавливается.**
6. **Боевые парковки** работают с сетевой шары `\\kipsan-it\VSWork\parking-integration` и в шаге 10 не трогаются.

---

## 7. Риски

| Риск | Мера |
|---|---|
| Превышение лимита Битрикс24 в переходный период | лимиты 1+1 запрос/с (раздел 4), переключение `parking` на шлюз в 10.7 |
| Потеря файлов, которых нет в git (`houses.yaml`, `config.yaml`, `.env`, локальные заметки, базы), при переносе репозитория | полная копия папки до 10.0b, перенос `mv`, а не через git; запрет `git clean` / `reset --hard` |
| Утечка пароля жильца или текстов документов в логи шлюзов | тела не логируются; тест на отсутствие пароля в логах |
| Специальные права IPEYE при создании через ЛК | проверка полей в транспорте шлюза + проверка после сохранения (как сейчас) |
| Поломка venv `ocrsvc` после переноса папки | проверка `/readyz`; при сбое — удалить `.venv` и запустить `setup.ps1` |
| Изменение данных CRM/IPEYE между эталоном и итоговым прогоном | A/B в один день на каждом подшаге; итоговые отличия разбираются по сделкам |

---

## 8. Чистка `cmd/ipeye-access`

Рабочий цикл `run` становится `services/video-access/cmd/video-access`. Диагностика — отдельный бинарник `cmd/video-access-tools`. Кандидаты на удаление в 10.5a (разовые расследования завершены): `mail-diag`, `mail-incoming`, `mail-sender`, `staff-letters`, `discover`, `requests`. Окончательный список подтверждает пользователь.

Итог 10.5a (решение пользователя): удалены `mail-diag`, `mail-incoming`, `mail-sender`, `staff-letters`, `requests` и `ipeye lk-info` (списка пользователей веб-ЛК и групп пользователей нет в контракте `ipeye-gateway`; при необходимости — расширить контракт). `discover` остался: подсчёт сделок по стадиям — одним обходом воронки через шлюз. Остальные команды переведены на `clients/go/*`; прямых клиентов Битрикс24 и IPEYE и `ocrsvc` в `video-access` больше нет.

---

## 9. Развёртывание (шаг 12)

| Что | Решение |
|---|---|
| Сервер | боевой — отдельная машина на **Linux** в офисной сети 11.100.x.x (камеры Redline доступны только из неё). Docker Desktop на Windows — только для разработки (10.8a–10.8b), не для работы 24/7 |
| Оркестрация | **Docker Compose**, один файл `deploy/compose.yaml`; Kubernetes/Swarm не нужны — один сервер, отказоустойчивости между машинами нет |
| Вход снаружи | **nginx** — единственный опубликованный порт: HTTPS, лимит размера запроса и частоты входа, статика, журнал запросов. Проксирует **только в `panel`**; маршрутизацию к сервисам делает `panel` после проверки сессии, роли и записи в аудит. Между сервисами nginx не стоит |
| Сертификат | вариант 1 — внутренний (самоподписанный или свой центр сертификации), корень ставится на компьютеры операторов; вариант 2 — сертификат на поддомен компании, указывающий на адрес сервера в офисной сети (нужен доступ к DNS домена) |
| Зависания | `healthcheck` у каждого контейнера + перезапуск unhealthy-контейнеров (autoheal или сторожевой таймер в сервисе) |
| Данные | именованные тома на локальном диске; ночные копии баз SQLite (через `.backup`), `houses.yaml` и конфигов — на сетевую шару; рабочие базы на шаре не держать |
| Логи | драйвер `json-file` с `max-size` и `max-file` |
| Оповещения | о падении сервиса и о непрошедших проверках (например, Uptime Kuma или письмо); Prometheus и Grafana — по желанию позже |
| Секреты | один `.env` на сервере с правами только для владельца; в git — `deploy/.env.example` |
| Секреты в 10.8a | у каждого сервиса свой `services/<сервис>/.env` (`env_file` в compose) — контейнер видит только свои секреты; адреса, порты, пути к базам и режимы задаёт ключ `environment` compose, он важнее `.env`. `deploy/.env` — только переменные подстановки compose, без секретов. На эталон файлы вне git переносит `deploy/sync-local-files.ps1` (список — `deploy/local-files.txt`), права — только у пользователя. Один `.env` на сервере — решение шага 12 |
| Роль машины | файл `/etc/bitrix-auto/deploy-role` (`production` на боевом сервере, `reference` на эталоне; на компьютере разработчика файла нет — `dev`), монтируется в контейнеры только на чтение; без него запись `all` в шлюзах и боевой режим `video-access` не включаются (раздел 3.4). На Windows-эталоне — `%ProgramData%\bitrix-auto\deploy-role`: `deploy/release.ps1` монтирует его, если это файл, иначе — `deploy/deploy-role.dev` (слово `dev`), чтобы Docker не создал каталог на месте отсутствующего файла. В черновике (`compose.dev.yaml`) файл роли не монтируется |
| Обновление | `git pull` + `docker compose up -d --build` по команде администратора; автоматическое обновление образов не используется. На эталоне (10.8a) — только `deploy/release.ps1 <тег>`: `git fetch --tags`, checkout тега, `up -d --build --wait`; откат — тот же скрипт с предыдущим тегом. Теги — `ref-ГГГГММДД-N`, на эталоне руками ничего не правится (скрипт останавливается, если `git status` не пуст) |
| Эталон (10.8a) | ПК в офисной сети, Windows 11 + Docker Desktop, вход по ssh. Две папки под профилем пользователя: `bitrix-auto` — клон по тегу (проект compose `bitrix-auto-ref`, оверлей `compose.ref.yaml`, порты `127.0.0.1` 8082/8083/8084/8010/8011, Portainer 9443) и `bitrix-auto-stage` — копия рабочей копии разработчика для отладки (`bitrix-auto-stage`, `compose.dev.yaml`, порты 8182/8183/8184/8110/8111). git — портативный MinGit в `%ProgramData%\bitrix-auto\mingit` (не в PATH системы), ключ GitHub только на чтение — в `%ProgramData%\bitrix-auto\ssh` (через `GIT_SSH_COMMAND`). Порты 8080, 8050 и 8100 на этом ПК заняты чужими процессами. Подробно — `deploy/README.md` |
| Ресурсы | `mem_limit` и `cpus` у каждого контейнера: `documents` — 4 ГБ, `documents-paddle` — 3 ГБ, у обоих 2 CPU; остальные — по замеру с запасом (`deploy/compose.yaml`); на машине с другими процессами контейнеры не забирают всю память и процессор |
| Управление через веб | **Portainer** (закреплённая версия образа, не `latest`) — только для администратора: отдельный пароль, доступ только с его компьютера (в разработке — порт только на `127.0.0.1`, на боевом сервере — ограничение по IP в nginx), не для операторов. Он видит переменные окружения всех контейнеров, поэтому доступ к нему = доступ ко всем секретам. Источник истины — `deploy/compose.yaml` в git, правки стеков в веб-интерфейсе не делаются |
| Сборка для разработки (10.8a–10.8b) | `compose.dev.yaml` поверх общего файла: порты сервисов — только на `127.0.0.1` и смещённые (81xx), теневой режим задаётся в самом оверлее (`environment`, `command`, политика шлюза из репозитория) и через `.env` не переопределяется, файл роли не монтируется, самоподписанный сертификат nginx, **весь стек в теневом режиме** (запись в шлюзах выключена, парковки — dry-run): боевые парковки в это время работают с сетевой шары и опрашивают ту же воронку 1 — двойной боевой обработки быть не должно |

---

## 10. Решения, которые нужно подтвердить

1. `documents` — только распознавание; разбор и сверка документов остаются в `video-access` (раздел 2, п. 1).
2. `redline-gateway` — на Python; `scaffold/` — в архив.
3. Монорепозиторий — GitHub `hausond/bitrix-auto`; история `video_access` переносится через `git mv`; корневой локальный `.git` архивируется.
4. `ipeye-gateway` включает веб-ЛК.
5. Порты для локального запуска (раздел 2).
6. Один вебхук Битрикс24 — у `bitrix-gateway`; записи парковок в CRM будут идти от владельца этого вебхука.
