# ipeye-gateway

Единственный шлюз к облачному видеонаблюдению IPEYE для `video-access` (контракт — `api/ipeye-gateway.v1.yaml`,
решения — `docs/architecture.md`, раздел 3.2). Учётная запись ЛК IPEYE есть только у шлюза.

Что делает шлюз:

- отдаёт снимок ЛК (псевдопользователи, камеры с правами, группы устройств с восстановленными id) — из API IPEYE,
  с кэшем на `IPEYE_GW_SNAPSHOT_TTL`;
- отдаёт права одного псевдопользователя: камеры — по API, группу и специальные права — по списку веб-ЛК;
- создаёт псевдопользователя и выдаёт права «эфир и архив» через веб-ЛК (в API этого нет), меняет пароль и удаляет
  через API — только с `Idempotency-Key` и только если это разрешает режим записи.

## Раскладка

```text
cmd/ipeye-gateway/         запуск шлюза и подкоманда healthcheck
internal/app/              сборка зависимостей, журнал «вызов IPEYE», запуск и остановка
internal/config/           окружение IPEYE_GW_*
internal/httpapi/          HTTP API (strict-сервер из gen/, middleware из libs/go)
internal/httpapi/gen/      сгенерировано из контракта — руками не править
internal/domain/           режим записи и тестовые логины, проверка полей, идемпотентность, маска пути (без ввода-вывода)
internal/store/            SQLite: ключи идемпотентности, секрет отпечатков; migrations/
internal/ipeye/            адаптер API и веб-ЛК (копия internal/ipeye из video-access, дополнения — в doc.go пакета)
internal/ipeye/ipeyetest/  моки API и веб-ЛК для тестов
internal/gate/             очередь к веб-ЛК (одна сессия, операции по одной)
internal/snapshot/         кэш снимка
internal/metrics/          метрики Prometheus
```

## Запуск

Локально (Windows, Git Bash), из каталога сервиса:

```bash
cp .env.example .env   # вписать учётную запись ЛК, адрес API и токен вызывающего
go build -o bin/ipeye-gateway.exe ./cmd/ipeye-gateway && bin/ipeye-gateway.exe
```

Шлюз читает `.env` из текущего каталога (флаг `-env-file`; переменные окружения важнее файла), слушает
`IPEYE_GW_ADDR` (локально — `127.0.0.1:8084`). Проверка: `curl http://127.0.0.1:8084/readyz`.

Docker (контекст — корень репозитория, нужен `libs/go`):

```bash
docker build -f services/ipeye-gateway/Dockerfile -t ipeye-gateway .
```

Образ: многоэтапная сборка на `golang:1.22.12-alpine3.21`, итог — `alpine:3.21.3` с `ca-certificates`, процесс от
пользователя `gateway` (uid 10001), `HEALTHCHECK` — `ipeye-gateway healthcheck` (GET `/healthz` на `IPEYE_GW_ADDR`),
база — том `/data`, режим записи в образе — `off`. Секретов в образе нет.

## Переменные окружения

