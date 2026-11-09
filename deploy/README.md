# deploy — Docker-сборка полного стека (шаги 10.8a–10.8b)

`bitrix-gateway`, `ipeye-gateway`, `documents` (цели `main` и `paddle`), `video-access`, `redline-gateway`, `parking`, `panel`, `pc-admin`, `nginx`; на эталоне ещё Portainer.
Сборка для разработки и проверки (шаги 10.8a–10.8b), весь стек — в теневом режиме. Боевой сервер — шаг 12
(`docs/architecture.md`, раздел 9).

| Файл | Что |
|---|---|
| `compose.yaml` | общий: сервисы, тома `/data`, логи `json-file` с ротацией, healthcheck, `depends_on` по готовности, `mem_limit`/`cpus` |
| `compose.dev.yaml` | черновик (`bitrix-auto-stage`): порты 81xx на `127.0.0.1`, принудительно теневой режим, без файла роли |
| `compose.ref.yaml` | эталон (`bitrix-auto-ref`): порты на `127.0.0.1`, файл роли только на чтение, Portainer |
| `deploy-role.dev` | заглушка роли (`dev`) — монтируется на эталоне, пока нет настоящего файла роли |
| `.env.example` | переменные подстановки compose и справка по `services/*/.env` |
| `local-files.txt` | файлы вне git, без которых стек не запустится (секреты, конфиги) |
| `sync-local-files.ps1` | перенос файлов из `local-files.txt` на удалённую машину |
| `sync-stage.ps1` | перенос рабочей копии в черновик |
| `release.ps1` | выкат эталона по тегу и откат |
| `remote.ps1` | общие функции скриптов (ssh, список локальных файлов) |

Скрипты — для Windows PowerShell 5.1 (`powershell -ExecutionPolicy Bypass -File deploy/<скрипт>.ps1`),
запускаются на компьютере разработчика и работают с удалённой машиной по ssh (вход по ключу). Файлы `.ps1`
сохранены в UTF-8 с BOM: без BOM PowerShell 5.1 читает их в кодировке ANSI и ломает русские строки.

## Две папки на эталонном ПК

Эталонный ПК — `KIPSAN-IT@11.100.0.171` (Windows 11, Docker Desktop). Под профилем пользователя:

```
C:\Users\KIPSAN-IT\
├── bitrix-auto\         эталон: git-клон, только checkout по тегу; руками не правится
│                        проект compose bitrix-auto-ref = compose.yaml + compose.ref.yaml
└── bitrix-auto-stage\   черновик: копия рабочей копии разработчика (sync-stage.ps1) для отладки
                         проект compose bitrix-auto-stage = compose.yaml + compose.dev.yaml
C:\ProgramData\bitrix-auto\
├── mingit\              портативный git (MinGit, sha256 сверен с релизом Git for Windows); не в PATH системы
├── ssh\                 ключ GitHub только на чтение (deploy key) и known_hosts github.com; права — только у пользователя
├── deploy-role          файл роли машины (reference) — создаёт владелец; пока его нет, роль dev
└── releases.log         журнал выкатов: время, было, стало
```

Права на `C:\ProgramData\bitrix-auto`: полный доступ — SYSTEM, Администраторы и пользователь, остальным —
только чтение (никто не подложит файл роли). Файлы из `local-files.txt` в обеих папках — только у пользователя.

## Порты (только 127.0.0.1)

| Сервис | Эталон | Черновик | В контейнере |
|---|---|---|---|
| nginx (One Dashboard HTTPS) | 8443 | 8543 | 8443 |
| video-access | 8082 | 8182 | 8082 |
| bitrix-gateway | 8083 | 8183 | 8080 |
| ipeye-gateway | 8084 | 8184 | 8080 |
| documents | 8010 | 8110 | 8010 |
| documents-paddle | 8011 | 8111 | 8011 |
| pc-admin | 8087 | 8187 | 8087 |
| redline-gateway | — | 8186 | 8086 |
| parking | — | 8181 | 8081 |
| panel | — | 8180 | 8080 |
| Portainer | 9443 | — | 9443 |

