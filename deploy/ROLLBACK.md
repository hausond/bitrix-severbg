# ROLLBACK.md — Инструкция по откату со стека Docker на старую панель

Документ описывает процедуру экстренного и планового отката боевого режима Docker-стека на эталоне `KIPSAN-IT` (11.100.0.171).

---

## 1. Критерии немедленного отката (без согласования)

Откат выполняется немедленно при обнаружении любого из следующих событий:
1. **Удаление номеров с камер**, которых не должно быть удалено (несоответствие белому списку).
2. **Массовые ошибки записи** в Bitrix24, IPEYE или на камеры Redline.
3. **Блокировка камер** (`login_failed_or_block` или `no_login` на любой из 3 камер).
4. **Отправка писем не тем адресатам** или с неверным содержимым.

---

## 2. Параметры старой панели

- **Исполняемый файл Python**: `C:\Users\KIPSAN-IT\AppData\Local\Programs\Python\Python312\python.exe`
- **Рабочий каталог**: `C:\VSWork`
- **Учётная запись запуска**: `KIPSAN-IT\KIPSAN-IT`
- **Командная строка запуска процесса**:
  ```cmd
  py -3 parking-integration\dashboard\app.py --port 8080 --interval 60 --with-plates --db parking-integration\dashboard\data\dashboard.db
  ```
- **Механизм автозапуска после перезагрузки**:
  - Проверены: Планировщик заданий Windows (`Get-ScheduledTask`), папки Автозагрузка (`shell:startup`, `CommonStartup`, профили всех пользователей), ветки реестра `Run` и `RunOnce` (HKLM, HKCU, 64-bit и 32-bit Wow6432Node), службы Windows.
  - **Автозапуск отсутствует**: процесс запускался вручную интерактивно в пользовательской сессии.

---

## 3. Порядок отката

### Шаг 1. Перевод Docker-стека в теневой режим (без prod-оверлея)
Выполнить повторный выкат того же тега (или предыдущего стабильного тега) **без** флага `-Prod`:
```powershell
powershell -ExecutionPolicy Bypass -File deploy/release.ps1 ref-20261103-prod-1
```
В результате:
- Nginx освобождает публичный порт `0.0.0.0:8080` (слушает только `127.0.0.1:8443`);
- Все сервисы переводятся в теневой режим:
  - `parking`: `PARKING_DRY_RUN=true`;
  - `redline-gateway`: `REDLINE_GW_WRITE_MODE=off`;
  - `ipeye-gateway`: `IPEYE_GW_WRITE_MODE=off`;
  - `panel`: `INTERCOM_ENABLED=false`;
  - `video-access`: теневой режим (`--shadow`).

### Шаг 2. Удаление файла роли эталона
Удалить файл роли эталона, чтобы гарантировать запрет боевых мутаций:
```powershell
ssh KIPSAN-IT@11.100.0.171 "powershell -Command \"Remove-Item -Path 'C:\ProgramData\bitrix-auto\deploy-role' -Force -ErrorAction SilentlyContinue\""
```

### Шаг 3. Запуск старой панели
Запустить процесс старой панели под учётной записью `KIPSAN-IT`:
```cmd
cd /d C:\VSWork
py -3 parking-integration\dashboard\app.py --port 8080 --interval 60 --with-plates --db parking-integration\dashboard\data\dashboard.db
```
Убедиться, что порт 8080 отвечает:
```powershell
curl http://127.0.0.1:8080/healthz
```

### Шаг 4. Восстановление белых списков камер из резервной копии (при необходимости)
*Выполняется строго по решению и команде пользователя/владельца системы.*

Резервные копии списков номеров перед переключением сохранены в каталоге:
`C:\Users\KIPSAN-IT\bitrix-auto-backups\20261103-122945\cameras\`

- `cam-mkr17-1.json`: 791 номеров (sha256: `6b4516e93727007f400983ee4ef44723513fa681d2f5d99b9fca376d531ce4e5`)
- `cam-soor2-1.json`: 318 номеров (sha256: `b3b91f98690e73d6c8337e05208689f60c9cc6e88526486292e412f85268d56a`)
- `cam-mkr17-11b.json`: 358 номеров (sha256: `a7ae2c874872777cfe372146190b1c32d3b25cb9fe2509c92d7916de8e407093`)

Резервная копия базы старой панели:
`C:\Users\KIPSAN-IT\bitrix-auto-backups\20261103-122945\old_panel\dashboard.db`
(размер: 4 587 520 байт, sha256: `fcf7b9025f3fbbe52f33ad879627a6e8a2b9c767bf839e3667fe7518d2e71c64`)

## 4. Отключение UIS из снимка с сохранением billing

1. Установите `BILLING_DEPLOY_UIS_ENABLED=false` в `deploy/.env` эталона, чтобы после снятия оверлея
   опрос UIS остался выключенным. Сохраните настройки остальных адаптеров и ручной записи.
2. Повторите релиз с `-Billing` без `-UisSnapshot`, сохранив режим стека. Подставьте текущий тег
   или предыдущий стабильный тег с поддержкой billing для отката кода.

   ```powershell
   powershell -ExecutionPolicy Bypass -File deploy/release.ps1 '<тег-релиза>' -Prod -Billing
   ```

3. Проверьте штатную панель через HTTPS, доступность billing и ранее включённых адаптеров.
   Compose уберёт bind-монтирование снимков при пересоздании billing. Именованный том SQLite
   `bitrix-auto-ref_billing-data` останется подключён. В карточке UIS могут остаться последний сохранённый
   баланс и время наблюдения. Общий сборщик на черновике продолжит обновлять снимки по расписанию.
