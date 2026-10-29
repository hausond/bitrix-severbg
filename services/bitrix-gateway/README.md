# bitrix-gateway

Единственный шлюз к порталу Битрикс24 для сервисов `video-access` и `parking` (контракт —
`api/bitrix-gateway.v1.yaml`, решения — `docs/architecture.md`, раздел 3.1). Вебхук портала есть только у шлюза.

Что делает шлюз:

- отдаёт справочники, сделки, файлы, дела, товарные позиции, историю стадий, контакты и сотрудников;
- пишет в сделки (стадия, комментарий, письмо, дело, закрытие дела) и тестовые объекты (`/v1/test/*`) —
  только с `Idempotency-Key` и только если это разрешает политика вызывающего;
- держит общий лимит запросов к порталу на все вызовы — одна очередь с таймаутом ожидания.

## Раскладка

```text
cmd/bitrix-gateway/        запуск шлюза и подкоманда healthcheck
internal/app/              сборка зависимостей, запуск и остановка
internal/config/           окружение BITRIX_GW_* и файл политик
internal/httpapi/          HTTP API (strict-сервер из gen/, middleware из libs/go)
internal/httpapi/gen/      сгенерировано из контракта — руками не править
internal/domain/           политика вызывающего, идемпотентность, деньги (без ввода-вывода)
internal/store/            SQLite: ключи идемпотентности, реестр тестовых объектов; migrations/
internal/bitrix/           адаптер портала (копия internal/bitrix из video-access без testwrite-логики)
internal/bitrix/bitrixtest мок портала для тестов
internal/limiter/          общая очередь лимита
internal/metrics/          метрики Prometheus
```

## Запуск

Локально (Windows, Git Bash), из каталога сервиса:

```bash
cp .env.example .env   # вписать вебхук и токены вызывающих
go run ./cmd/bitrix-gateway
```

Шлюз читает `.env` из текущего каталога (флаг `-env-file`; переменные окружения важнее файла), слушает
`BITRIX_GW_ADDR` (локально — `127.0.0.1:8083`). Проверка: `curl http://127.0.0.1:8083/readyz`.

Docker (контекст — корень репозитория, нужен `libs/go`):

```bash
docker build -f services/bitrix-gateway/Dockerfile -t bitrix-gateway .
```

Образ: многоэтапная сборка на `golang:1.22.12-alpine3.21`, итог — `alpine:3.21.3`, процесс от пользователя
`gateway` (uid 10001), `HEALTHCHECK` — `bitrix-gateway healthcheck` (GET `/healthz` на `BITRIX_GW_ADDR`). База —
том `/data`, политики — `/etc/bitrix-gateway/policy.yaml` (в образе — копия `policy.example.yaml`, запись
выключена; рабочий файл монтируется). Секретов в образе нет.

## Переменные окружения

