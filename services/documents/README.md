# documents

Распознавание документов жильцов для `video-access`: паспорт РФ (модель распознавания RussianDocsOCR), текст страниц
(Tesseract или PaddleOCR) и текстовый слой PDF. Только распознавание: разбор текста ЕГРН, классификация документа и
сверка остаются в `video-access` (`docs/architecture.md`, §2 п. 1).

Контракт — [`api/documents.v1.yaml`](../../api/documents.v1.yaml); Go-клиент — `clients/go/documents`, адаптер
`video-access` — `services/video-access/internal/documentsgw` (переключатель `run --ocr legacy|documents`).

Сервис заменяет `services/video-access/ocrsvc` (тот остаётся до подшага 10.5 для A/B). Алгоритмы распознавания
перенесены без изменений: движки и их параметры, предобработка (`prep`), раскладка (`layout`), уменьшение
(`max_side`), повтор страницы Tesseract с уменьшением до 2500 px после таймаута (60 с), растеризация PDF (300 dpi,
первые 10 страниц), порядок страниц. Отличия от `ocrsvc` — только на границе API: `null` вместо пустых строк,
`application/problem+json`, Bearer, `/metrics`, DOCX.

## Эндпоинты

| Путь | Авторизация | Что делает |
|---|---|---|
| `GET /healthz` | нет | процесс жив — всегда `200` |
| `GET /readyz` | нет | включён хотя бы один движок и найден Tesseract (если включён); иначе `503` с `problems`. Модели грузятся лениво и здесь не проверяются |
| `GET /metrics` | нет | метрики Prometheus |
| `POST /v1/passport?max_side=` | Bearer | паспорт: вид документа, ФИО, MRZ |
| `POST /v1/ocr?engine=tesseract\|paddle&prep=&layout=&max_side=&pages=` | Bearer | текст страниц |
| `POST /v1/pdf/text` | Bearer | текстовый слой первых 10 страниц PDF |

Тело `POST` — сырые байты файла: JPEG, PNG, WEBP, BMP, TIFF, HEIC/HEIF, PDF или DOCX (формат — по содержимому).

```bash
curl -s http://127.0.0.1:8010/readyz
curl -s -X POST -H "Authorization: Bearer $TOKEN" --data-binary @page.png "http://127.0.0.1:8010/v1/ocr?engine=tesseract"
```

Ошибки (стандарт §6.4): `400 validation_failed` — пустое тело, файл не читается, неверный параметр, движок не включён
в этом процессе, в `pages` больше 10 номеров; поле `param` — что именно (`body` — файл, иначе имя параметра):
`video-access` по нему отличает «файл жильца не подходит» (письмо жильцу) от своей ошибки настройки (ждать сервис).
`401 unauthorized`; `413 payload_too_large` — по `Content-Length` до чтения тела, без него — при чтении; `500
internal` — в `detail` только тип исключения. Неизвестный путь — `404 route_not_found`.

## Два набора зависимостей, один код (uv)

Основной набор (RussianDocsOCR, Tesseract, PDF) и PaddleOCR несовместимы: RussianDocsOCR закрепляет `numpy==2.2.6` и
`opencv-python-headless`, PaddleX тянет `opencv-contrib-python` и другой `numpy` (оба пакета дают модуль `cv2`).
Выбрано **extras `main` и `paddle` с `[tool.uv] conflicts`** в одном `pyproject.toml` и одном `uv.lock`:

- одна блокировка — один источник истины по версиям, как требует стандарт (`pyproject.toml` + `uv.lock`); общие
  зависимости (FastAPI, Uvicorn, pydantic-settings, pypdfium2, pillow-heif) описаны один раз;
- uv сам проверяет, что наборы не ставятся вместе, а каждый разрешается в своей «ветке» блокировки;
- два lock-файла пришлось бы держать согласованными вручную (два `pyproject` или скрипты подмены).

Окружения: `.venv` — `uv sync --extra main`, `.venv-paddle` — `UV_PROJECT_ENVIRONMENT=.venv-paddle uv sync --extra
paddle`. В Docker — две цели сборки (ниже).

Версии: `russian_docs_ocr` — коммит `65c88400d5d76289d754bdcbf427eeed374ac169` (тот, что стоял в venv `ocrsvc`,
`direct_url.json`), он же закрепляет `numpy`, `onnxruntime`, `opencv-python-headless`, `pillow`, `scikit-learn`;
`pypdfium2==5.14.0`, `pillow-heif==1.8.1`, `paddleocr==3.2.0`, `paddlepaddle==3.0.0` (индекс PaddlePaddle,
`[[tool.uv.index]]`) — как в `requirements*.txt` `ocrsvc`. В наборе paddle дополнительно закреплены `paddlex`, `numpy`,
`opencv-contrib-python`, `pillow` и `protobuf` — версии рабочего `.venv-paddle` `ocrsvc` (`protobuf` 7.x с
`paddlepaddle` 3.0.0 не проверялся). Основной набор в `uv.lock` совпадает с venv `ocrsvc` пакет в пакет.
`[tool.uv] environments` — только Windows x86_64 и Linux x86_64.

