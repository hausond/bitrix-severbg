# Billing

Локальный Go-сервис для вкладки «Сервисы». Он хранит данные IPEYE, Битрикс24, Рег.ру, MANGO OFFICE и UIS в собственной SQLite. Billing может обновлять баланс IPEYE через ipeye-gateway и получать данные Рег.ру, MANGO OFFICE и UIS. Для локального просмотра есть отдельный демонстрационный режим.

## Запуск

Из `services/billing` в PowerShell:

```powershell
$env:BILLING_TOKEN_PANEL = 'example-token-billing'
$env:BILLING_LOAD_FIXTURES = 'true'
$env:BILLING_DB_PATH = 'billing.demo.db'
go run ./cmd/billing
```

Пример значений есть в `.env.example`. Процесс читает переменные окружения. SQLite-файл должен находиться на локальном диске. Родительский каталог для пользовательского пути должен существовать.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `BILLING_ADDR` | `127.0.0.1:8088` | Адрес HTTP |
| `BILLING_DB_PATH` | `billing.db` | Путь к SQLite |
| `BILLING_LOAD_FIXTURES` | `false` | Загрузить демонстрационный набор при старте |
| `BILLING_TOKEN_<CALLER>` | Обязателен хотя бы один | Bearer-токен вызывающего, например `BILLING_TOKEN_PANEL` |

```powershell
curl.exe -s http://127.0.0.1:8088/readyz
curl.exe -s -H "Authorization: Bearer $env:BILLING_TOKEN_PANEL" "http://127.0.0.1:8088/api/v1/billing/accounts?limit=2"
curl.exe -s -H "Authorization: Bearer $env:BILLING_TOKEN_PANEL" http://127.0.0.1:8088/api/v1/billing/invoices
curl.exe -s -H "Authorization: Bearer $env:BILLING_TOKEN_PANEL" http://127.0.0.1:8088/api/v1/billing/operations
```

Запрос следующей страницы передаёт полученный `next_cursor` как `cursor`. Служебные маршруты `/healthz`, `/readyz`, `/metrics` доступны без токена.

## Ручной ввод

Для рабочей базы используйте `BILLING_LOAD_FIXTURES=false` и отдельный путь `BILLING_DB_PATH`. Все маршруты `/api/v1/billing/*` требуют Bearer-токен. Для записи настройте отдельный токен, например `BILLING_TOKEN_OPERATOR`, и включите его вызывающего в список `BILLING_WRITE_CALLERS=operator`. Список разделяется запятыми, имена совпадают с именами проверенных вызывающих, например `BILLING_TOKEN_PANEL_EDITOR` соответствует `panel-editor`. Пустой список отключает запись. Для демо используется отдельный SQLite-файл.

| Метод и путь относительно `/api/v1/billing` | Данные |
|---|---|
| `POST /accounts` | `provider` (`ipeye` или `bitrix24`), `name`. Внешний идентификатор создаёт billing. |
| `PUT /accounts/{account_id}/balance` | Для ручного IPEYE. `money` содержит `amount` и `currency`. Отсутствие `money` или `null` означает неизвестную сумму. `effective_at` задаёт дату и время, на которые актуален баланс, если они известны. |
| `GET /subscriptions` | Постраничный список подписок Битрикс24 с `account_id`. |
| `POST /subscriptions` · `PUT /subscriptions/{subscription_id}` | `name`, `paid_through_date`, необязательная `next_charge_date`. При создании укажите `account_id` ручного аккаунта Битрикс24. Каждая подписка хранит свои даты. |
| `POST /invoices` · `PUT /invoices/{invoice_id}` | `number`, `money`, `status` (`draft`, `issued`, `paid`, `cancelled`), необязательные `issued_on` и `due_on`. При создании укажите `account_id`. |
| `POST /operations` · `PUT /operations/{operation_id}` | `kind` (`payment`, `top_up`, `charge`, `refund`), `money`, необязательные `occurred_at` и `invoice_id`. При создании укажите `account_id`. Связанный счёт должен принадлежать этому аккаунту. |

