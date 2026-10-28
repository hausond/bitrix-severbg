# REST API камеры Redline (ANPR/LPR) — карта и протокол

Восстановлено реверсом web-интерфейса камеры `11.100.24.18` (webpackSPA 1.3.1.3)
и **подтверждено на живой системе**.

## Идентификация устройства

| Параметр | Значение |
|----------|----------|
| Модель | `RL-IP55P-VM-S.FD` |
| Прошивка | `V21.45.8.2.3.4_230721` |
| Тип | `IPC`, `manufacturer: REDLINE`, MAC `00-23-63-9F-55-4E` |
| HTTP API | `V1.0` (в запросах `version: "0.8.0"`) |
| Поддержка | `support_license_plate: true`, `support_lpd_enhance: true` |

## Протокол (подтверждено)

- **Все запросы:** `POST http(s)://<host>/API/<Endpoint>`
- **Тело:** `{"version":"0.8.0","data":{...}}`
- **Ответ:** `{"result":"success","data":{...}}` либо `{"result":"failed","error_code":"..."}`
- **Авторизация запросов после логина:** заголовок **`X-csrftoken`** (+ сессионная cookie `session`).

### Два транспорта AI

| Транспорт | Назначение |
|-----------|-----------|
| `POST /API/<Endpoint>` | системные и конфигурационные эндпоинты (`Login/*`, `Web/*`, `SystemConfig/*` …) |
| `POST /API/AI/<msgType>` | **AI-данные: списки номеров и лиц** (`PlateGroup/*`, `AddedPlates/*`, `Plates/*`, `SnapedObjects/*`, …) |

## Авторизация (HTTP Digest) — подтверждено

`POST /API/Web/Login` с HTTP-Digest:

```
WWW-Authenticate: Digest realm="device", nonce="<hex>", qop="auth", userhash="true"
```

- Алгоритм по умолчанию — **MD5** (в challenge нет `algorithm`).
- **Важно:** несмотря на `userhash="true"`, камера ожидает **обычное имя пользователя**
  (HA1 = `MD5(user:realm:password)`, `username="<admin>"`). Отправка хешированного имени
  даёт `login_failed_or_block`. Проверено эмпирически.
- Ответ 200 содержит заголовок **`X-csrftoken`** (сессионный токен) и `Set-Cookie: session=...`.
  Cookie необходимо сохранять (CookieJar) — иначе последующие запросы вернут `no_login`.
- Защита от перебора: при ошибке — `error_code: login_failed_or_block`,
  `block_remain_time: 180`. Не более ~1 попытки в 3 минуты.

> Пароль по сети передаётся в Digest-ответе (не открытым текстом).

### Необязательно: шифрование пароля (X25519)
Для смены пароля в UI используется `window.mycrypto.encodePasswordX25519`:
`Login/TransKey/Get` (`base_salt` → PBKDF2-SHA256; `base_x_public` → X25519 + HKDF-Expand(SHA-256)
+ AES-256-GCM). Для задачи управления номерами не требуется.

## Эндпоинты

### Авторизация / устройство (транспорт `/API/`)
| Endpoint | Назначение |
|----------|-----------|
| `Login/Range` | возможности входа (без авторизации) |
| `Web/Login` | логин (Digest) → `X-csrftoken` |
| `Web/Logout`, `Login/Heartbeat` | выход / поддержание сессии |
| `Login/DeviceInfo/Get` | информация об устройстве |
| `Login/ChannelInfo/Get` | каналы |

### Номера и группы (транспорт `/API/AI/`)
| msgType | Назначение | Подтверждено |
|---------|-----------|--------------|
| `PlateGroup/Get` | список групп | ✅ (3 группы, Id 1 = `Allow List`) |
| `PlateGroup/GetId`, `Add`, `Modify`, `Remove` | управление группами | — |
| `AddedPlates/GetId` | **список номеров группы** | ✅ (783 номера в группе 1) |
| `AddedPlates/GetCount` | счётчик | ✅ |
| `AddedPlates/GetById` | детали номеров по Id | — |
| `Plates/Add` | **добавить номер(а)** | ✅ (`Result:[0]` = успех) |
| `Plates/Modify`, `Plates/Remove` | изменить / удалить | ✅ (`Remove` проверен) |
| `Plates/ChangeGroup` | перенести в группу | — |
| `SnapedObjects/SearchPlate`, `GetByIndex`, `GetById` | распознанные номера (журнал) | — |

