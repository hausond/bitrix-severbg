# 16. Домофония Beward: API базы лиц

Дата: 2026-10-28. Панель-эталон: **11.100.10.127** (Белый яр, Единство 10, 2 подъезд),
модель DKS20211, прошивка 5.4.3.8.4, авторизация HTTP Basic.

## Работающие операции (CGI `/cgi-bin/facedb_cgi`)

| action | URL | Результат |
|--------|-----|-----------|
| `list` | `?action=list&skip=0&count=200` | TSV: id, listtype, name, gender, regtime, birthdate, idnumber, phone, address |
| `getface` | `?action=getface&id=N` | JPEG-фото лица |
| `upload` | POST multipart `?action=upload` (поле `filename`) | `OK` — грузит фото во временный буфер |
| `add` | `?action=add&listtype=0&name=..&gender=0&birthdate=..&idnumber=..&phone=..&address=..` | `id=N\ntotal=M` |
| `edit` | `?action=edit&id=N&...` (+`&newpic=on` если меняли фото) | `OK` |
| `remove` | `?action=remove&id=N` | `OK` |
| `export` | `?action=export` | бинарный экспорт базы лиц |

## Ключевое условие записи

**Панель принимает запись только при наличии реального JPEG-фото с лицом.**

Порядок обязателен: **сначала `upload` фото, затем `add`**. Если фото не загружено,
`add` возвращает `400 Request failed:Param error`.

Синтетические/заведомо невалидные изображения (например, сплошной 1×1 JPEG)
панель **отклоняет** на шаге `upload` — тоже `400 Param error`. Поэтому для тестов
и проверок нужно использовать реальный снимок лица.

Проверено на живой панели (фото снято с самой панели, `getface&id=2`):

```
getface id=2            -> 200, 5412 байт, JPEG
upload (multipart)      -> 200 OK
add                     -> 200 id=184 total=145
edit                    -> 200 OK
remove                  -> 200 OK  (лицо исчезает из list)
```

## Реализация

Модуль [`panel/intercom/faces.py`](../../panel/intercom/faces.py):

- `list_faces`, `get_face_photo` — чтение;
- `upload_photo(host,user,pwd,img_bytes)` — загрузка фото (multipart);
- `add_face(..., photo_path="", photo_bytes=b"", ...)` — upload + add
  (фото обязательно; проверяется сигнатура JPEG `FF D8`);
- `edit_face(...)` — смена данных/фото по id (`newpic=on`);
- `remove_face(...)` — удаление по id;
- `list_all`, `search_by_name` — по всем 30 панелям.

Панель управления:

- `POST /api/intercom/faces-add` — принимает multipart-файл (поле `photo`)
  либо путь `photo` на сервере; параметры `id`, `name`, `target=one|all`,
  `gender`, `phone`, `address`. Handler читает файл
  [`_read_uploaded_photo()`](../../panel/src/panel/api/routes/).
- `POST /api/intercom/faces-set-photo` — замена фото лица по id.
- `POST /api/intercom/faces-remove` — удаление по id.
- `POST /api/intercom/faces-remove-name` — удаление всех лиц по ФИО со всех панелей.
- `GET /api/intercom/face-photo?id=<панель>&face_id=<N>` — прокси JPEG для превью.

## Отчёты по лицам (сверка «кто уволился»)

- `GET /api/intercom/faces-report?id=<панель>[&photos=0|1][&download=1]` — HTML-отчёт
  по одной панели: таблица со всеми лицами (фото, ID, ФИО, телефон, адрес,
  дата регистрации). Фото встроены как `data:image/jpeg` — файл автономный,
  удобно распечатать/сохранить. `download=1` отдаёт файл на скачивание.
- `GET /api/intercom/faces-reports` — сводка по всем 30 панелям: сколько лиц и
  ссылки на отчёты.

Реализация — [`faces_report()`](../../panel/src/panel/api/routes/) и
[`faces_report_index()`](../../panel/src/panel/api/routes/). В интерфейсе (вкладка «Доступ лиц»)
блок «📄 Отчёты по домофонам»: выбор панели, «Открыть отчёт», «Скачать отчёт (HTML)»
и «Сводка по всем панелям».

Проверено: отчёт по панели 11.100.10.127 — 144 встроенных фото, 145 строк;
сводка — 36 строк.

Интерфейс (вкладка «Доступ лиц»):

- «Добавить лицо» — выбор файла JPEG (обязательно), на одну панель или на **все**
  домофоны (сотрудники); загрузка идёт multipart-ом;
- «Найти и удалить по ФИО» — поиск по всем панелям и удаление «уволившегося»;
- «База лиц панели» — просмотр лиц (миниатюра фото, ФИО, телефон, адрес, регистрация),
  клик по миниатюре — полноразмерное фото, удаление по строке.

## Автодобавление по заявкам Битрикс

[`panel/intercom/autoadd.py`](../../panel/intercom/autoadd.py) читает заявки воронок
ДОМОФОНИЯ, берёт ФИО из контакта и фото из поля «Фото в анфас»
(`UF_CRM_DEAL_1710924284791`), скачивает его и вызывает `faces.add_face(photo_path=...)`.
С учётом рабочего `upload+add` цепочка добавления лица по заявке теперь проходит.