Счета и операции доступны в существующих списках `GET /invoices` и `GET /operations`. Статус счёта `paid` хранится независимо от движений денег. Знак суммы операции указывает направление движения. Суммы передаются десятичными строками, например `"1500.00"`. Даты передаются в формате `YYYY-MM-DD`, время — RFC 3339. Поля `account.terms` и сроки услуг Рег.ру доступны по прежним контрактам.

`PUT` заменяет редактируемые поля ручной записи целиком. Пропущенное необязательное поле очищается. При изменении billing выставляет источник `manual` и время записи `observation.observed_at` в UTC. Аудит успешного изменения содержит действие, вызывающего из Bearer, ID записи и `request_id`.

Для каждого `POST` передайте `Idempotency-Key` из 1–128 символов `A–Z a–z 0–9 . _ : -`. Ключ действует в пределах вызывающего. Повтор с тем же ключом и данными возвращает исходный ответ `201`, в том числе после исправления записи. Пробелы по краям названий и номеров удаляются, эквивалентные суммы и время нормализуются. Тот же ключ с другим действием, аккаунтом или данными возвращает `409 conflict`. Ключ и результат фиксируются в одной транзакции SQLite. Ошибки возвращаются в `application/problem+json`.

## Обновление данных поставщиков

Интеграции выключены по умолчанию. Для каждого поставщика поддерживается один аккаунт на процесс. Стабильный идентификатор аккаунта задаётся отдельно от логина и ключей. Каждая интеграция начинает обновление при старте и ждёт `BILLING_SYNC_INTERVAL` (по умолчанию `15m`) после завершения цикла. Таймаут одного HTTP-запроса задаёт `BILLING_HTTP_TIMEOUT` (по умолчанию `10s`).

| Интеграция | Включение | Обязательные настройки при включении |
|---|---|---|
| IPEYE | `BILLING_IPEYE_ENABLED=true` | `BILLING_IPEYE_ACCOUNT_ID`, `BILLING_IPEYE_GW_URL`, `BILLING_IPEYE_GW_TOKEN` |
| Рег.ру | `BILLING_REGRU_ENABLED=true` | `BILLING_REGRU_ACCOUNT_ID`, `BILLING_REGRU_USERNAME`, `BILLING_REGRU_PASSWORD` |
| MANGO OFFICE | `BILLING_MANGO_ENABLED=true` | `BILLING_MANGO_ACCOUNT_ID`, `BILLING_MANGO_API_KEY`, `BILLING_MANGO_API_SALT`, `BILLING_MANGO_TIMEZONE` |
| UIS Data API | `BILLING_UIS_ENABLED=true`, режим `data_api` по умолчанию | `BILLING_UIS_ACCOUNT_ID` (числовой `app_id`), `BILLING_UIS_TOKEN`, `BILLING_UIS_CURRENCY` (код ISO 4217) |
| UIS из снимка | `BILLING_UIS_ENABLED=true`, `BILLING_UIS_MODE=snapshot` | Подтверждённый `BILLING_UIS_ACCOUNT_ID`, `BILLING_UIS_CURRENCY=RUB`, абсолютный `BILLING_UIS_SNAPSHOT_DIR` |

Для IPEYE используйте внутренний адрес шлюза, например `http://ipeye-gateway:8080`, и выделенный токен маршрута
`GET /v1/account/balance`. Рекомендуемый ID при первом включении — `ipeye-main`. Billing переводит точную сумму
из рублей в копейки и сохраняет `observed_at` шлюза с источником `provider_api`. Первый успешный ответ создаёт
аккаунт, если в SQLite ещё нет другой записи IPEYE. При наличии другой записи, включая ручную, обновление
пропускается. Нулевой баланс сохраняется. Ошибки, дробные копейки, повторы и более старые ответы оставляют
последнее успешное наблюдение в базе.

