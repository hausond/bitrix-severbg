# Существующий сервис ipeye-access (Go) — методы Битрикс24 и точка интеграции

Папка: `C:\Users\KIPSAN-IT\Desktop\Bitrix-auto\services/video-access`

## Что это

Готовый сервис на **Go**, работающий 24/7: автоматизирует выдачу жильцам доступа
к видеонаблюдению **IPEYE** по заявкам из **Битрикс24 (облако)**, с проверкой
документов (паспорт + выписка ЕГРН). Сейчас — **теневой режим** (действия только
логируются, ничего не меняется). Это прямая основа для интеграции с камерами Redline.

## Доступные методы Битрикс24 (whitelist, только чтение)

Из [`internal/bitrix/client.go`](../../../Users/KIPSAN-IT/Desktop/Bitrix-auto/services/video-access/internal/bitrix/client.go):

| Метод | Назначение | Реализация |
|-------|-----------|-----------|
| `crm.category.list` | воронки сделок | `ListCategories` |
| `crm.status.list` | стадии воронки | `ListStages` |
| `crm.item.fields` | поля сделки (в т.ч. UF) | `DealFields` |
| `crm.item.list` | список сделок (заявки) | `ListDeals`, `CountDeals` |
| `crm.contact.get` | контакт (ФИО, тел, email) | `GetContact` |
| `user.get` | сотрудник портала | `GetUser` |
| `crm.controller.item.getFile` (GET) | скачивание файлов (паспорт/ЕГРН) | `DownloadFile` |

Изменяющие методы (`*.add`, `*.update`, `*.delete`, `crm.activity.*`, `bizproc.*`,
`batch`) **запрещены** whitelist и guardTransport — защита в двух местах.

## Как устроен пайплайн (шаг `run`)

1. Опрос воронки «КЛЮЧИ, ВИДЕО, СПРАВКИ» (id=5), стадия `C5:NEW`.
2. Фильтр заявок по названию формы (`TitleMatcher`, напр. «Заполнение CRM-формы» + «IPEYE»).
3. Скачивание паспорта и ЕГРН, OCR (локальный `ocrsvc`), сверка:
   ФИО паспорта ↔ контакт ↔ правообладатели ЕГРН, адрес ЕГРН ↔ адрес заявки.
4. Определение дома (`houses.yaml`), проверка группы IPEYE, лицевого счёта, email.
5. Решение **PASS / REVIEW** (`decide.go`), причины — стабильные коды (`reasons.go`).
6. Действия (в боевом режиме): создать пользователя IPEYE, письмо жильцу,
   комментарий, перевод стадии.

Состояние каждой заявки — в SQLite (`store`), конечный автомат с идемпотентностью:
неповторяемые действия (письмо, комментарий) делаются один раз (`policyOnce`).

## Ключевые файлы

| Файл | Роль |
|------|------|
| `internal/bitrix/client.go` | HTTP-клиент: whitelist, rate limit (2 req/s), ретраи, маскирование секретов |
| `internal/bitrix/methods.go` | методы CRM (список выше) |
| `internal/bitrix/files.go` | скачивание файлов UF-полей |
| `internal/service/engine.go` | рабочий цикл (Cycle), автомат обработки |
| `internal/service/steps.go` | шаги: check, provision, sendEmail, comment, moveStage |
| `internal/service/decide.go` | решение PASS/REVIEW |
| `internal/service/reasons.go` | коды причин |
| `internal/store/store.go` | SQLite: статусы, журнал действий |
| `internal/actions/actions.go` | интерфейсы Provisioner (IPEYE) / CRMWriter + теневые реализации |
| `internal/requests/title.go` | фильтр заявок по названию |
| `internal/houses/houses.go` | справочник домов (адрес → группа IPEYE) |
| `internal/docs/*` | OCR-проверка паспорта/ЕГРН, сверка ФИО/адреса |
| `ocrsvc/server.py` | локальный OCR-сервис (Python) |
| `config.example.yaml` | конфиг: поля сделки, стадии, коды UF-полей |

## Готовые интерфейсы действий — точка расширения для камер Redline

В [`internal/actions/actions.go`](../../../Users/KIPSAN-IT/Desktop/Bitrix-auto/services/video-access/internal/actions/actions.go):

```go
// Provisioner — учётные записи IPEYE (аналогично нужен интерфейс для Whitelist камеры)
type Provisioner interface {
    EnsureUser(ctx, login, password, group string) (UserResult, error)
    DeleteUser(ctx, login string) error
}

// CRMWriter — изменения в Битрикс24
type CRMWriter interface {
    MoveStage(ctx, dealID, stageID string) error
    AddTimelineComment(ctx, dealID, text string) error
    SendEmail(ctx, m Email) error
}
```

Сейчас реализации — теневые (`ShadowProvisioner`, `ShadowCRM`) — только лог.

## Как встроить камеры Redline (аналог Provisioner)

Точно так же, как `actions.Provisioner` абстрагирует IPEYE, можно добавить
`Cameras`/`Whitelist` — интерфейс управления списком номеров:

```go
type PlateRegistry interface {
    AddPlate(ctx context.Context, plate string, place int, owner string) error
    RemovePlate(ctx context.Context, plate string) error
    ChangePlate(ctx context.Context, oldPlate, newPlate string) error  // или Remove+Add
}
```

Боевая реализация на Go будет обращаться к REST API Redline
(см. [`docs/06_redline_api.md`](06_redline_api.md)): `AI/Plates/Add|Remove|Modify`,
Digest-логин + `X-csrftoken`, cookie-сессия.

## Маппинг «поля Битрикс24 → поле камеры»

| Заявка Б24 | Поле камеры Redline | Источник в Б24 |
|------------|---------------------|----------------|
| Госномер | `PlateInfo.Id` | поле заявки «номер авто» |
| Машинное место | `PlateInfo.Owner` (префикс) | адрес/место заявки |
| ФИО жильца | `PlateInfo.Owner` | контакт сделки (`Contact.FullName`) |
| Телефон | `PlateInfo.Phone` | контакт сделки (PHONE) |
| Группа | `PlateInfo.GrpId` = 1 | всегда Allow List |
| Цвет | `PlateInfo.PlateColor` | по умолчанию «Прочее» (5) |

> Точные коды полей заявки (номер авто, машинное место) нужно уточнить у заказчика:
> в текущем сервисе адресные поля и лицевой счёт уже известны, а поля «номер авто» и
> «машинное место» — добавить.

## Условия подключения к камере — как в существующем сервисе

- IP камеры: `11.100.24.18` (доступна из офисной сети, маршрут есть).
- API: REST (Digest + X-csrftoken), проверено.
- Лимит логинов камеры → **обязательно переиспользовать сессию** (cookie+token).

## Что переиспользуем

1. Архитектуру автомата (store + runAction + идемпотентность) — для операций с камерой.
2. Интерфейсы `actions.Provisioner/CRMWriter` как образец для `PlateRegistry`.
3. Модуль `bitrix` (клиент, методы, скачивание) — для чтения заявок и контактов.
4. Маскирование ПДн и запрет утечек секретов в логи — перенести на наш код.
5. `houses.yaml` (адрес дома → идентификатор) — можно расширить полем группы/камеры дома.

## Важно по безопасности

Правила сервиса (см. `docs/engineering-standards.md`): паспорта/ЕГРН — персональные данные,
в логи не выводятся; OCR только локальный; секреты вебхука не логируются.
Наши скрипты для камеры (`redline_api.py`) должны соблюдать те же правила:
пароли камеры — из конфига, не в коде; логи — без ФИО/телефонов.