На эталонном ПК заняты чужими процессами: **8080** (боевая панель парковок), **8050** (Aspia), **8100**
(Bolid Orion2). Их не занимать; `panel` в 10.8b проксируется через nginx (8443/8543). Между сервисами — сеть проекта по именам
(`http://bitrix-gateway:8080`, `http://parking:8081` и т. д.), опубликованные порты — только для проверок с самой машины и туннеля.

## Секреты и локальные файлы

Секреты — в `services/<сервис>/.env` (как при локальном запуске), compose подключает их через `env_file`:
каждый контейнер видит только свои. Адреса, порты, пути к базам и режимы в контейнере задаёт `environment`
в compose — он важнее `.env`, поэтому локальные значения вроде `127.0.0.1:8083` на контейнер не влияют.
`config.yaml` и `houses.yaml` video-access монтируются в `/app` только на чтение.

```powershell
powershell -ExecutionPolicy Bypass -File deploy/sync-local-files.ps1 -Target stage   # или -Target ref
```

Скрипт копирует файлы по scp, печатает только пути и размеры и оставляет на каждом файле права только у
пользователя удалённой машины. Обязательные файлы, которых нет локально, — ошибка; необязательные (`?` в
списке) пропускаются.

## Черновик: синхронизация, сборка, остановка

```powershell
powershell -ExecutionPolicy Bypass -File deploy/sync-stage.ps1
powershell -ExecutionPolicy Bypass -File deploy/sync-local-files.ps1 -Target stage
```

`sync-stage.ps1` берёт `git ls-files -co --exclude-standard` (без `.git`, `out/`, `data/`, `bin/`), переносит
архивом tar по scp и удаляет в черновике файлы прошлой синхронизации, которых больше нет. На удалённой машине:

```powershell
cd $env:USERPROFILE\bitrix-auto-stage
docker compose -p bitrix-auto-stage -f deploy/compose.yaml -f deploy/compose.dev.yaml up -d --build --wait
docker compose -p bitrix-auto-stage -f deploy/compose.yaml -f deploy/compose.dev.yaml ps
docker compose -p bitrix-auto-stage down        # тома остаются
```

Теневой режим черновика задан в `compose.dev.yaml` и через `.env` не переопределяется: у bitrix-gateway —
политика из репозитория (`policy.example.yaml`, `write_mode: off` у всех) и `BITRIX_GW_TEST_OBJECTS=off`, у
ipeye-gateway — `IPEYE_GW_WRITE_MODE=off` и пустые тестовые логины, video-access запускается с `--shadow`.
Файл роли не монтируется — роль `dev`. Два стека с распознаванием тяжёлые: после проверки черновик
останавливать.

## Эталон: выкат и откат

Теги ставит владелец репозитория после коммитов, схема — `ref-ГГГГММДД-N` (например, `ref-20261103-1`).

```powershell
powershell -ExecutionPolicy Bypass -File deploy/release.ps1 ref-20261103-1
```

`release.ps1` на удалённой машине: клонирует репозиторий при первом запуске, делает `git fetch --tags`,
останавливается, если в эталоне изменены отслеживаемые файлы, переключается на тег (detached HEAD), проверяет
обязательные файлы из `local-files.txt`, выполняет
`docker compose -p bitrix-auto-ref -f deploy/compose.yaml -f deploy/compose.ref.yaml up -d --build --wait`
и показывает таблицу контейнеров и `GET /v1/status` video-access (режим и роль; запрос делается изнутри
контейнера, токен панели наружу не выходит). Выкат пишется в `%ProgramData%\bitrix-auto\releases.log`.

**Откат** — тот же скрипт с предыдущим тегом (предыдущий выкат — последняя строка `releases.log`). Тома
(`/data`) при откате не трогаются; новая миграция базы video-access, применённая новым тегом, при откате не
отменяется — перед выкатом с миграцией нужна копия тома.

Полный хеш коммита вместо тега — только для проверки выката до появления тегов.

Первый выкат: `release.ps1` (клон; остановится на проверке локальных файлов) →
`sync-local-files.ps1 -Target ref` → `release.ps1` ещё раз.

git на эталоне — `%ProgramData%\bitrix-auto\mingit\cmd\git.exe`, ключ — через `GIT_SSH_COMMAND` (без
`git config` и без `~/.ssh`); адрес репозитория — `ssh://github.com/hausond/bitrix-severbg.git`, пользователь
`git` задаётся опцией ssh.