Рег.ру возвращает предоплату и список активных услуг всех типов. API отдаёт услуги постранично через `GET /api/v1/billing/services`, связывая их с аккаунтами по `account_id`. `expiration_date` — дата истечения оплаченного периода. Услуга, исчезнувшая из свежего успешного списка, перестаёт отображаться. Если она снова появится, её локальный ID сохранится. [Рег.API 2](https://www.reg.ru/reseller/api2doc)

Для MANGO OFFICE укажите часовой пояс IANA, который соответствует времени `response_at` кабинета. При переданном в ответе смещении используется это смещение. В `balance.effective_at` хранится время актуальности баланса, в `balance.observation.observed_at` — время получения. [Получение баланса](https://docs.mango-office.ru/ru/5_api-i-razrabotka/1_api-mango-office/5_opisanie_metodov_api_virtualnoy_ats_mango/7_7_api_konfiguratsiya/3_7_6_poluchenie_balansa.html)

UIS сохраняет `balance`. Для ответа без валюты используется `BILLING_UIS_CURRENCY`. [Метод get.account](https://www.uiscom.ru/academiya/spravochnyj-centr/dokumentatsiya-api/data_api/account/get_account/)

Режим снимка читает `uis-balance.json` из выделенного каталога. Он сохраняет время наблюдения из файла и источник «Личный кабинет UIS». При повторе файла, при более старом наблюдении и при ошибке чтения в SQLite остаётся последнее успешное наблюдение. Токен Data API для этого режима не требуется.

На черновике добавьте `-f deploy/compose.uis-snapshot.yaml` после основного Compose и `compose.dev.yaml`. Задайте `BILLING_UIS_SNAPSHOT_HOST_DIR` в локальном окружении запуска Compose и числовой `BILLING_UIS_ACCOUNT_ID` в `services/billing/.env` черновика. Оверлей монтирует выделенный каталог в billing для чтения и включает только адаптер UIS. Настройка сборщика и повторный вход описаны в [README утилиты](../../tools/uis-balance/README.md#сбор-снимка-на-черновике).

Переопределения адресов API перечислены в `.env.example`. При сбое сохраняется последнее успешное наблюдение соответствующего баланса или списка услуг. Для демо и данных поставщиков укажите разные `BILLING_DB_PATH`. Сервис проверяет режим существующего SQLite-файла при включении фикстур или интеграций.

## Данные

- Суммы в SQLite — знаковые 64-битные целые в минимальных единицах валюты. API отдаёт точные десятичные строки в основных единицах. Известный ноль в RUB выглядит как `"amount": "0.00"`. Если сумма неизвестна, объект `money` отсутствует.
- `paid_through_date` — последний оплаченный день включительно, `next_charge_date` — дата следующего списания. Это календарные даты поставщика. Обе могут быть неизвестны независимо. Время наблюдения и время операции приводятся к UTC.
- Счета и денежные операции хранятся отдельно. Сумма счёта неотрицательна. Знак операции показывает направление движения денег.
- Аккаунт идентифицируется парой `provider` и `external_id`. Счета и операции имеют собственные внешние идентификаторы в пределах аккаунта и типа записи. По каждому ключу хранится последнее наблюдение. Повтор и более раннее наблюдение оставляют запись как есть, более свежие данные обновляют её с сохранением локального ID.

## Браузерный API панели

На черновике включите профиль Compose `--profile billing`, на эталоне используйте `deploy/release.ps1` с ключом `-Billing`. В `services/billing/.env` задайте отдельный секрет `BILLING_TOKEN_PANEL_BROWSER` и точный HTTPS origin панели в `BILLING_PANEL_ORIGINS` (например, `https://localhost:8543` на черновике или `https://localhost:8443` на эталоне при входе через туннель). В Compose при первом включении доступно только чтение. Ручная запись и каждый адаптер чтения настраиваются отдельно через `deploy/.env`. Демо-фикстуры в этих стеках выключены. Порядок включения, проверки и отката с сохранением SQLite описан в [инструкции выката](../../deploy/README.md#billing-включение-вкладки-сервисы).

Nginx направляет только `/api/v1/billing/*` на браузерный обработчик. В Compose billing разделяет сетевое пространство Nginx. Вход Go `BILLING_BROWSER_ADDR=127.0.0.1:8089` и обратный маршрут `BILLING_PANEL_AUTH_URL=http://127.0.0.1:8090/api/v1/auth/me` доступны внутри этого пространства. Nginx заменяет заголовок транспортного адреса своим `$remote_addr`. Go передаёт проверенный IP обратному прокси в параметре `peer`. Прокси удаляет query и вызывает панель с того же сетевого адреса, что и для обычных маршрутов, формируя X-Forwarded-For из этого IP. Панель применяет штатный `ALLOWED_IPS` с текущими настройками доверия Uvicorn. В запрос проверки попадают cookie `session_id` и сквозной request_id.

При действующей сессии admin Go вызывает внутренний обработчик под Bearer вызывающего `panel-browser`. Для POST и PUT требуется разрешённый Origin. В аудите `actor` содержит подтверждённый логин. У каждого администратора своя область ключей создания. Внутри сети Compose внутренний Bearer API доступен по `http://nginx:8088` благодаря общему сетевому пространству. На хост опубликован только существующий вход панели для браузерных запросов. При самостоятельном запуске billing браузерный вход выключен до задания `BILLING_BROWSER_ADDR`.

### Проверка через локальный HTTPS

Отдельный файл `deploy/compose.billing-test.yaml` запускает только Nginx, панель и billing с тестовыми учётными данными, локальными томами проекта и HTTPS-портом 18543 на loopback. Из корня репозитория в PowerShell с Docker Compose и OpenSSL:

```powershell
$dir = New-Item -ItemType Directory -Path (Join-Path $env:TEMP ("billing-smoke-" + [guid]::NewGuid()))
$env:BILLING_TEST_CERT = Join-Path $dir.FullName 'cert.pem'
$env:BILLING_TEST_KEY = Join-Path $dir.FullName 'key.pem'
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=localhost" -addext "subjectAltName=DNS:localhost" -keyout $env:BILLING_TEST_KEY -out $env:BILLING_TEST_CERT
$project = "billing-smoke-" + [guid]::NewGuid().ToString('N')
$compose = @('-p', $project, '-f', 'deploy/compose.billing-test.yaml')
docker compose @compose up -d nginx
$env:BILLING_TEST_ALLOWED_IPS = docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' (docker compose @compose ps -q nginx)
$env:BILLING_TEST_WRITE_CALLERS = 'panel-browser'
docker compose @compose up -d --build --wait
$url = 'https://localhost:18543'
$jar = Join-Path $dir.FullName 'cookies'
curl.exe --fail --cacert $env:BILLING_TEST_CERT -o NUL "$url/"
curl.exe --fail --cacert $env:BILLING_TEST_CERT -c $jar -d 'login=test-admin&password=example-panel-test-password' "$url/api/v1/auth/login"
$body = Join-Path $dir.FullName 'account.json'
[IO.File]::WriteAllText($body, '{"provider":"ipeye","name":"Test"}')
curl.exe --fail --cacert $env:BILLING_TEST_CERT -b $jar -H "Origin: $url" -H "Content-Type: application/json" -H "Idempotency-Key: example-smoke" --data-binary "@$body" "$url/api/v1/billing/accounts"
curl.exe --fail --cacert $env:BILLING_TEST_CERT -b $jar -i "$url/api/v1/billing/accounts"
docker compose @compose down -v
```

Ожидаются успешный вход, HTTP 201 при создании и HTTP 200 со списком и `Cache-Control: no-store` при чтении. Для проверки запрета по IP смените `BILLING_TEST_ALLOWED_IPS` на `192.0.2.1` и пересоздайте только panel до остановки проекта. Повтор чтения с действующей cookie должен вернуть 403.

## Генерация

Запустить из корня репозитория:

```powershell
Push-Location services/billing
go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../api/billing.v1.yaml
Pop-Location
Push-Location clients/go/billing
go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../../api/billing.v1.yaml
Pop-Location
```
