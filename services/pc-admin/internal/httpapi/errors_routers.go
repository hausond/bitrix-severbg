package httpapi

import (
	"errors"
	"math"
	"net/http"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/routeros"
	"bitrix-auto/services/pc-admin/internal/routers"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Коды ответов реестра роутеров (в стандарте §6.4 их нет: добавлены вместе с шагом 10.18a).
const (
	CodeRouterPaused      problem.Code = "router_paused"
	CodeRouterNoPass      problem.Code = "router_no_password"
	CodeDuplicateRouter   problem.Code = "duplicate_router"
	CodeCheckInProgress   problem.Code = "check_in_progress"
	CodeCollectInProgress problem.Code = "collect_in_progress"
	CodeRefreshInProgress problem.Code = "refresh_in_progress"
	CodeConfigDiffLarge   problem.Code = "config_diff_too_large"
	CodeBatchInProgress   problem.Code = "batch_in_progress"
	CodeTooSoon           problem.Code = "too_soon"
	CodeNoEncryptionKey   problem.Code = "secrets_not_configured"
	CodeSSHTimeout        problem.Code = "ssh_timeout"
	// Запись на роутеры (шаг 10.19b/c).
	CodeSnapshotFailed          problem.Code = "snapshot_failed"
	CodeVerifyFailed            problem.Code = "verify_failed"
	CodeRouterCommandFailed     problem.Code = "router_command_failed"
	CodeAccessLoginFailed       problem.Code = "access_login_failed"
	CodeRestrictLoginFailed     problem.Code = "restrict_login_failed"
	CodeRouterKeysNotConfigured problem.Code = "router_keys_not_configured"
	// Обслуживание роутеров (шаг 10.22).
	CodeFirmwareUnconfirmed problem.Code = "firmware_unconfirmed"
	// Опрос по расписанию и выгрузки (шаг 10.18c).
	CodePollerHalted       problem.Code = "poller_halted"
	CodePollerNotHalted    problem.Code = "poller_not_halted"
	CodeExportTooLarge     problem.Code = "export_too_large"
	codeWriteRefusedPrefix              = "write_refused_"
	entityRouter                        = "router"
	detailRouterKeyBroken               = "пароль роутера не расшифровать (нет ключа шифрования, ключ другой или значение повреждено); задайте пароль заново"
)

// errImportTooLarge — файл импорта больше предела (413).
var errImportTooLarge = errors.New("файл импорта больше предела")

// classifyRouter сопоставляет ответам ошибки реестра роутеров и их проверок. Detail — без адресов, названий,
// логинов и паролей.
func classifyRouter(err error) (spec, bool) {
	var (
		soon     *routers.TooSoonError
		timeout  *routers.TimeoutError
		secrets  *routers.SecretsError
		notConf  secretsNotConfiguredError
		query    *domain.ClientQueryError
		refusal  *domain.WriteRefusal
		snap     *routeros.SnapshotError
		verify   *routeros.VerifyError
		unknown  *routeros.UnknownOutcomeError
		accessV  *routers.AccessVerifyError
		restrV   *routers.RestrictVerifyError
		rosErr   *routeros.Error
		tooLarge *errExportTooLarge
		maint    *domain.MaintRefusal
		fetch    *routeros.FetchError
		fwUnconf *routeros.FirmwareUnconfirmedError
	)
	conflict := func(code problem.Code, detail string) (spec, bool) {
		return spec{status: http.StatusConflict, code: code, title: "Конфликт состояния", detail: detail}, true
	}
	switch {
	case errors.Is(err, store.ErrRouterNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode(entityRouter), title: "Роутер не найден",
			detail: "роутера с таким id нет в реестре"}, true
	case errors.Is(err, store.ErrRouterDuplicate):
		return conflict(CodeDuplicateRouter, "роутер с таким адресом и портом уже есть в реестре")
	case errors.Is(err, routers.ErrPaused):
		return conflict(CodeRouterPaused, "роутер на паузе: смените учётные данные или примите новый отпечаток ключа")
	case errors.Is(err, routers.ErrNoPassword):
		return conflict(CodeRouterNoPass, "у роутера нет пароля: он не опрашивается")
	case errors.Is(err, routers.ErrCheckInProgress):
		return conflict(CodeCheckInProgress, "проверка этого роутера уже идёт")
	case errors.Is(err, routers.ErrCollectInProgress):
		return conflict(CodeCollectInProgress, "сбор с этого роутера уже идёт")
	case errors.Is(err, routers.ErrRefreshInProgress):
		return conflict(CodeRefreshInProgress, "с этим роутером уже идёт сеанс (обновление, конфигурация или журнал)")
	case errors.Is(err, store.ErrConfigNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("router_config"), title: "Версия конфигурации не найдена",
			detail: "версии с таким номером у роутера нет"}, true
	case errors.Is(err, domain.ErrDiffTooLarge):
		return spec{status: http.StatusUnprocessableEntity, code: CodeConfigDiffLarge, title: "Различий слишком много",
			detail: "версии отличаются больше чем на 2000 строк"}, true
	case errors.Is(err, routers.ErrCollectDisabled):
		return spec{status: http.StatusNotImplemented, code: CodeNotImplemented, title: "Не реализовано", detail: "сбор с роутеров не подключён"}, true
	case errors.Is(err, routers.ErrBatchRunning):
		return conflict(CodeBatchInProgress, "пачка проверок или сбора уже идёт")
	case errors.As(err, &query):
		return spec{status: http.StatusUnprocessableEntity, code: problem.CodeValidationFailed, title: "Запрос не обработан",
			detail: query.Error()}, true
	case errors.Is(err, store.ErrNoPendingHostKey):
		return conflict(problem.CodeConflict, "у роутера нет отпечатка ключа, ожидающего принятия")
	case errors.Is(err, store.ErrFingerprintMismatch):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed, title: "Неверный запрос",
			detail: "fingerprint: не совпадает с отпечатком, который предъявил роутер"}, true
	case errors.As(err, &soon):
		secs := int(math.Ceil(soon.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		return spec{status: http.StatusTooManyRequests, code: CodeTooSoon, title: "Роутер опрашивали слишком недавно",
			detail: "повторите проверку позже", retryAfter: secs}, true
	case errors.As(err, &timeout):
		return spec{status: http.StatusGatewayTimeout, code: CodeSSHTimeout, title: "Роутер не ответил в срок",
			detail: "состояние роутера — unreachable"}, true
	case errors.As(err, &secrets):
		return spec{status: http.StatusServiceUnavailable, code: CodeNoEncryptionKey, title: "Пароль роутера недоступен",
			detail: detailRouterKeyBroken}, true
	case errors.As(err, &notConf):
		return spec{status: http.StatusServiceUnavailable, code: CodeNoEncryptionKey, title: "Ключ шифрования не задан",
			detail: notConf.Error()}, true
	case errors.As(err, &refusal):
		return conflict(problem.Code(codeWriteRefusedPrefix+refusal.Code), refusal.Detail)
	case errors.As(err, &maint):
		return conflict(problem.Code(maint.Code), maint.Detail)
	case errors.As(err, &fetch):
		return conflict(problem.Code(domain.RefuseBackupUnavailable), backupFetchDetail(fetch))
	case errors.As(err, &fwUnconf):
		return spec{status: http.StatusBadGateway, code: CodeFirmwareUnconfirmed, title: "Конец записи прошивки не подтверждён",
			detail: "перезагрузка не выполнялась; роутер ожидает осмотра"}, true
	case errors.Is(err, store.ErrBackupNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("router_backup"), title: "Бэкап не найден",
			detail: "бэкапа с таким номером у роутера нет"}, true
	case errors.Is(err, store.ErrMaintRunning):
		return conflict(problem.Code(domain.RefuseMaintBusy), "у роутера уже идёт операция обслуживания")
	case errors.Is(err, routers.ErrMaintDisabled):
		return spec{status: http.StatusNotImplemented, code: CodeNotImplemented, title: "Не реализовано", detail: "обслуживание роутеров не подключено"}, true
	case errors.As(err, &unknown):
		return spec{status: http.StatusGatewayTimeout, code: problem.CodeOutcomeUnknown, title: "Исход неизвестен",
			detail: "команда отправлена, ответа нет: обновите данные роутера и проверьте состояние, прежде чем повторять запись"}, true
	case errors.As(err, &snap):
		return spec{status: http.StatusBadGateway, code: CodeSnapshotFailed, title: "Снимок конфигурации до изменения не получен",
			detail: "запись не выполнялась: снимок «до» не получен или не сохранён"}, true
	case errors.As(err, &verify):
		return spec{status: http.StatusBadGateway, code: CodeVerifyFailed, title: "Результат записи не подтверждён",
			detail: "команда выполнена, но проверка не подтвердила результат: обновите данные роутера и посмотрите состояние"}, true
	case errors.As(err, &accessV):
		detail := "вход по ключу не подтверждён; реестр не менялся"
		if accessV.Cleaned {
			detail += ", созданное на роутере удалено"
		} else {
			detail += ", созданное на роутере удалить не удалось: проверьте пользователя pcadmin вручную"
		}
		return spec{status: http.StatusBadGateway, code: CodeAccessLoginFailed, title: "Вход по ключу не удался", detail: detail}, true
	case errors.As(err, &restrV):
		return spec{status: http.StatusBadGateway, code: CodeRestrictLoginFailed, title: "Вход после ограничения SSH не удался",
			detail: "роутер сам вернёт прежний адрес SSH по таймеру отката"}, true
	case errors.Is(err, routers.ErrWriteDisabled):
		return spec{status: http.StatusNotImplemented, code: CodeNotImplemented, title: "Не реализовано", detail: "запись на роутеры не подключена"}, true
	case errors.Is(err, routers.ErrKeysNotConfigured):
		return spec{status: http.StatusServiceUnavailable, code: CodeRouterKeysNotConfigured, title: "Ключи роутеров не настроены",
			detail: "не задан каталог ключей роутеров (PC_ADMIN_ROUTER_KEY_DIR) или ключ шифрования"}, true
	case errors.As(err, &rosErr):
		return routerRosSpec(rosErr.Code), true
	case errors.Is(err, errPollerHalted):
		return conflict(CodePollerHalted, "планировщик остановлен предохранителем: сначала снимите остановку (resume)")
	case errors.Is(err, errPollerNotHalted):
		return conflict(CodePollerNotHalted, "планировщик не остановлен предохранителем: возобновлять нечего")
	case errors.Is(err, store.ErrEventNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("router_event"), title: "Событие не найдено",
			detail: "события с таким номером нет"}, true
	case errors.As(err, &tooLarge):
		return spec{status: http.StatusUnprocessableEntity, code: CodeExportTooLarge, title: "Строк в выгрузке слишком много",
			detail: "строк больше предела выгрузки: сузьте выборку"}, true
	case errors.Is(err, errImportTooLarge):
		return spec{status: http.StatusRequestEntityTooLarge, code: problem.CodePayloadTooLarge, title: "Файл слишком большой",
			detail: "файл импорта роутеров больше 256 КиБ"}, true
	}
	return spec{}, false
}

// routerRosSpec — отказ подключения или команды при записи на роутер (запись не выполнена, если не сказано иное).
func routerRosSpec(c routeros.Code) spec {
	switch c {
	case routeros.CodeRefused, routeros.CodeHandshake:
		return spec{status: http.StatusBadGateway, code: CodeSSHUnreachable, title: "Роутер недоступен по SSH", detail: "нет соединения с роутером"}
	case routeros.CodeAuthFailed:
		return spec{status: http.StatusBadGateway, code: CodeSSHAuthFailed, title: "Вход по SSH не удался",
			detail: "учётные данные сервиса не приняты роутером"}
	case routeros.CodeHostKeyMismatch:
		return spec{status: http.StatusBadGateway, code: CodeHostKeyMismatch, title: "Отпечаток ключа хоста не совпал",
			detail: "ключ хоста отличается от запомненного"}
	case routeros.CodeTimeout:
		return spec{status: http.StatusGatewayTimeout, code: CodeSSHTimeout, title: "Роутер не ответил в срок", detail: "состояние роутера — unreachable"}
	}
	return spec{status: http.StatusBadGateway, code: CodeRouterCommandFailed, title: "Команда отклонена роутером",
		detail: "роутер отклонил команду или ответил не так, как ожидалось; запись не выполнена"}
}

// backupFetchDetail — безопасное объяснение отказа скачивания бэкапа.
func backupFetchDetail(e *routeros.FetchError) string {
	switch {
	case e.TooLarge:
		return "файл бэкапа больше предела PC_ADMIN_ROUTER_BACKUP_MAX_BYTES; файл на роутере удалён"
	case e.Unsupported:
		return "роутер не отдаёт файл по SCP (нет серверной части или не хватает прав ftp); файл на роутере удалён"
	}
	return "файл бэкапа не получен или не прошёл проверку; файл на роутере удалён"
}