### Роль машины

`compose.ref.yaml` монтирует файл роли в `/etc/bitrix-auto/deploy-role` только на чтение. `release.ps1`
передаёт `%ProgramData%\bitrix-auto\deploy-role`, если это файл, иначе `deploy/deploy-role.dev` — так Docker не
создаёт каталог на месте отсутствующего файла, а сервисы честно видят роль `dev`. Файл роли создаёт владелец
(одно слово `reference`); после этого — выкат тем же тегом.

## Portainer через туннель

Один экземпляр — в проекте эталона, порт только `127.0.0.1:9443` удалённой машины. С компьютера разработчика:

```bash
ssh -N -L 9443:127.0.0.1:9443 KIPSAN-IT@11.100.0.171
```

и в браузере `https://localhost:9443` (сертификат самоподписанный). Пароль администратора задаётся при
первом входе; если за 5 минут после старта его не задали, Portainer блокирует настройку — перезапустить
только его: `docker compose -p bitrix-auto-ref -f deploy/compose.yaml -f deploy/compose.ref.yaml restart portainer`.
Portainer видит переменные окружения всех контейнеров (доступ к нему — доступ ко всем секретам); стеки в нём
не правятся — источник истины `deploy/compose.yaml`.

## Ресурсы

`mem_limit`/`cpus`: `documents` — 4 ГБ, `documents-paddle` — 3 ГБ, у обоих 2 CPU; остальные — по замеру
(раздел «Замеры» ниже). На эталонном ПК 31 ГБ RAM и 16 потоков; ВМ Docker Desktop без `.wslconfig` берёт до
половины памяти.
Рядом работают боевые процессы (панель парковок, Bolid Orion2, Aspia): оба стека сразу держать только на
время проверки.

## Замеры (10.8a, черновик на эталонном ПК)

Сборка с нуля — около 20 минут (дольше всех — `documents-paddle`); кэш сборки — 17–21 ГБ.
Образы: `documents` (main) 1,76 ГБ, `documents-paddle` 2,29 ГБ (trixie), `video-access` 49 МБ, шлюзы — по 28 МБ.

| Контейнер | В простое | Пик за прогон по архиву (120 заявок) | Лимит |
|---|---|---|---|
| documents | 1,3–2,8 ГиБ | 3,0 ГиБ при пределе 3 ГБ; 3,9 ГиБ при пределе 4 ГБ (занимает почти весь предел, без OOM), 2 CPU | 4 ГБ, 2 CPU |
| documents-paddle | 0,25–1,3 ГиБ | 1,3 ГиБ, 2 CPU | 3 ГБ, 2 CPU |
| video-access | 8–10 МиБ | 59 МиБ, < 1 % CPU | 256 МБ, 0,5 CPU |
| bitrix-gateway | 18–20 МиБ | 67 МиБ | 256 МБ, 0,5 CPU |
| ipeye-gateway | 3–18 МиБ | 21 МиБ | 128 МБ, 0,5 CPU |

После сборок ВМ Docker держит около 9 ГБ памяти хоста (внутри ВМ ~3 ГБ занято, ~6 ГБ — кэш); свободной памяти на
эталонном ПК во время прогона было 3,4–6 ГБ.

Прогон по архиву в контейнере (как в 10.5a, без кэша распознавания, `config-baseline.yaml`) — 28 минут:

```powershell
cd $env:USERPROFILE\bitrix-auto-stage
$c = '-p','bitrix-auto-stage','-f','deploy/compose.yaml','-f','deploy/compose.dev.yaml'
docker compose @c stop video-access    # чтобы распознавание не шло параллельно с демоном
docker compose @c run --rm --no-deps -T -v "$PWD\out\ab-108:/ab" --entrypoint video-access video-access `
  --shadow --once --stage C5:WON --stage C5:FINAL_INVOICE --db /data/ab-108/run.db --http off `
  --config /ab/config-baseline.yaml --log-file /data/ab-108/run.log
docker compose @c run --rm --no-deps -T -v "$PWD\out\ab-108:/ab" --entrypoint video-access-tools video-access `
  decisions export --db /data/ab-108/run.db --out /ab/decisions-docker.csv --config /ab/config-baseline.yaml