## Запуск на Windows

Нужны Python 3.12, uv (`py -3.12 -m pip install --user uv`), Tesseract 5 (UB-Mannheim).

```powershell
powershell -ExecutionPolicy Bypass -File services\documents\setup.ps1 -Paddle
copy services\documents\.env.example services\documents\.env   # и задать токен
powershell -ExecutionPolicy Bypass -File services\documents\start.ps1           # :8010 — паспорт, Tesseract, PDF
powershell -ExecutionPolicy Bypass -File services\documents\start.ps1 -Paddle   # :8011 — PaddleOCR
```

`setup.ps1` ставит оба окружения, веса RussianDocsOCR (`rdocs-fetch-models` сверяет sha256 по `models.lock.json`
закреплённого коммита), `rus.traineddata` из tessdata_best (тег 4.1.0, sha256 сверяется) и DLL VC++ рядом с
onnxruntime и paddle (как `ocrsvc\setup.ps1`). `start.ps1 -Port N` — другой порт. Модели загружаются при старте в фоне
(`DOCUMENTS_WARMUP=true`): `/healthz` отвечает сразу, первый запрос ждёт модель.

Проверки: `uv run ruff format --check src tests`, `uv run ruff check src tests`, `uv run mypy src tests`, `uv run
pytest` (юнит-тесты, без Tesseract и моделей), `uv run pytest -m integration` (настоящие Tesseract и модель паспорта;
нужны `DOCUMENTS_TESSERACT_CMD`, `DOCUMENTS_TESSDATA_DIR`). Тестовые файлы — только синтетика, собираемая в тестах
(картинки PIL, PDF, DOCX); файлы документов в репозиторий не кладутся.

## Переменные окружения

Все — с префиксом `DOCUMENTS_` (pydantic-settings); `.env` в текущем каталоге читается, окружение важнее.

| Переменная | По умолчанию | Что |
|---|---|---|
| `DOCUMENTS_TOKEN_<CALLER>` | — | токен вызывающего (`VIDEO_ACCESS` → `video-access` в журнале); **без токенов сервис не стартует**; пустые и одинаковые — ошибка |
| `DOCUMENTS_ENGINES` | `passport,tesseract,pdf` | движки процесса через запятую (`paddle` — во втором процессе) |
| `DOCUMENTS_HOST`, `DOCUMENTS_PORT` | `127.0.0.1`, `8010` | адрес (в образе — `0.0.0.0`) |
| `DOCUMENTS_MAX_BODY_MB` | `40` | предел тела запроса |
| `DOCUMENTS_MAX_PAGES` | `10` | страниц PDF и картинок DOCX (не больше 10) |
| `DOCUMENTS_DOCX_MAX_UNPACKED_MB` | `100` | предел распакованного DOCX (защита от zip-бомбы) |
| `DOCUMENTS_TESSERACT_CMD`, `DOCUMENTS_TESSDATA_DIR` | `tesseract`, — | Tesseract и каталог языковых данных |
| `DOCUMENTS_TESSERACT_PSM`, `DOCUMENTS_TESSERACT_TIMEOUT` | `1`, `60` | режим сегментации; таймаут на страницу, с |
| `DOCUMENTS_PREP` | `basic` | предобработка Tesseract, если запрос не задал `prep` |
| `DOCUMENTS_WARMUP` | `false` | загрузить модели при старте (в фоне) |
| `DOCUMENTS_PADDLE_DET_MODEL`, `_MKLDNN`, `_CPU_THREADS` | `PP-OCRv5_mobile_det`, `true`, `4` | PaddleOCR (бывшие `PADDLE_DET_MODEL`, `PADDLE_MKLDNN`, `PADDLE_CPU_THREADS`) |
| `DOCUMENTS_LOG_LEVEL` | `INFO` | уровень журнала |

## Устройство

