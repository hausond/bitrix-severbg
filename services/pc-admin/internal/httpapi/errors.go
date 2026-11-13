package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/onecbases"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

// CodeNotImplemented — код ответа 501 для эндпоинтов-заготовок (в стандарте §6.4
// его нет: добавляется вместе с этим сервисом).
const CodeNotImplemented problem.Code = "not_implemented"

// Коды ошибок SSH (в стандарте §6.4 их нет: добавлены вместе с этапом а).
const (
	// CodeSSHUnreachable — машина недоступна по SSH (502); запись не выполнена.
	CodeSSHUnreachable problem.Code = "ssh_unreachable"
	// CodeSSHAuthFailed — пароль или ключ не приняты (502).
	CodeSSHAuthFailed problem.Code = "ssh_auth_failed"
	// CodeHostKeyMismatch — отпечаток ключа хоста не совпал с запомненным (502).
	CodeHostKeyMismatch problem.Code = "host_key_mismatch"
	// CodeCommandTimeout — команда не уложилась в срок (504).
	CodeCommandTimeout problem.Code = "command_timeout"
)

const entityMachine = "machine"

// conflictError — ключ идемпотентности занят (409 conflict).
type conflictError struct{ detail string }

func (e *conflictError) Error() string { return e.detail }

// replayedError — сохранённый под ключом идемпотентности неуспешный ответ.
type replayedError struct {
	status int
	code   problem.Code
	detail string
}

func (e *replayedError) Error() string { return string(e.code) + ": " + e.detail }

// notImplementedError — эндпоинт описан в контракте, но ещё не реализован (501).
type notImplementedError struct{ detail string }

func (e *notImplementedError) Error() string { return e.detail }

func notImplemented(detail string) error { return &notImplementedError{detail: detail} }

// spec — ответ об ошибке.
type spec struct {
	status int
	code   problem.Code
	title  string
	detail string
	// retryAfter — значение заголовка Retry-After в секундах (429); 0 — заголовка нет.
	retryAfter int
}

// classify сопоставляет ошибку ответу по стандарту §6.4. Detail — без секретов и
// значений полей (ответственный — ФИО).
func classify(err error) spec {
	var (
		fe *domain.FieldError
		ce *conflictError
		re *replayedError
		ge *domain.GuardError
		ni *notImplementedError
		ru *onecupdate.RefusedError
		nu noUpdateError
		br *domain.BasesRefusedError
		bf *onecbases.FailedError
	)
	if sp, ok := classifyRemote(err); ok {
		return sp
	}
	if sp, ok := classifyRouter(err); ok {
		return sp
	}
	switch {
	case errors.As(err, &fe):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: fe.Error()}
	case errors.Is(err, store.ErrNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode(entityMachine), title: "Машина не найдена",
			detail: "машины с таким id нет в реестре"}
	case errors.Is(err, errKeyNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("ssh_key"), title: "Служебный ключ не настроен",
			detail: "у сервиса нет служебного ключа SSH (PC_ADMIN_SSH_KEY_FILE)"}
	case errors.Is(err, store.ErrSecretsDisabled):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed, title: "Неверный запрос",
			detail: "password: " + store.ErrSecretsDisabled.Error()}
	case errors.Is(err, store.ErrIPTaken):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "машина с таким IP уже есть в реестре"}
	case errors.As(err, &ce):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния", detail: ce.detail}
	case errors.As(err, &re):
		return spec{status: re.status, code: re.code, title: "Повтор запроса", detail: re.detail}
	case errors.As(err, &ge):
		return spec{status: http.StatusForbidden, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой", detail: ge.Reason}
	case errors.Is(err, store.ErrBaseNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("onec_base"), title: "Запись каталога не найдена",
			detail: "записи каталога баз с таким id нет"}
	case errors.Is(err, errFoundBaseNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("found_base"), title: "Найденная база не найдена",
			detail: "в найденных базах нет группы с таким ключом: обновите список"}
	case errors.Is(err, store.ErrBaseKeyTaken), errors.Is(err, store.ErrBaseNameTaken), errors.Is(err, store.ErrBaseCatalogFull):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния", detail: err.Error()}
	case errors.As(err, &ru):
		return refusalSpec(ru.Code)
	case errors.As(err, &br):
		return basesRefusalSpec(br.Code)
	case errors.As(err, &bf):
		return spec{status: http.StatusBadGateway, code: problem.Code(bf.Code), title: "Прописывание баз не удалось",
			detail: basesFailureDetail(bf.Code)}
	case errors.Is(err, domain.ErrBasesBulkRunning):
		return basesRefusalSpec(domain.BasesErrBulkRunning)
	case errors.Is(err, store.ErrBaseAssigned):
		return basesRefusalSpec(domain.BasesErrBaseAssigned)
	case errors.Is(err, store.ErrBaseLimit):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: err.Error()}
	case errors.As(err, &nu):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("onec_update"), title: "Задач обновления нет", detail: nu.Error()}
	case errors.As(err, &ni):
		return spec{status: http.StatusNotImplemented, code: CodeNotImplemented, title: "Не реализовано", detail: ni.detail}
	}
	return spec{status: http.StatusInternalServerError, code: problem.CodeInternal, title: "Внутренняя ошибка"}
}

