Оп# План встраивания камеры Redline в сервис ipeye-access

Задача: по заявкам из Битрикс24 (после проверки документов) управлять списком
номеров (Whitelist) ANPR-камеры Redline. Встраиваем в существующий Go-сервис
`ipipeye-access` (папка `Bitrix-auto/services/video-access`), переиспользуя его автомат,
хранилище, проверку документов и справочник домов.

## Архитектурная аналогия

Что уже есть для IPEYE — повторяем для камеры:

| IPEYE | Камера Redline (новое) |
|-------|------------------------|
| `actions.Provisioner` (`EnsureUser`/`DeleteUser`) | `actions.PlateRegistry` (`AddPlate`/`RemovePlate`/`ChangePlate`) |
| `ShadowProvisioner` | `ShadowPlateRegistry` |
| группа IPEYE дома (`houses.IPEYEGroup`) | камера/группа дома (`houses.CameraID`) |
| шаг `provisioning` | шаг `plating` |
| клиент IPEYE | клиент Redline API (`internal/redline`) |

## Схема потока

```mermaid
flowchart TD
    A[Заявка в Б24: добавить/удалить/сменить номер] --> B[Опрос воронки run]
    B --> C[Проверка документов: паспорт + ЕГРН]
    C --> D{Вердикт}
    D -- REVIEW --> E[Комментарий + стадия REVIEW]
    D -- PASS --> F[Определение дома и камеры]
    F --> G[Шаг plating: Add/Remove/Change номер]
    G --> H[Стадия PASS + логи]
```

## Какие файлы менять

### 1. Новый пакет `internal/redline/` — клиент камеры

Клиент REST API (см. [`docs/06_redline_api.md`](06_redline_api.md)):
- `client.go` — Digest-логин (MD5, обычный username), заголовок `X-csrftoken`,
  cookie-сессия (обязательно переиспользовать — лимит логинов ~180 c),
  `POST /API/AI/<msgType>`;
- `plates.go` — `AddPlate`, `RemovePlate`, `ChangePlate`, `GetPlate`, `ListPlates`;
- rate-limit и ретраи по образцу `internal/bitrix/client.go`;
- ошибки — типизированные (`*Error{Kind,...}`), как в `bitrix/errors.go`;
- секреты (пароль камеры, токен) не логировать — по образцу `Client.redact`.

### 2. `internal/actions/actions.go` — интерфейс действий

Добавить (рядом с `Provisioner`):

```go
// PlateRegistry — управление Whitelist камеры (ANPR).
type PlateRegistry interface {
    // AddPlate добавляет номер в группу (идемпотентно: повтор безопасен).
    AddPlate(ctx context.Context, cameraID, plate string, place int, owner string) error
    // RemovePlate удаляет номер.
    RemovePlate(ctx context.Context, cameraID, plate string) error
    // ChangePlate меняет старый номер на новый (реализация: Remove + Add).
    ChangePlate(ctx context.Context, cameraID, oldPlate, newPlate string) error
}
```

`ShadowPlateRegistry` — только логирует (маскируя номер).

### 3. `internal/store/store.go` — статусы и поля

- Добавить статус `StatusPlating Status = "plating"` в список `Statuses`.
- Заявки бывают трёх типов — хранить тип и целевой номер:
  - `plate_op` (add|remove|change) и `plate` (номер) — служебные, без ПДн.
- Уникальность/идемпотентность действий — уже даёт таблица `actions`.

### 4. `internal/service/engine.go` — автомат и зависимости

- `Deps` += `Plates actions.PlateRegistry`.
- `Options` += `Camera` (идентификатор камеры по умолчанию / поле дома).
- В `process` добавить шаг. Для парковки письмо не отправляем (см. ниже),
  поэтому шаг `emailing` пропускается:

```
new → checking → pass → plating → moving_stage (C1:WON) → done
                → review → commenting → moving_stage (C1:UC_RDQTJD) → done
```

- Уведомление жильцу делает **автоматизация Битрикс24** при переводе в `C1:WON` —
  своё письмо (`SendEmail`) не вызываем.