| Переменная | По умолчанию | Что |
|---|---|---|
| `IPEYE_GW_LOGIN`, `IPEYE_GW_PASSWORD` | — (обязательны) | учётная запись ЛК (API и веб-ЛК) — **секрет** |
| `IPEYE_GW_LK_LOGIN`, `IPEYE_GW_LK_PASSWORD` | как у API | другая учётная запись для веб-ЛК (обе или ни одной) — **секрет** |
| `IPEYE_GW_API_URL` | — (обязательна) | адрес REST API IPEYE (значения по умолчанию в коде нет) |
| `IPEYE_GW_LK_URL` | `https://www.ipeye.ru/ipeye_service/index.php` | адрес веб-ЛК |
| `IPEYE_GW_LK_USER_GROUP` | пусто («Без группы») | группа псевдопользователей ЛК для новых жильцов (название) |
| `IPEYE_GW_TOKEN_<CALLER>` | — (хотя бы один) | токен вызывающего: `VIDEO_ACCESS` → `video-access` — **секрет** |
| `IPEYE_GW_TOKEN_ACCOUNT_BALANCE` | — (необязателен) | выделенный токен вызывающего `account-balance` только для `GET /v1/account/balance` — **секрет** |
| `IPEYE_GW_ADDR` | `127.0.0.1:8084` | адрес HTTP API (в образе — `0.0.0.0:8080`, `ENV` в Dockerfile) |
| `IPEYE_GW_DB_PATH` | `/data/ipeye-gateway.db` | база шлюза (каталог создаётся) |
| `IPEYE_GW_SNAPSHOT_TTL` | `30s` | срок кэша снимка (`0` — без кэша) |
| `IPEYE_GW_WRITE_MODE` | `off` | `off` \| `test_logins` \| `all` |
| `IPEYE_GW_TEST_LOGINS` | — | тестовые логины через запятую (обязательны при `test_logins`) |
| `IPEYE_GW_API_RATE` | `2` | лимит запросов к API, запросов/с (не больше 5) |
| `IPEYE_GW_LK_INTERVAL` | `3s` | пауза между действиями в веб-ЛК (не меньше 3 с) |
| `IPEYE_GW_LK_MAX_WAIT` | `2m` | сколько операция ждёт очереди к веб-ЛК; дольше — `429` + `Retry-After` |
| `IPEYE_GW_REQUEST_TIMEOUT` | `60s` | таймаут одного запроса к IPEYE |
| `IPEYE_GW_WRITE_TIMEOUT` | `5m` | срок изменения вместе с проверками (не меньше 1 мин) |
| `IPEYE_GW_MAX_BODY_KB` | `64` | предел тела запроса (больше — `413 payload_too_large`) |
| `IPEYE_GW_IDEMPOTENCY_TTL` | `24h` | срок хранения ключей идемпотентности (не меньше 24 ч) |
| `IPEYE_GW_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `DEPLOY_ROLE_FILE` | `%ProgramData%\bitrix-auto\deploy-role` (Windows), `/etc/bitrix-auto/deploy-role` | файл роли машины (общий для всех сервисов, без префикса) |

Конфиг проверяется при старте; ошибка называет параметр, но не значение.

**Роль машины** — свойство машины, а не репозитория и не `.env`: файл вне репозитория (`DEPLOY_ROLE_FILE`) с
одним словом `reference` (эталонный компьютер) или `production` (боевой сервер); в контейнере он монтируется только
на чтение. Нет файла или в нём другое — роль `dev` (предупреждение в журнале). В роли `dev` шлюз **не стартует** с
`IPEYE_GW_WRITE_MODE=all`; `off` и `test_logins` разрешены везде. Роль пишется в журнал при старте (`deploy_role`).

## Чтение баланса

`GET /v1/account/balance` доступен только во внутреннем API со своим Bearer-токеном.
Токен `account-balance` отклоняется на всех остальных маршрутах. Служебные маршруты доступны без токена.
Запрос использует учётную запись REST API шлюза и возвращает `amount` точной десятичной строкой и
`observed_at` в UTC. Валюта и единица измерения пока не определены.
Разграничение доступа применяется до обращения в IPEYE.

## Защиты записи

- **Режим записи** `off | test_logins | all` (по умолчанию `off`): при `off` любое изменение — `403 forbidden_by_guard`,
  при `test_logins` — только логины из `IPEYE_GW_TEST_LOGINS` (точное совпадение). Отказ — до обращения к IPEYE.
  Второй рубеж — сам адаптер: клиенты API и веб-ЛК создаются с теми же правилами (`Live` только при `all`,
  тестовые логины только при `test_logins`) и ещё раз проверяют фактический логин в ЛК до запроса и в транспорте.
- **Специальные права** (`sub_admin_access`, `devices_add_access`, `devices_access`, `accounting_access`,
  `balance_visibility`) не отправляются никогда: веб-ЛК включает право самим наличием поля (даже `=0`). Тело мастера
  собирается из белого списка полей, а транспорт `lkGuardTransport` не пропускает запрос с любым другим полем
  (`TestLKGuard_SpecialFieldsNeverSent`, `TestSpecialFields_NeverSent`). После создания пользователь перечитывается:
  включённые права снимаются правкой без полей, ответ — `504 outcome_unknown` (сверить ЛК).
- Пользователя со специальными правами шлюз не меняет (права, пароль, удаление — `403`); группу со специальными
  правами или правами на камеры жильцу не назначает (`403`).
- **Веб-ЛК:** одна сессия, операции по одной (очередь `gate`), между действиями — не меньше 3 с. Не дождались
  очереди — `429 upstream_rate_limited` (операция не начиналась). Капча при входе — `502 upstream_unavailable`, вход
  приостанавливается на час (`/readyz` — `lk: false`); неверный пароль — на 15 мин. Капча не обходится.
- **Пароли не логируются** ни в каком виде; в базе — только HMAC-отпечаток тела (секрет — в той же базе, создаётся
  при первом запуске), чтобы по отпечатку нельзя было подобрать пароль.

## Изменения и идемпотентность

- Все изменения — с `Idempotency-Key` (`<caller>:<entity>:<id>:<action>[:<attempt>]`). Повтор с тем же ключом и
  телом — сохранённый ответ, IPEYE не вызывается; другое тело или первая попытка ещё идёт — `409 conflict`.
- Сохраняются успешные ответы и `504 outcome_unknown`; ошибки «точно не выполнено» (`400`, `403`, `404`, `409` логин
  занят, `429`, `502`) освобождают ключ.
- Изменения не повторяются вслепую. Точно не выполненным считается то, что адаптер пометил `NotApplied` (отказ до
  отправки, чтение списков и проверка полей мастера до сохранения, перепроверка списка после сбоя создания) и ответы
  IPEYE, после которых запрос не исполняется; остальное — `504`. Смена пароля через API повторяется адаптером при
  5xx (повтор с тем же паролем безопасен), удаление после сбоя проверяется чтением списка.
- Изменение доводится до конца, даже если вызывающий отключился; после изменения кэш снимка сбрасывается.
- Создание: логин уже есть в ЛК — `200`, `created: false`, пользователь не меняется.

## Служебные эндпоинты, журнал и метрики

`/healthz` — всегда 200; `/readyz` — база доступна, вход в API выполняется (по сети — только когда токена нет или
он истекает), вход в веб-ЛК не приостановлен; `/metrics`:

- `ipeye_gw_http_requests_total{operation,status}`, `ipeye_gw_http_request_duration_seconds{operation}`;
- `ipeye_gw_upstream_calls_total{target,op,result}` — обращения к API (`target="api"`) и веб-ЛК (`"lk"`);
- `ipeye_gw_lk_failures_total`, `ipeye_gw_lk_queue_wait_seconds`, `ipeye_gw_lk_queue_rejected_total`;
- `ipeye_gw_snapshot_cache_total{result}` — снимок из кэша (`hit`) или из IPEYE (`miss`);
- `ipeye_gw_idempotent_replays_total{operation}`.

Журнал — JSON в stdout: одна запись на запрос (метод, путь, статус, длительность, `request_id`, `caller`);
«вызов IPEYE» на каждое HTTP-обращение (`target`, `op` — метод и путь API или route веб-ЛК с шагом мастера,
`result`, `write` — изменяющий ли); «изменение выполнено». При остановке — «шлюз остановлен: итоги».
**Логин жильца в пути** `/v1/pseudo-users/{login}…` пишется маской (`ipeye.MaskLogin`), полностью — только тестовый;
хвост пути не по контракту — «…». Тела запросов и ответов не логируются. Тест
`TestLogs_NoResidentLoginsPasswordsOrSecrets` проверяет журнал на выдуманных данных.

## Перегенерация кода из контракта

Из каталога сервиса и клиента (oapi-codegen v2.5.0; предупреждение «OpenAPI 3.1 is not yet supported» ожидаемо):

```bash
cd services/ipeye-gateway && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../api/ipeye-gateway.v1.yaml
```

```bash
cd clients/go/ipeye-gateway && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../../api/ipeye-gateway.v1.yaml
```

Сгенерированный код зависит от `github.com/oapi-codegen/runtime` **v1.2.0** (v1.3+ требуют Go 1.24).

## Подводные камни

- `GET /groups` API отдаёт группы без id — шлюз восстанавливает id по порядку списка и названиям камер
  (`ipeye.AssignGroupIDs`); неоднозначные — `device_group_id: 0` и `candidates`. Порядок групп в снимке — как у
  IPEYE, от него зависят восстановленные id.
- Id камер в веб-ЛК не совпадают с `devcode` API: соответствие читается из таблицы прав группы псевдопользователей.
- `group_id` мастера — группа **псевдопользователей** (метка в списке ЛК), не группа камер.
- Создание через веб-ЛК — около десяти действий по 3 с (вход, списки, проверка группы, три шага мастера,
  перечитывание), т. е. 30–40 с; у клиента срок запроса должен быть больше `IPEYE_GW_WRITE_TIMEOUT`.
- `403 forbidden_by_guard` бывает и от режима записи, и от специальных прав: адаптер `video-access` различает их
  чтением `GET /v1/pseudo-users/{login}`.
- Для `GET /v1/pseudo-users/{login}` и проверок перед паролем и удалением нужен список веб-ЛК — это действие в
  очереди веб-ЛК (3 с).