```
src/documents/
  main.py          приложение FastAPI, обработчики ошибок, запуск Uvicorn
  config.py        Settings (pydantic-settings), токены DOCUMENTS_TOKEN_<CALLER>
  jsonlog.py       JSON-журнал в stdout, без трассировок
  recognition.py   Recognizer: включённые движки, ленивые модели, блокировки, замеры
  api/             маршруты, схемы ответов, problem+json, Bearer, X-Request-ID, middleware, метрики
  domain/          без I/O: результаты, параметры, сборка строк (Tesseract TSV, PaddleOCR)
  adapters/        картинки, pdfium, DOCX, предобработка, Tesseract, PaddleOCR, RussianDocsOCR
```

- **Один процесс Uvicorn, распознавание — в пуле потоков** (`run_in_threadpool`). У каждого движка своя блокировка
  (модели не считаются потокобезопасными): вызовы одного движка идут по очереди, разных — параллельно. pdfium не
  потокобезопасен на уровне процесса — все обращения к нему (растеризация и текстовый слой) под одной блокировкой.
  Чтение файла идёт вне блокировки движка. `/healthz`, `/readyz`, `/metrics` отвечают из цикла событий и во время
  распознавания (проверено тестом `tests/test_server.py` на настоящем Uvicorn: открытое keep-alive соединение и
  полуотправленный запрос не мешают; у старого однопоточного `http.server` вкладка браузера вешала сервис).
- **Файлы — только в памяти.** Tesseract получает PNG страницы через stdin и отдаёт текст в stdout — временных файлов
  нет ни у одного движка, поэтому каталога для них в конфиге нет. В контейнере `/tmp` — `tmpfs` (compose, 10.8).
- **Журнал:** JSON в stdout — `time`, `level`, `msg`, `service`, `version`, `request_id`, `method`, путь без query,
  `status`, `duration_ms`, `caller`. Тела, тексты, ФИО и имена файлов не пишутся никогда; исключение — только тип
  (`error_type`), трассировки не выводятся даже для необработанных исключений (`sys.excepthook`,
  `threading.excepthook`). Журнал доступа Uvicorn выключен (в нём query).
- **Метрики:** `documents_http_requests_total{path,status}` (путь — только известные маршруты, иначе `other`),
  `documents_recognition_duration_seconds{engine}` (с чтением файла).
- **X-Request-ID:** входящий UUID принимается, иначе создаётся UUIDv7; возвращается в ответе и пишется в журнал и
  в `request_id` ошибок.

### DOCX

Картинки `word/media` извлекаются в памяти (`zipfile`); каждая растровая картинка (PNG, JPEG, BMP, TIFF, GIF, WEBP) —
страница, не больше 10, `pages` выбирает их по номеру. **Порядок — как в документе:** по ссылкам `r:embed`/`r:id`
из `word/document.xml` через `word/_rels/document.xml.rels`, затем остальные картинки `word/media` (например, только
из колонтитулов) — по имени с учётом чисел (`image2` раньше `image10`). Порядок по имени у Word не всегда совпадает с
порядком в документе (картинки, вставленные позже, получают большие номера). XML разбирается регулярными выражениями,
не парсером, — нет риска атак на XML-парсер. Векторные EMF/WMF/SVG пропускаются; нет растровых картинок — `400`.
Защита от zip-бомбы: до распаковки суммируются объявленные размеры `document.xml`, связей и выбранных картинок
(больше `DOCUMENTS_DOCX_MAX_UNPACKED_MB` — `400`), чтение каждого файла `zipfile` ограничивает его объявленным
размером; от «пиксельной бомбы» внутри картинки защищает предел Pillow (`MAX_IMAGE_PIXELS`), как и для обычных
картинок. **`video-access` DOCX пока не отправляет** (формат по-прежнему `passport_file_unsupported` /
`egrn_file_unsupported`): включение изменит решения и делается отдельным шагом.

## Docker

Две цели одного `Dockerfile` (контекст — каталог сервиса; `.dockerignore` пропускает только `pyproject.toml`,
`uv.lock`, `README.md`, `src/`):

```bash
docker build --target main   -t documents:main   services/documents   # :8010, passport,tesseract,pdf
docker build --target paddle -t documents:paddle services/documents   # :8011, paddle
```

- Выбраны **две цели сборки**, а не два набора в одном образе: наборы конфликтуют по `cv2`/`numpy` и в одном
  окружении не живут, два окружения в одном образе — лишние сотни мегабайт (venv paddle на Windows — 0,66 ГБ, без
  моделей) у основного контейнера, а
  архитектура требует отдельный контейнер для PaddleOCR. Общие слои (`deps`, `runtime`) у целей одни.
- База — `python:3.12.14-slim-trixie` (Debian 13), uv — `ghcr.io/astral-sh/uv:0.13.6`; `uv sync --frozen` по `uv.lock`;
  многоэтапная сборка, процесс — пользователь `documents` (10001), `HEALTHCHECK` на `/healthz`, секретов в образе нет.