- Добавить `case store.StatusPlating: err = e.plate(ctx, r, dc, dir)`.
- `actionPhase`/`needsCheck` — учесть новый статус.

### 5. `internal/service/steps.go` — шаг `plating`

Новый шаг рядом с `provision`:

```go
// plate применяет операцию к Whitelist камеры дома.
func (e *Engine) plate(ctx, r, dc, dir) error {
    if err := dc.load(ctx); err != nil { return err }
    h, ok := dir.ByID(r.HouseID)
    if !ok || h.CameraID == "" { return fmt.Errorf("дом без камеры") }
    // Определяем операцию и номер (add/remove/change)
    // runAction(ctx, r, store.StatusPlating, policyIdempotent, func(actx) {...})
    return e.advance(ctx, r, store.StatusEmailing) // или сразу MovingStage
}
```

- Для парковочных заявок письмо/создание пользователя IPEYE может не требоваться —
  тогда шаг плавно переходит сразу к `moving_stage` (см. вопрос типа заявки ниже).

### 6. `internal/service/decide.go` — решение по заявке

- Расширить `decisionInput` полями: тип операции (`add/remove/change`),
  номер авто, машинное место, камера дома.
- В `decide` добавить причины: `ReasonNoPlate`, `ReasonPlateInvalid`,
  `ReasonHouseNoCamera`, `ReasonPlateOpUnknown`.
- PASS (для парковки) = документы ОК + дом найден + у дома есть камера + номер распознан.

### 7. `internal/houses/houses.go` — привязка дома к камере

Расширить `House`:

```go
CameraID string `yaml:"camera_id"`   // id камеры (хост) — аналог ipeye_group
Cameras  []string `yaml:"cameras,omitempty"` // если на дом несколько камер/въездов
```

Поиск камеры — по тому же ключу дома, что уже работает (`Find`/`Keys`).
`houses-scan` не трогаем; поле заполняет человек.

### 8. `internal/config/config.go` + `config.example.yaml`

Добавить секцию:

```yaml
cameras:
  # Камеры Redline: id → адрес и учётка. Пароли — из окружения (CAMERA_<ID>_PASSWORD).
  - id: "cam-11-100-24-18"
    host: "11.100.24.18"
    port: 80
    https: false
    group_id: 1          # Allow List
    user_env: "CAMERA_11_100_24_18_USER"
    pass_env: "CAMERA_11_100_24_18_PASSWORD"
    session_file: "data/cam-11-100-24-18.session"  # кэш сессии (cookie+token)
    rate_limit_rps: 2
    plate_color: 5       # «Прочее» по умолчанию
```

Поля `plate_op_field`, `plate_field`, `place_field` — коды UF-полей заявки
(тип операции, госномер, машинное место).

### 9. Признак парковочной заявки

Как для IPEYE (`FormTitleContains`), добавить отдельный матчер парковочных форм,
например `parking_form_title_contains: ["Заполнение CRM-формы", "парков"]` или
отдельную воронку/стадию для заявок на машинные места.

## Связь с вердиктом PASS и houses.yaml

1. `check` (без изменений) проверяет паспорт + ЕГРН, выводит вердикт.
2. `decide` (расширенный) для парковочной заявки дополнительно требует:
   дом найден **и** у дома задан `camera_id` **и** распознан номер авто.
   Тогда PASS → шаг `plating`.
3. `plating` берёт камеру из `houses.yaml` по `HouseID` заявки и вызывает
   `PlateRegistry.AddPlate/RemovePlate/ChangePlate`.
4. `moveStage` переводит сделку на `pass_stage`; при REVIEW — комментарий с кодом причины.

## Уведомление жильцу (делает Битрикс24, не сервис)

При переводе сделки в стадию **«Выполнено» `C1:WON`** в самом Битрикс24
запускается автоматизация, которая **отправляет письмо жильцу**. Поэтому:

- сервис **НЕ вызывает** `crm.activity.add` (своё письмо) — иначе будет дубль;
- `actions.CRMWriter` для парковки использует только `MoveStage` (и, при REVIEW,
  `AddTimelineComment`); `SendEmail` не применяется;