## Схема `PlateInfo` (подтверждено из UI, `remoteSetting.js`)

```json
{
  "Id": "A000AA00",
  "GrpId": 1,
  "PlateColor": 0,
  "Sex": 0,
  "CarBrand": "",
  "CarType": "",
  "Owner": "",
  "IdCode": "",
  "Job": "",
  "Phone": "",
  "Domicile": "",
  "Remark": ""
}
```

- **`Id`** — сам госномер (строка). Именно в него вводится номер в форме.
- `GrpId` — группа (`1` = `Allow List`).
- `PlateColor`: **0=Синий, 1=Зелёный, 2=Жёлтый, 3=Чёрный, 4=Белый, 5=Прочее (Other)**.
- `Sex`: 0=Мужской, 1=Женский, 2=не задано.
- Коды результата: `0` — успех, `-10` — ошибка параметров, `-2` — номер уже существует.

**Чтение деталей номера (проверено):**
```json
{"version":"0.8.0","data":{"MsgId":"","PlatesId":["A000AA00"]},"msgType":"AddedPlates/GetById"}
```
Ответ: `{"data":{"Result":0,"Count":1,"PlateInfo":[{"Id":"A000AA00","GrpId":1,"PlateColor":5, ...}]}}`

**Изменение цвета (проверено):**
```bash
py -3 scripts/redline_api.py 11.100.24.18 plate-mod -U admin -P <пароль> --num A000AA00 --group 1 --color 5
```
(`PlateColor=5` → «Прочее»; подтверждено чтением `GetById`.)

**Тело добавления:**
```json
{"version":"0.8.0","data":{"MsgId":"","PlateInfo":[{"Id":"A000AA00","GrpId":1,"PlateColor":0,"Sex":0,"CarBrand":"","CarType":"","Owner":"","IdCode":"","Job":"","Phone":"","Domicile":"","Remark":""}]}}
```

**Тело чтения группы:**
```json
{"version":"0.8.0","data":{"MsgId":"","PlateInfo":[],"GrpId":[1]},"msgType":"AddedPlates/GetId"}
```
Ответ: `{"data":{"Result":0,"Count":783,"PlatesId":["Y000XX86", ...]}}`

## Проверенные операции

| Операция | Команда | Результат |
|----------|---------|-----------|
| Логин | `login -U admin -P ***` | ✅ токен получен |
| Группы | `ai --path PlateGroup/Get` | ✅ 3 группы |
| **Полная выгрузка** | `read-all` | ✅ **783 номера** |
| Добавление | `ai --path Plates/Add …` | ✅ `Result:[0]` |
| Удаление | `ai --path Plates/Remove …` | ✅ `Result:[0]` |

## Как это решает задачи проекта

- **Проблема выгрузки «одной страницы» решена:** `read-all` (`AddedPlates/GetId`) отдаёт
  **весь** список группы за один запрос — GUI-пагинация не нужна.
- **Автодобавление номеров:** middleware по заявке из Битрикс24 вызывает `Plates/Add`.

## Инструмент

Клиент: [`scripts/redline_api.py`](../scripts/redline_api.py)

```bash
py -3 scripts/redline_api.py 11.100.24.18 login    -U admin -P <пароль>
py -3 scripts/redline_api.py 11.100.24.18 read-all -U admin -P <пароль> --group 1
py -3 scripts/redline_api.py 11.100.24.18 plate-add -U admin -P <пароль> --num A000AA00 --group 1
py -3 scripts/redline_api.py 11.100.24.18 plate-del -U admin -P <пароль> --num A000AA00 --group 1
py -3 scripts/redline_api.py 11.100.24.18 ai --path Plates/Add --data "{...}" -U admin -P <пароль>
```

Вспомогательные инструменты реверса:
- [`scripts/extract_web_api.py`](../scripts/extract_web_api.py) — карта API из web-интерфейса.
- [`scripts/grep_context.py`](../scripts/grep_context.py) — поиск по минифицированному JS.
- [`scripts/slice_text.py`](../scripts/slice_text.py) — срез фрагментов.
- [`scripts/http_fingerprint.py`](../scripts/http_fingerprint.py) — HTTP-отпечаток.
- [`scripts/fetch_asset.py`](../scripts/fetch_asset.py) — скачивание JS с распаковкой gzip.

## Безопасность

- Не хранить пароль в коде/репозитории; использовать конфиг/переменные окружения.
- Логировать все изменения whitelist (кто, когда, какой номер).
- Не публиковать камеру в интернет.
