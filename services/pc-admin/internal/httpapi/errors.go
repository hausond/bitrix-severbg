package httpapi

import (
	"errors"
	"net/http"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/store"
)

// CodeNotImplemented — код ответа 501 для эндпоинтов-заготовок (в стандарте §6.4
// его нет: добавляется вместе с этим сервисом).
const CodeNotImplemented problem.Code = "not_implemented"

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
	)
	switch {
	case errors.As(err, &fe):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: fe.Error()}
	case errors.Is(err, store.ErrNotFound):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode(entityMachine), title: "Машина не найдена",
			detail: "машины с таким id нет в реестре"}
	case errors.Is(err, store.ErrIPTaken):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "машина с таким IP уже есть в реестре"}
	case errors.As(err, &ce):
		return spec{status: http.StatusConflict, code: problem.CodeConflict, title: "Конфликт состояния", detail: ce.detail}
	case errors.As(err, &re):
		return spec{status: re.status, code: re.code, title: "Повтор запроса", detail: re.detail}
	case errors.As(err, &ge):
		return spec{status: http.StatusForbidden, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой", detail: ge.Reason}
	case errors.As(err, &ni):
		return spec{status: http.StatusNotImplemented, code: CodeNotImplemented, title: "Не реализовано", detail: ni.detail}
	}
	return spec{status: http.StatusInternalServerError, code: problem.CodeInternal, title: "Внутренняя ошибка"}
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