- шаг `emailing` в автомате пропускается;
- успешная операция в камере завершается шагом `moving_stage` → `C1:WON`
  (это и есть уведомление), затем `done`.
- при REVIEW — стадия `C1:UC_RDQTJD` + комментарий сотруднику (письмо не уходит).

## Идемпотентность и безопасность

- Действия — через `Engine.runAction`:
  - «добавить номер», «удалить номер» — идемпотентны → `policyIdempotent`
    (повтор после неизвестного результата допустим, т.к. Add/Remove номера — идемпотентны);
  - «смена номера» (Remove+Add) — `policyOnce` или явная компенсация, чтобы не потерять номер.
- Пароль/сессия камеры — из окружения, в логи не выводятся.
- Выгружаемые из камеры ПДн (ФИО/телефон жильцов, см. [`docs/07_field_mapping.md`](07_field_mapping.md))
  — **не выводить в консоль**; правило сервиса «ПДн не логировать» сохраняется.

## Согласовано (ответы на вопросы)

1. **Тип заявки** — по **услуге**: в Б24 заявки разделены на 3 услуги
   (добавление / удаление / смена номера). Тип операции берём из услуги заявки
   (по названию — как форма IPEYE, через матчер подстрок).
2. **Что пишем в камеру:** госномер (`Id`), **цвет всегда «Прочее» (5)**,
   телефон (`Phone`), **ФИО** (`Owner`), **машинное место**. Рекомендуемый формат:
   `Owner = "<машинное место> <ФИО>"` (совместимо с текущими данными камеры).
3. **Проверка документов:** приложенные к заявке (паспорт + ЕГРН) проверяются
   как в существующем сервисе; изменение Whitelist — только при PASS.

### Данные с живого портала (согласовано)

Воронка **«ПАРКИНГ-автооткрытие» (id=1)**, стадии `C1:*`. Тип операции — по
заполненности ПОЛЕЙ (см. [`docs/11_parking_bitrix_fields.md`](11_parking_bitrix_fields.md)):

| Код поля | Название | Роль |
|----------|----------|------|
| `UF_CRM_DEAL_1710736559720` | № автомобиля **добавить** (множ.) | новый номер (add / change) |
| `UF_CRM_DEAL_1710736531441` | № автомобиля **удалить** (множ.) | удаляемый номер (remove / старый при change) |
| `UF_CRM_DEAL_1710429743457` | № машино-места (множ.) | машинное место → `Owner` |
| `UF_CRM_DEAL_1710429800871` | Адрес паркинга (список) | выбор камеры |
| `UF_CRM_1733717724563` | ЕГРН на машино-место (файл) | **документ проверки** |

- **Документы:** для парковки достаточно **ЕГРН на машино-место**; паспорт НЕ требуется.
- **ФИО и телефон:** из **контакта сделки** (`crm.contact.get`).
- **Цвет:** всем записям — «Прочее» (5).
- `Owner` камеры = «<№ машино-места> <ФИО>».

### Осталось уточнить

- Соответствие камеры `11.100.24.18` значению «Адрес паркинга»
  (вероятно `51` = г. Нефтеюганск, мкр. 17, строение 1).
- IP остальных паркингов (`53`, `55`).
- Нужны ли для парковочных заявок письмо жильцу и пользователь IPEYE (вероятно, нет).

## Порядок реализации

1. Расширить whitelist/чтение: `discover` → коды полей парковочных заявок.
2. `internal/redline` — клиент камеры (по образцу `bitrix`), тесты на httptest-моке.
3. `PlateRegistry` + `ShadowPlateRegistry`.
4. Домены: `houses.yaml` + `camera_id`; конфиг `cameras`.
5. Автомат: статус `plating`, шаг `plate`, обновление `decide`/`store`.
6. Теневой прогон (`run --shadow`) на архиве парковочных заявок.
7. Боевой режим — расширение whitelist Б24 (при необходимости запись стадии).
8. Запуск как службы Windows, инструкция оператору.