| Переменная | По умолчанию | Что |
|---|---|---|
| `BITRIX_GW_WEBHOOK_URL` | — (обязательна) | входящий вебхук (права `crm`, `user_basic`) — **секрет** |
| `BITRIX_GW_TOKEN_<CALLER>` | — (хотя бы один) | токен вызывающего: `VIDEO_ACCESS` → `video-access`, `PARKING` → `parking` — **секрет** |
| `BITRIX_GW_ADDR` | `0.0.0.0:8080` | адрес HTTP API |
| `BITRIX_GW_DB_PATH` | `/data/bitrix-gateway.db` | база шлюза (каталог создаётся) |
| `BITRIX_GW_POLICY_FILE` | `/etc/bitrix-gateway/policy.yaml` | файл политик |
| `BITRIX_GW_RATE` | `1` | общий лимит, запросов/с (не больше 2; переходный период — 1, `docs/architecture.md` §4) |
| `BITRIX_GW_RATE_MAX_WAIT` | `30s` | сколько запрос ждёт слота; дольше — `429 upstream_rate_limited` + `Retry-After` |
| `BITRIX_GW_TEST_OBJECTS` | `off` | `on` — включить `/v1/test/*` |
| `BITRIX_GW_MAX_FILE_MB` | `40` | предел скачиваемого файла (больше — `403 forbidden_by_guard`) |
| `BITRIX_GW_MAX_BODY_MB` | `30` | предел тела запроса (больше — `413 payload_too_large`) |
| `BITRIX_GW_IDEMPOTENCY_TTL` | `24h` | срок хранения ключей идемпотентности (не меньше 24 ч) |
| `BITRIX_GW_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

Конфиг проверяется при старте; ошибка называет параметр, но не значение. Токен без политики — ошибка старта.

## Политики вызывающих

Файл YAML (пример — `policy.example.yaml`, незнакомый ключ — ошибка): для каждого вызывающего — разрешённые
эндпоинты (operationId контракта), воронки, целевые стадии смены стадии, режим записи `off | test_objects | all`
(по умолчанию `off`), отправитель и ответственный писем, ответственный дел по умолчанию.

- Эндпоинт вне политики, чужая воронка, стадия вне списка, запись при `off` — `403 forbidden_by_guard` до
  обращения к порталу (кроме проверок, которым нужна сама сделка: её воронка читается из портала).
- `test_objects` — запись только в сделки из реестра тестовых объектов шлюза; письмо — только тестовому контакту.
- Письмо: отправитель (`MESSAGE_FROM` — «Имя <адрес>») и ответственный — из политики, копия себе выключена;
  получатель — контакт сделки, адрес — один из email этого контакта.
- `/v1/test/*` — только при `BITRIX_GW_TEST_OBJECTS=on` и режиме записи не `off`; менять и удалять — только
  объекты, созданные через эти же эндпоинты; новая сделка — в воронке `test_category_id`.

Для `video-access` (`policy.example.yaml`): воронка 5, стадии `C5:UC_10SFAP` и `C5:FINAL_INVOICE`,
пример отправителя `УК Северный берег <sender@example.com>` (настоящий адрес задаётся в локальном `policy.yaml`),
ответственный 89 (как `service.mail_*` в `config.yaml` video-access), запись выключена.

## Запись и идемпотентность

- Все записи — с `Idempotency-Key` (`<caller>:<entity>:<id>:<action>[:<attempt>]`). Ключ, отпечаток запроса
  (sha256 эндпоинта, объекта и тела — само тело не хранится) и ответ хранятся в базе не меньше 24 ч.
- Повтор с тем же ключом и телом — сохранённый ответ, портал не вызывается; другое тело или первая попытка ещё
  идёт (или прервалась) — `409 conflict`.
- Сохраняются успешные ответы и `504 outcome_unknown`; остальные ошибки (запись точно не выполнена) освобождают
  ключ.
- Записи не повторяются никогда. Сеть, таймаут или 5xx после отправки — `504 outcome_unknown`. Для стадии и
  закрытия дела шлюз после неоднозначного исхода читает фактическое состояние: совпало — успех
  (`verified_after_error: true` у стадии), нет — `504`.
- Запись доводится до конца, даже если вызывающий отключился (контекст записи не отменяется вместе с запросом).

## Служебные эндпоинты и метрики

`/healthz` — всегда 200; `/readyz` — база доступна, вебхук задан, последнее обращение к порталу не было отказом
доступа (портал на `/readyz` не опрашивается); `/metrics`:

- `bitrix_gw_http_requests_total{operation,status}`, `bitrix_gw_http_request_duration_seconds{operation}`;
- `bitrix_gw_upstream_calls_total{method,result}` — обращения к порталу (`ok`, `rate_limited`, `unavailable`, …);
- `bitrix_gw_rate_limit_wait_seconds` — ожидание слота очереди, `bitrix_gw_rate_limit_rejected_total` — отказы (429);
- `bitrix_gw_idempotent_replays_total{operation}` — повторы с тем же ключом.

Журнал — JSON в stdout: одна запись на запрос (метод, путь без query, статус, длительность, `request_id`,
`caller`), «вызов портала» на каждое обращение (метод и исход), «запись выполнена» (эндпоинт, объект). При
остановке — «шлюз остановлен: итоги» (вызовы портала, записи, ожидания и отказы очереди).

## Перегенерация кода из контракта

Из корня репозитория (oapi-codegen v2.5.0; предупреждение «OpenAPI 3.1 is not yet supported» ожидаемо):

```bash
cd services/bitrix-gateway && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../api/bitrix-gateway.v1.yaml
```

```bash
cd clients/go/bitrix-gateway && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../../api/bitrix-gateway.v1.yaml
```

Python-клиент (openapi-python-client 0.29.1 во временном venv, `ruff` в том же venv — для форматирования):

```bash
openapi-python-client generate --path api/bitrix-gateway.v1.yaml --config services/bitrix-gateway/openapi-python-client.yaml --output-path clients/python/bitrix_gateway --meta uv --overwrite
```

Сгенерированный код зависит от `github.com/oapi-codegen/runtime` **v1.2.0** — последняя версия с `go 1.20` в
`go.mod` (v1.3+ требуют Go 1.24, а модули репозитория объявляют `go 1.22`).

## Подводные камни

- **Тела не логируются**: контакты, письма и комментарии — ПДн, письмо о доступе содержит пароль жильца. В
  журнал не попадают тела, query, описания ошибок портала (могут повторять значения полей) — только метод, код и
  HTTP-статус. Тест `TestSendEmail_LogsHaveNoBodiesPasswordOrWebhook` проверяет это на выдуманных данных.
- Портал кладёт токен вебхука в `urlMachine` файловых полей — он вычищается из каждого ответа; подписи ссылок на
  файлы наружу не выходят: в `Deal.fields` файловое поле — `[{"id": …}]`, скачивание —
  `GET /v1/deals/{deal_id}/files/{file_id}?field=` (шлюз заново читает сделку и находит ссылку).
- С `useOriginalUfNames=Y` и явным `select` портал отдаёт строки пустыми массивами, поэтому шлюз всегда читает
  все поля, а `select` режет только ответ. Число обращений к порталу от `select` не зависит.
- Время портала — со смещением `+03:00`; в ответах шлюза — UTC, а `Deal.fields` — как отдал портал.
  Фильтр `since` истории стадий уходит в портал в `+03:00`.
- Цена товарной позиции — строкой с двумя знаками (`"1500.00"`, округление половины от нуля, без float);
  валюта — `currencyId` сделки.
- Очередь лимита честная (резервирование токенов по порядку обращения). Повторы чтения внутри шлюза тоже ждут
  очередь — один запрос клиента может занять несколько слотов.
- Запросы к сделкам проверяют воронку по самой сделке: `GET /v1/deals/{id}` и все записи сначала читают сделку
  (одно обращение к порталу), письмо — ещё и контакт.