- Модели — при сборке: веса RussianDocsOCR (`rdocs-fetch-models`, sha256 из `models.lock.json` закреплённого
  коммита), `rus.traineddata` (`ADD --checksum=sha256:…` с закреплённого коммита tessdata_best), модели PaddleOCR
  (загрузка теми же именами в `/opt/paddlex`; их хостинг PaddleX контрольных сумм не публикует — закреплены имена
  моделей и версия `paddlex`). При старте сеть не нужна.
- **Tesseract в образе — 5.5.0 из Debian trixie, на Windows — 5.4 (UB-Mannheim).** `rus` — один и тот же файл
  tessdata_best, `eng`/`osd` — из пакетов Debian (`tesseract-ocr-eng`/`-osd` 4.1.0).
- **Известные отличия от Windows** (10.8a, прогон по архиву без кэша, 120 заявок, сравнение с эталоном 10.0a):
  status, verdict, route, form_id и шаги совпали у всех 120; у 9 заявок отличается набор причин, у 4 из них — дом.
  Все отличия — в причинах из распознанного текста выписки ЕГРН (`egrn_owners_not_found` появляется у 5,
  меняются `egrn_address_*`, `owner_*` и дом по адресу выписки); причины по паспорту совпали. Запросов к паспорту,
  Tesseract и слою PDF столько же (50/54/44), а к запасному PaddleOCR — 38 вместо 18: в контейнере Tesseract
  чаще не находит в выписке адрес или правообладателей, и решение строится по тексту PaddleOCR. Версия Tesseract
  причиной не является: образ на bookworm (Tesseract 5.3) дал те же решения, что и на trixie (5.5), — разница
  пустая. Не проверено, что именно отличает Linux от Windows (`eng`/`osd` из пакетов Debian, сборки библиотек
  изображений под Linux); маршрут заявок от этого не меняется, но набор причин в контейнере сверять с
  выгрузкой контейнера, а не с эталоном Windows.
- Образы собраны на эталонном ПК (10.8a, `deploy/compose.yaml`): `main` — 1,76 ГБ, `paddle` — 2,29 ГБ. Память
  `main`: в простое 1,3–2,8 ГБ, за прогон по архиву занимает почти весь предел (3,9 из 4 ГБ, без OOM); `paddle` —
  0,25–1,3 ГБ.
- Проект ставится в venv **не в editable-режиме** (`uv sync --no-editable`): в итоговый образ копируется только
  `.venv`, а editable-установка ссылалась бы на `/app/src` стадии сборки (`No module named 'documents'`).
- Стадия `build-paddle` при загрузке моделей импортирует `cv2` и paddle — в ней ставятся те же `libgl1`,
  `libglib2.0-0t64` (имя пакета в trixie), `libgomp1`, что в итоговом образе (иначе
  `libGL.so.1: cannot open shared object file`).
- Модели PaddleOCR скачиваются с CDN HuggingFace; 2026-11-02 загрузчик трижды получал ошибку запроса и повторял —
  сборка цели `paddle` заняла около 15 минут вместо обычных нескольких.

## Генерация Go-клиента

```bash
cd clients/go/documents && go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.5.0 -config oapi-codegen.yaml ../../../api/documents.v1.yaml
```

Предупреждение «OpenAPI 3.1 is not yet supported» ожидаемо. Клиент требует `github.com/oapi-codegen/runtime` v1.2.0.

## Подводные камни

- PaddleX 3.2 при создании модели по имени проверяет доступность хостингов моделей (HEAD с таймаутом 1 с) и падает,
  если ни один не ответил, — даже когда модели уже скачаны (`PADDLE_PDX_DISABLE_MODEL_SOURCE_CHECK` в этой версии не
  работает). Сервис передаёт скачанные модели каталогом из кэша PaddleX (`PADDLE_PDX_CACHE_HOME` или `~/.paddlex`,
  `official_models/<имя>`) — тогда сеть при старте не нужна; файлы моделей те же. У `ocrsvc` этой защиты нет: без
  сети или при медленном ответе хостингов его PaddleOCR не стартует (2026-10-29 так упал первый запуск `documents`
  до исправления).
- onnxruntime 1.21 на Windows не грузится со старым VC++ runtime, paddle не находит `vcomp140.dll` — `setup.ps1`
  кладёт DLL из колеса scikit-learn рядом (без прав администратора).
- Нечисловые оценки качества паспорта (NaN, ∞) отдаются как `null`: JSON их не допускает (у `ocrsvc` такой ответ
  сломал бы разбор у клиента).
