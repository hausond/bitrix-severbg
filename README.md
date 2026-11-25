# Bitrix-auto

[![Go Version](https://img.shields.io/badge/Go-1.22%2B-00ADD8?style=flat&logo=go)](https://golang.org)
[![Python Version](https://img.shields.io/badge/Python-3.12-3776AB?style=flat&logo=python)](https://python.org)
[![FastAPI](https://img.shields.io/badge/FastAPI-0.115%2B-009688?style=flat&logo=fastapi)](https://fastapi.tiangolo.com)
[![Docker Compose](https://img.shields.io/badge/Docker-Compose%20v2-2496ED?style=flat&logo=docker)](https://docker.com)
[![Storage](https://img.shields.io/badge/Storage-SQLite%20(Pure%20Go%20WAL)-003B57?style=flat&logo=sqlite)](https://pkg.go.dev/modernc.org/sqlite)
[![Privacy](https://img.shields.io/badge/152--ФЗ-Zero--Storage%20%7C%20In--Memory-success)](https://ru.wikipedia.org/wiki/Федеральный_закон_«О_персональных_данных»)
[![Observability](https://img.shields.io/badge/Metrics-Prometheus%20%2Fmetrics-E6522C?style=flat&logo=prometheus)](https://prometheus.io)
[![Contracts](https://img.shields.io/badge/API-OpenAPI%203.1-6BA539?style=flat&logo=openapiinitiative)](https://spec.openapis.org/oas/v3.1.0)

Высоконадежная распределенная платформа автоматизации бизнес-процессов управляющей компании (УК «Северный Берег»). Система связывает облачную CRM Битрикс24, локальный конвейер верификации документов (OCR), облачную инфраструктуру видеонаблюдения IPEYE и комплекс распознавания госномеров на парковках (камеры Redline).

Проект разработан по принципам чистой архитектуры, контрактного проектирования (API-first), соблюдения стандарта 152-ФЗ (Zero-Storage), строгой идемпотентности мутирующих операций и высокой отказоустойчивости в распределенной среде.

---

## 🏛 Архитектура системы

Вся платформа построена на принципах микросервисной изоляции. Прямое обращение сервисов к внешним системам (CRM Битрикс24, ЛК IPEYE, камеры Redline) категорически запрещено — взаимодействие происходит через специализированные шлюзы (Gateways) с едиными политиками безопасности, защитой от превышения лимитов и сериализацией запросов.

```mermaid
flowchart TD
    subgraph External ["Внешние системы и устройства"]
        B24["Битрикс24 (Облачная CRM)"]
        IPEYE["IPEYE Cloud (Видеонаблюдение)"]
        RedlineCam["Камеры Redline (Распознавание госномеров)"]
        WinPC["Windows-компьютеры офиса (SSH)"]
        Share1C["Сетевая обменка с дистрибутивами 1С (SMB, только чтение)"]
    end

    subgraph Gateways ["Слой шлюзов и безопасности"]
        B24GW["bitrix-gateway (Go)\nЛимит 2 rps • Idempotency-Key • Whitelist"]
        IPEYEGW["ipeye-gateway (Go)\nСессия веб-ЛК • Anti-Escalation • Snapshot Cache"]
        RedlineGW["redline-gateway (Python)\nМьютекс на камеру • Cooldown 180s • Digest Auth"]
    end

    subgraph CoreServices ["Сервисы бизнес-логики"]
        VideoAccess["video-access (Go)\nState Machine • Zero-Storage • Справочник МКД"]
        ParkingService["parking (Python)\nАвтооткрытие воронки 1 • Дельта номеров • Бэкапы"]
        DocService["documents (Python / OCR)\nRussianDocsOCR (MRZ) • Tesseract 5 • PaddleOCR v5"]
        PcAdmin["pc-admin (Go)\nРеестр машин • Каталог SSH-команд • Контроль версий 1С"]
    end

    subgraph Presentation ["Слой представления и доступа"]
        Nginx["Nginx Reverse Proxy\nHTTPS (TLS) • Rate Limiting"]
        Panel["panel (Python / FastAPI)\nЕдиная веб-панель • RBAC • Аудит"]
    end

    B24 <-->|REST Webhook| B24GW
    IPEYE <-->|API / Web-LK| IPEYEGW
    RedlineCam <-->|Digest HTTP| RedlineGW

    B24GW <-->|OpenAPI / JSON| VideoAccess
    B24GW <-->|OpenAPI / JSON| ParkingService
    IPEYEGW <-->|OpenAPI / JSON| VideoAccess
    RedlineGW <-->|OpenAPI / JSON| ParkingService

    VideoAccess <-->|In-Memory Scans| DocService

    WinPC <-->|SSH, служебный ключ| PcAdmin
    Share1C -->|SMB, чтение| PcAdmin

    VideoAccess -->|OpenAPI (Read-only)| Panel
    ParkingService -->|OpenAPI| Panel
    PcAdmin -->|OpenAPI| Panel
    Nginx -->|Проксирование| Panel
```

---

## 🚀 Ключевые возможности и инженерные решения

### 1. Строжайшее соблюдение 152-ФЗ (Концепция Zero-Storage)
- Все персональные данные жильцов (паспорта, выписки ЕГРН, ФИО, номера телефонов, адреса) обрабатываются **исключительно в оперативной памяти** (`In-Memory Processing`).
- Файлы документов скачиваются в буфер памяти, передаются в сервис распознавания через `tmpfs` в контейнере и немедленно затираются.
- В постоянных базах данных (SQLite) и структурированных логах хранятся только технические идентификаторы сделок, статусы верификации и маскированные атрибуты.

### 2. Защищенный шлюзовой контур (API Gateways)
- **`bitrix-gateway`**: Единственный держатель вебхука Битрикс24. Реализует жесткий лимитер запросов (2 запроса в секунду на весь портал) с очередью ожидания и таймаутами (`429 upstream_rate_limited`), предотвращая блокировку портала.
- **`ipeye-gateway`**: Управляет выдачей прав на просмотр камер через веб-ЛК и Cloud API. Аппаратный транспорт `lkGuardTransport` на уровне HTTP-клиента гарантирует запрет отправки полей административных привилегий (`sub_admin_access`, `devices_access`).
- **`redline-gateway`**: Управляет камерами распознавания номеров. Реализует изолированные мьютексы на каждое устройство, Digest-авторизацию в памяти и автоматический кулдаун на 180 секунд для защиты от аппаратного бана IP при сетевых аномалиях.

### 3. Гарантии идемпотентности и отказоустойчивости
- Все мутирующие операции (перевод стадии сделки, отправка письма, добавление госномера, создание учетной записи) требуют заголовок `Idempotency-Key` (детерминированный ключ формата `<caller>:<entity>:<id>:<action>`).
- Ключи идемпотентности и результаты ответов кэшируются в локальных базах SQLite со сроком жизни не менее 24 часов.
- При возникновении сетевого таймаута после отправки пакета возвращается статус `504 outcome_unknown`. Слепые повторные вызовы строго запрещены: сервис обязан предварительно запросить фактическое состояние устройства/сделки.

### 4. Многослойный OCR-конвейер
- Каскад распознавания документов включает:
  1. **RussianDocsOCR (ONNX Runtime, CPU)** — локальный разбор разворота паспорта РФ с валидацией контрольных сумм машиночитаемой зоны (MRZ).
  2. **Tesseract 5 (rus + eng)** — извлечение текста с выписок и документов.
  3. **pypdfium2** — прямое чтение нативного текстового слоя PDF без потери качества.
  4. **PaddleOCR v5 (eslav)** — резервное глубокое оптическое распознавание сложных и зашумленных сканов.
- Интеллектуальный классификатор определяет 8 разновидностей документов права (выписки ЕГРН об основных характеристиках, об объекте, о переходе прав, старые формы ЕГРП, свидетельства) и отсеивает недействительные документы (договоры найма, ДДУ, счета) с понятной фиксацией причин в CRM.

### 5. Контроль окружения: «Боевой режим только на сервере»
- Механизм `deployrole` проверяет наличие системного файла роли машины (`production` / `reference` / `dev`).
- В окружении разработчика (`dev`) включение режима реальной записи (`write_mode: all` или `service.mode: live`) аппаратно заблокировано на уровне исходного кода: сервисы откажутся запускаться, гарантируя защиту боевых данных от случайного повреждения при локальной отладке.

### 6. Наблюдаемость и соответствие RFC 9457
- Все сервисы предоставляют унифицированные эндпоинты `/healthz` (liveness), `/readyz` (readiness с детальной диагностикой зависимостей) и `/metrics` (Prometheus).
- Формат ошибок строго приведен к стандарту **RFC 9457 Problem Details** (`application/problem+json`) с машинно-читаемыми кодами `code` (`validation_failed`, `forbidden_by_guard`, `upstream_rate_limited`, `outcome_unknown` и др.).
- Сквозная трассировка всех запросов через заголовок `X-Request-ID` (UUIDv7).

### 7. Администрирование ПК и контроль версий 1С (`pc-admin`)
- Реестр Windows-компьютеров офиса, состояние и характеристики, установленное ПО, открытые порты и правила брандмауэра (только просмотр). Действия на машинах идут по SSH одним служебным ключом и **только из каталога команд** — белого списка PowerShell-скриптов; произвольных команд из панели нет.
- Автоопрос по расписанию только читает. После отказа во входе автоопрос машины **останавливается без повторов**, чтобы неверные пароли не заблокировали учётную запись на самой машине.
- Запись на машинах выключена по умолчанию (`PC_ADMIN_WRITE_MODE=off`); `all` допускается только при роли машины `reference` / `production`. Закрытие порта проходит защитный список (SSH, системные службы) и пишется в аудит. Пароли машин в базе шифруются (AES-256-GCM).
- Контроль версий платформы 1С:Предприятие: эталонная версия читается с сетевой обменки по SMB (интерфейс **без операций записи**), версии на машинах берутся из сохранённых списков ПО, статусы «актуальная / устарела / новее эталона / нет данных» вычисляются при чтении. Автопроверка при отказе учётной записи тоже останавливается. Решения — [ADR 0002](docs/adr/0002-pc-admin.md) и [ADR 0003](docs/adr/0003-onec-version-control.md).

---

## 📦 Реестр микросервисов

| Сервис | Стек | Роль и назначение | Порт | Хранилище |
|---|---|---|---|---|
| [`video-access`](services/video-access/README.md) | **Go 1.22+** | Ядро автоматизации видеонаблюдения: State Machine, разбор документов, сопоставление адресов МКД | `:8082` | `video-access.db` (Zero-CGO SQLite) |
| [`bitrix-gateway`](services/bitrix-gateway/README.md) | **Go 1.22+** | Единый шлюз к Битрикс24: rate limiter 2 rps, политики вызовов, режим тестовых сделок | `:8083` | `bitrix-gateway.db` (идемпотентность) |
| [`ipeye-gateway`](services/ipeye-gateway/README.md) | **Go 1.22+** | Шлюз к API и веб-ЛК IPEYE: управление правами, защита от капчи и эскалации привилегий | `:8084` | `ipeye-gateway.db` (идемпотентность) |
| [`documents`](services/documents/README.md) | **Python 3.12** | Сервис распознавания документов (FastAPI, RussianDocsOCR, Tesseract, PaddleOCR) | `:8010`, `:8011` | In-Memory (`tmpfs`) |
| [`parking`](services/parking/README.md) | **Python 3.12** | Автоматизация парковок: синхронизация госномеров с CRM, бэкапы белых списков | `:8081` | `parking.db` (операции, снимки) |
| [`redline-gateway`](services/redline-gateway/README.md) | **Python 3.12** | Шлюз к камерам Redline: Digest-авторизация, персональные мьютексы, защита от блокировки | `:8086` | `redline_gateway.db` (идемпотентность) |
| [`panel`](services/panel/README.md) | **Python / JS** | Единая веб-панель управления оператора: UI, аудит, ручные операции, мониторинг | `:8080` | `panel.db` (сессии, журнал аудита) |
| [`pc-admin`](services/pc-admin/README.md) | **Go 1.22+** | Администрирование ПК: реестр машин, состояние и ПО по SSH, порты и брандмауэр, автоопрос, контроль версий 1С по SMB | `:8087` | `pc-admin.db` (реестр, снимки, аудит) |
| [`max-gateway`](services/max-gateway/README.md) | **Go 1.22+** | Мониторинг домофонов (TCP-проверка панелей) и оповещения о падениях в мессенджер МАКС ботом | `:8085` | `max-gateway.db` (состояние, журнал оповещений) |

### Общие модули монорепозитория
- **`libs/go/`**: базовые системные пакеты для Go-сервисов (`problem`, `reqid`, `bearer`, `accesslog`, `deployrole`).
- **`clients/go/`**: клиенты для `bitrix-gateway`, `ipeye-gateway` и `documents`, сгенерированные по OpenAPI 3.1 спецификациям через `oapi-codegen`.
- **`clients/python/`**: клиенты для Python-сервисов (`bitrix_gateway`, `redline_gateway`, `video_access`, `parking`), сгенерированные через `openapi-python-client`.
- **`api/`**: декларативные контракты OpenAPI 3.1 — единый источник истины (Single Source of Truth) для всех межсервисных взаимодействий.

---

## 🛠 Структура монорепозитория

```text
Bitrix-auto/
├── api/                         # Спецификации OpenAPI 3.1 (bitrix-gateway, video-access, parking, ...)
├── clients/                     # Автогенерируемые клиенты API
│   ├── go/                      # Сгенерировано oapi-codegen (bitrix-gateway, documents, ipeye-gateway)
│   └── python/                  # Сгенерировано openapi-python-client
├── deploy/                      # Docker Compose конфигурации, оверлеи и скрипты релизов
│   ├── compose.yaml             # Базовый Docker Compose файл
│   ├── compose.dev.yaml         # Оверлей для разработки (порты 81xx, теневой режим)
│   ├── compose.ref.yaml         # Оверлей эталонного тестового сервера
│   ├── compose.prod.yaml        # Оверлей боевого сервера
│   └── nginx.conf               # Конфигурация Reverse Proxy
├── docs/                        # Техническая документация, регламенты и стандарты
│   ├── TARGET_ARCHITECTURE.md   # Утвержденные архитектурные границы
│   ├── adr/                     # Архитектурные решения (монорепозиторий, pc-admin, контроль версий 1С)
│   ├── architecture.md          # Детальный план сервисов и порядок миграции
│   └── engineering-standards.md # Инженерные стандарты оформления кода и API
├── libs/                        # Общие инфраструктурные библиотеки
│   └── go/                      # accesslog, bearer, deployrole, problem, reqid
├── services/                    # Исходный код микросервисов
│   ├── bitrix-gateway/          # Go-шлюз к Битрикс24
│   ├── documents/               # Python/FastAPI сервис распознавания OCR
│   ├── ipeye-gateway/           # Go-шлюз к облачному видеонаблюдению IPEYE
│   ├── panel/                   # Python/FastAPI веб-панель оператора
│   ├── parking/                 # Python-сервис управления парковками
│   ├── pc-admin/                # Go-сервис администрирования ПК и контроля версий 1С
│   ├── redline-gateway/         # Python-шлюз к камерам распознавания Redline
│   └── video-access/            # Go-сервис верификации заявок на видеонаблюдение
└── go.work                      # Рабочее пространство Go (монорепозиторий)
```

---

## 🚦 Быстрый старт и запуск

### Требования
- **Go**: 1.22+
- **Python**: 3.12+ (рекомендуется менеджер пакетов `uv`)
- **Docker & Docker Compose**: v2+

### 1. Запуск полного стека в Docker (Режим разработки)

В режиме разработки (`compose.dev.yaml`) все сервисы стартуют в изолированном **теневом режиме**: запись во внешние системы выключена, а порты смещены на диапазон `81xx` для предотвращения конфликтов с локальными службами:

```bash
# Сборка и запуск всех контейнеров в теневом режиме
docker compose -p bitrix-auto-stage \
  -f deploy/compose.yaml \
  -f deploy/compose.dev.yaml up -d --build
```

Проверка состояния готовности контейнеров:
```bash
docker compose -p bitrix-auto-stage ps
```

Все сервисы проходят встроенный `healthcheck`. Проверка доступности:
```bash
curl http://127.0.0.1:8183/readyz   # bitrix-gateway
curl http://127.0.0.1:8184/readyz   # ipeye-gateway
curl http://127.0.0.1:8182/readyz   # video-access
curl http://127.0.0.1:8110/healthz  # documents (OCR)
```

Остановка окружения разработки:
```bash
docker compose -p bitrix-auto-stage down
```

### 2. Локальный запуск отдельных сервисов (без Docker)

Каждый сервис полностью автономен и может быть запущен локально:

#### Запуск `video-access` (Go):
```bash
cd services/video-access
cp .env.example .env
go run ./cmd/video-access --shadow
```

#### Запуск `bitrix-gateway` (Go):
```bash
cd services/bitrix-gateway
cp .env.example .env
go run ./cmd/bitrix-gateway
```

#### Запуск `documents` (Python OCR):
```bash
cd services/documents
cp .env.example .env
powershell -ExecutionPolicy Bypass -File setup.ps1
powershell -ExecutionPolicy Bypass -File start.ps1
```

---

## 🔒 Безопасность контейнеров (Container Hardening)

Все сервисы упакованы в соответствии с промышленными стандартами контейнерной безопасности:
- **Запуск от непривилегированного пользователя**: процессы выполняются от системных учетных записей (`uid 10001`, `gateway` / `videoaccess` / `appuser`).
- **Сброс Linux Capabilities**: `cap_drop: [ALL]` у всех контейнеров приложения.
- **Запрет повышения привилегий**: `security_opt: [no-new-privileges:true]`.
- **Лимиты ресурсов**: жесткие ограничения памяти (`mem_limit`) и процессора (`cpus`) для защиты от утечек и перегрузки сервера.
- **Временные файловые системы в памяти**: директории `/tmp` и папки логов монтируются как изолированные `tmpfs` с ограниченным размером.

---

## 📚 Документация и регламенты

- [**Целевая архитектура**](docs/TARGET_ARCHITECTURE.md) — фундаментальные принципы, границы сервисов и зоны ответственности.
- [**Архитектура и план перехода**](docs/architecture.md) — детальное описание этапов реализации, контракты и межсервисные протоколы.
- [**Архитектурные решения (ADR)**](docs/adr/) — [раскладка монорепозитория](docs/adr/0001-monorepo-layout.md), [администрирование ПК](docs/adr/0002-pc-admin.md), [контроль версий 1С](docs/adr/0003-onec-version-control.md).
- [**Инженерные стандарты**](docs/engineering-standards.md) — правила оформления кода, форматы логирования, схема обработки ошибок RFC 9457 и соглашения об именовании.