// classifyRemote сопоставляет ответам ошибки действий на машинах. Обёртки с
// известным исходом проверяются раньше исходной ошибки SSH. Detail — без адресов
// и текстов ошибок библиотеки ssh.
func classifyRemote(err error) (spec, bool) {
	var (
		unknown *remote.OutcomeUnknownError
		verify  *remote.VerifyError
		script  *remote.ScriptError
		cmdErr  *remote.CommandError
		runErr  *remote.RunError
		confl   *remote.ConflictError
		se      *sshx.Error
	)
	switch {
	case errors.As(err, &unknown):
		return spec{status: http.StatusGatewayTimeout, code: problem.CodeOutcomeUnknown, title: "Исход неизвестен",
			detail: "команда отправлена, ответа нет: проверьте состояние машины, прежде чем повторять запись"}, true
	case errors.As(err, &verify):
		return spec{status: http.StatusBadGateway, code: CodeSSHAuthFailed, title: "Проверочный вход по ключу не удался",
			detail: "ключ записан на машину, но вход по ключу не прошёл; флаг не поставлен, повтор безопасен"}, true
	case errors.As(err, &script):
		return spec{status: http.StatusBadGateway, code: problem.CodeUpstreamUnavailable, title: "Скрипт завершился с ошибкой",
			detail: "скрипт установки ключа завершился с ошибкой; запись не выполнена, повтор безопасен"}, true
	case errors.As(err, &confl):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния", detail: confl.Detail}, true
	case errors.As(err, &cmdErr):
		return spec{status: http.StatusBadGateway, code: problem.CodeUpstreamUnavailable, title: "Команда завершилась с ошибкой на машине",
			detail: "команда не выполнена или не довела действие до конца; обновите порты и проверьте состояние машины"}, true
	case errors.As(err, &runErr):
		return sshSpec(sshx.Code(runErr.Code)), true
	case errors.Is(err, remote.ErrPortsBulkRunning):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "опрос портов всех машин уже идёт"}, true
	case errors.Is(err, remote.ErrNotConfigured):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "SSH не настроен: для способа входа этой машины у сервиса нет пароля или ключа"}, true
	case errors.Is(err, remote.ErrKeyNotConfigured):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "служебный ключ сервиса не настроен (PC_ADMIN_SSH_KEY_FILE)"}, true
	case errors.Is(err, remote.ErrBulkRunning):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "опрос всех машин уже идёт"}, true
	case errors.Is(err, remote.ErrOneCBasesBulkRunning):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "сбор баз 1С со всех машин уже идёт"}, true
	case errors.Is(err, remote.ErrSoftwareBulkRunning):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "опрос ПО всех машин уже идёт"}, true
	case errors.As(err, &se):
		return sshSpec(se.Code), true
	}
	return spec{}, false
}

func sshSpec(c sshx.Code) spec {
	switch c {
	case sshx.CodeUnreachable:
		return spec{status: http.StatusBadGateway, code: CodeSSHUnreachable, title: "Машина недоступна по SSH",
			detail: "нет соединения с машиной"}
	case sshx.CodeAuthFailed:
		return spec{status: http.StatusBadGateway, code: CodeSSHAuthFailed, title: "Вход по SSH не удался",
			detail: "пароль или ключ сервиса не приняты машиной"}
	case sshx.CodeHostKeyMismatch:
		return spec{status: http.StatusBadGateway, code: CodeHostKeyMismatch, title: "Отпечаток ключа хоста не совпал",
			detail: "ключ хоста отличается от запомненного; если машину переустановили — сбросьте отпечаток"}
	case sshx.CodeTimeout:
		return spec{status: http.StatusGatewayTimeout, code: CodeCommandTimeout, title: "Команда не уложилась в срок"}
	case sshx.CodeNotConfigured:
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "SSH не настроен: нет пароля или ключа"}
	}
	return spec{status: http.StatusBadGateway, code: problem.CodeUpstreamUnavailable, title: "Ошибка выполнения команды на машине"}
}

// writeError — ResponseErrorHandlerFunc strict-сервера: ошибка обработчика →
// problem+json. Ошибка логируется здесь один раз и только внутренняя; остальное
// видно в журнале запросов.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	sp := classify(err)
	if sp.status == http.StatusInternalServerError {
		s.log.ErrorContext(r.Context(), "внутренняя ошибка", "request_id", reqid.FromContext(r.Context()),
			"operation", operationOf(r), "err", err.Error())
	}
	if sp.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(sp.retryAfter))
	}
	problem.Write(w, r, problem.Details{Title: sp.title, Status: sp.status, Code: sp.code, Detail: sp.detail})
}

func operationOf(r *http.Request) string {
	if h, ok := r.Context().Value(keyOperation).(*opHolder); ok {
		return h.op
	}
	return "unknown"
}

// requestError — RequestErrorHandlerFunc: тело запроса не разобрано или больше предела.
func (s *Server) requestError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		problem.PayloadTooLarge(w, r, "тело запроса больше предела сервиса")
		return
	}
	problem.ValidationFailed(w, r, "тело запроса не разобрано: ожидается JSON по контракту")
}

// paramError — ошибка разбора параметров пути, query и заголовков. В detail —
// только имя параметра, без значения.
func (s *Server) paramError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		pf *gen.InvalidParamFormatError
		rp *gen.RequiredParamError
		rh *gen.RequiredHeaderError
		hc *gen.TooManyValuesForParamError
	)
	switch {
	case errors.As(err, &pf):
		problem.ValidationFailed(w, r, pf.ParamName+": неверный формат")
	case errors.As(err, &rp):
		problem.ValidationFailed(w, r, rp.ParamName+": обязательный параметр")
	case errors.As(err, &rh):
		problem.ValidationFailed(w, r, rh.ParamName+": обязательный заголовок")
	case errors.As(err, &hc):
		problem.ValidationFailed(w, r, hc.ParamName+": слишком много значений")
	default:
		problem.ValidationFailed(w, r, "неверные параметры запроса")
	}
}