docker compose @c start video-access
```

Разовый контейнер прогона в `docker ps` помечен unhealthy — у него `--http off`, healthcheck образа ему не
нужен.

Итог 2026-11-02 (`decisions diff` с `out/baseline/decisions-pre-refactor.csv`): 120 из 120 общих; `status`,
`verdict`, `route`, `form_id`, `steps` совпали у всех; `reasons` отличаются у 9, `house_id` — у 4. Все отличия —
в причинах из распознанного текста выписки ЕГРН (правообладатели, адрес, дом по адресу выписки); причины по
паспорту совпали. Запросов к паспорту, Tesseract и слою PDF столько же, сколько на Windows (50/54/44), к запасному
PaddleOCR — 38 вместо 18: в контейнере Tesseract чаще не находит адрес или правообладателей, и решение строится
по тексту PaddleOCR. Образы `documents` на bookworm (Tesseract 5.3) и на trixie (5.5) дали одинаковые решения
(разница между ними пустая) — версия Tesseract причиной не является; в Dockerfile оставлен trixie. Известные
отличия описаны в README `documents`.

## Подводные камни

- Docker Desktop работает, пока пользователь эталонного ПК вошёл в систему (автозапуск при входе); из
  ssh-сессии он не запускается, но запущенный движок из неё виден.
- OpenSSH на Windows: оболочка по умолчанию — cmd, длина команды до 8191 символа; скрипт через stdin иногда
  не дочитывается — скрипты передают команды `powershell -EncodedCommand`. Вывод — в кодировке консоли (cp866).
- git на эталоне ходит в GitHub через `ssh.exe` из MinGit (`mingit\usr\bin`): с `ssh.exe` Windows (OpenSSH 9.5)
  вход проходит, но обмен данными с git в неинтерактивной ssh-сессии зависает.
- `docker compose` с BuildKit берёт `services/<сервис>/Dockerfile.dockerignore` (контекст Go-сервисов — корень
  репозитория); у `documents` контекст — каталог сервиса.
- Набор причин в контейнере отличается от Windows у 9 из 120 заявок архива (только причины по тексту ЕГРН,
  маршрут тот же) — сверять с выгрузкой из контейнера, а не с эталоном Windows (README `documents`).
- Модели PaddleOCR при сборке скачиваются с CDN HuggingFace; при его сбоях сборка цели `paddle` идёт дольше.

## pc-admin: служебный ключ SSH (боевой режим)

В боевом выкате (`release.ps1 … -Prod`) `pc-admin` работает с `PC_ADMIN_WRITE_MODE=all` и
`PC_ADMIN_AUTO_INSTALL_KEY=true`: при добавлении машины (вручную или импортом CSV) сервис по паролю
(`PC_ADMIN_SSH_PASSWORD` в `services/pc-admin/.env`) кладёт на неё свой публичный ключ, проверяет вход по ключу и
дальше ходит на машину только по ключу. Машины с `read_only` ключ не получают. Приватный ключ — файл на эталоне
`%ProgramData%\bitrix-auto\pc-admin\service_key` (вне git и образа, права только у пользователя); без файла боевой
выкат останавливается. Создаётся один раз (образ `pc-admin` уже собран релизом):

```powershell
$d = Join-Path $env:ProgramData 'bitrix-auto\pc-admin'; New-Item -ItemType Directory -Force $d | Out-Null
docker run --rm --entrypoint /usr/local/bin/pc-admin -v "${d}:/out" bitrix-auto-ref-pc-admin:latest ssh-keygen -out /out/service_key
icacls "$d\service_key" /inheritance:r /grant:r "$env:COMPUTERNAME\$env:USERNAME:F"
```

Публичную часть печатает команда (она же — `GET /v1/ssh/public-key` у `pc-admin`). Ротация ключа — открытый вопрос ADR 0002.

### pc-admin: автоопрос машин (шаг 10.15)

В боевом выкате (`-Prod`, `compose.prod.yaml`) автоопрос включён: `PC_ADMIN_POLL_ENABLED=true`, состояние — раз в
10 минут, порты — раз в 6 часов, список ПО — раз в 24 часа, брандмауэр не опрашивается (`0`), не больше 3 машин
одновременно, недоступная машина опрашивается всё реже (до раза в час). Без `-Prod` (тень, dev) автоопрос выключен
(`PC_ADMIN_POLL_ENABLED` по умолчанию `false`). Автоопрос только читает: режим записи ему не нужен и им не
ограничивается. Рабочий выключатель — кнопка «Приостановить автоопрос» на вкладке «Машины» панели (хранится в базе
pc-admin, переживает перезапуск); отключить совсем — `PC_ADMIN_POLL_ENABLED=false` и перевыкат.

**Что произойдёт при первом запуске на эталоне** (оценка по правилам расписания, не измерена на парке):
- у каждой машины реестра ни разу не было автоопроса, но для опрошенных вручную время берётся из сохранённых
  снимков: повторно такие машины сразу не опрашиваются, пока не пройдёт интервал;
- первый опрос состояния каждой машины — с разбросом до минуты (десятая доля интервала), не больше 3 машин сразу:
  при 100 машинах и ~3 секундах на опрос — порядка 2–3 минут сети в фоне; порты и список ПО — по одному виду
  на машину за тик (30 секунд), остальное «догоняется» на следующих тиках: все тяжёлые снимки у 100 машин
  появятся за 10–20 минут. Тяжёлые виды опрашиваются только у машин, ответивших по состоянию;
- **машины, на которые не подходит пароль** (нет служебного ключа, нет своего пароля, эталонный пароль не
  принят), получат ровно одну попытку входа и будут остановлены (`ssh_auth_failed`): повторные неверные пароли могут
  заблокировать учётную запись на машине. Такая попытка — столько же, сколько при ручном «Опросить все»; в списке
  машин это бейдж «автоопрос остановлен: пароль не принят»; возобновление — смена пароля машины, установка ключа или
  ручной опрос после исправления входа. Сколько машин окажется в паузе, заранее неизвестно: по списку «Машины» после
  первых 10–15 минут;
- оффлайн-машины (выключены) опрашиваются реже: паузы 10, 20, 40, 60 минут, дальше раз в час;
- один слот SSH из 5 всегда остаётся ручным действиям; нагрузка на `pc-admin` — три параллельных SSH-сеанса, на
  каждую машину — один вход в 10 минут (состояние) плюс редкие тяжёлые опросы.

Отследить: `GET /v1/info` → `polling` (интервалы, `paused_machines`, `last_tick_at`), метрики `pc_admin_poll_*`.

### pc-admin: ключ шифрования паролей машин

Пароль машины (поле `password`) нужен только до установки служебного ключа и хранится в базе шифрованным
(AES-256-GCM); после успешной установки ключа и проверочного входа по ключу он стирается. Ключ шифрования —
файл на эталоне `%ProgramData%\bitrix-auto\pc-admin\secret_key` (32 байта в base64; вне git и образа, права только
у пользователя). Боевой выкат (`-Prod`) без этого файла останавливается. Создаётся один раз, **до** первого выката
с шифрованием:

```powershell
$d = Join-Path $env:ProgramData 'bitrix-auto\pc-admin'; New-Item -ItemType Directory -Force $d | Out-Null
docker run --rm --entrypoint /usr/local/bin/pc-admin -v "${d}:/out" bitrix-auto-ref-pc-admin:latest secret-keygen -out /out/secret_key
icacls "$d\secret_key" /inheritance:r /grant:r "$env:COMPUTERNAME\$env:USERNAME:F"
```

Сохраните копию файла отдельно от базы и её бэкапов (например, в менеджере паролей): без ключа шифрованные пароли
не восстановить — их придётся задать заново, а машины с установленным ключом от этого не страдают. При первом
старте с ключом старые пароли открытым текстом шифруются сами (в журнале — число записей), а у машин, где служебный
ключ уже стоит, пароли стираются миграцией 0004. Откат на образ без шифрования: шифрованные пароли такой образ
прочитает как обычные и вход по ним не пройдёт — машины с установленным ключом не затронуты, остальным пароль нужно
задать заново. Без `-Prod` (тень, dev) ключа нет: пароль машине задать нельзя, вход идёт по ключу и эталонному
паролю окружения.
