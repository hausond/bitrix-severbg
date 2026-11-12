package httpapi

import (
	"errors"
	"math"
	"net/http"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/pc-admin/internal/domain"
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
	CodeBatchInProgress   problem.Code = "batch_in_progress"
	CodeTooSoon           problem.Code = "too_soon"
	CodeNoEncryptionKey   problem.Code = "secrets_not_configured"
	CodeSSHTimeout        problem.Code = "ssh_timeout"
	entityRouter                       = "router"
	detailRouterKeyBroken              = "пароль роутера не расшифровать (нет ключа шифрования, ключ другой или значение повреждено); задайте пароль заново"
)

// errImportTooLarge — файл импорта больше предела (413).
var errImportTooLarge = errors.New("файл импорта больше предела")

// classifyRouter сопоставляет ответам ошибки реестра роутеров и их проверок. Detail — без адресов, названий,
// логинов и паролей.
func classifyRouter(err error) (spec, bool) {
	var (
		soon    *routers.TooSoonError
		timeout *routers.TimeoutError
		secrets *routers.SecretsError
		notConf secretsNotConfiguredError
		query   *domain.ClientQueryError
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
	case errors.Is(err, errImportTooLarge):
		return spec{status: http.StatusRequestEntityTooLarge, code: problem.CodePayloadTooLarge, title: "Файл слишком большой",
			detail: "файл импорта роутеров больше 256 КиБ"}, true
	}
	return spec{}, false
}
