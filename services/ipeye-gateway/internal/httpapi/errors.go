package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/gate"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

// notFoundError — псевдопользователя нет (404 pseudo_user_not_found).
type notFoundError struct{ detail string }

func (e *notFoundError) Error() string { return e.detail }

// conflictError — ключ идемпотентности занят (409 conflict).
type conflictError struct{ detail string }

func (e *conflictError) Error() string { return e.detail }

// replayedError — сохранённый под ключом идемпотентности неуспешный ответ (504).
type replayedError struct {
	status int
	code   problem.Code
	detail string
}

func (e *replayedError) Error() string { return string(e.code) + ": " + e.detail }

// outcomeError — изменение могло выполниться, а могло и нет (504 outcome_unknown):
// вызывающий не повторяет, а сверяет состояние.
type outcomeError struct {
	detail string
	err    error
}

func (e *outcomeError) Error() string { return "исход неизвестен: " + e.err.Error() }

func (e *outcomeError) Unwrap() error { return e.err }

// spec — ответ об ошибке.
type spec struct {
	status     int
	code       problem.Code
	title      string
	detail     string
	retryAfter time.Duration
}

// upstreamRetryAfter — Retry-After, когда лимит исчерпан у самого IPEYE.
const upstreamRetryAfter = 5 * time.Second

const entityPseudoUser = "pseudo_user"

// classify сопоставляет ошибку ответу по стандарту §6.4. Detail — без ПДн и
// секретов: логины в текстах ошибок адаптера уже маскированы, учётная запись ЛК
// и токены вычищены.
func classify(err error) spec {
	var (
		fe *domain.FieldError
		nf *notFoundError
		ce *conflictError
		re *replayedError
		oe *outcomeError
		ge *domain.GuardError
		we *gate.WaitError
		ie *ipeye.Error
	)
	switch {
	case errors.As(err, &fe):
		return spec{status: 400, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: fe.Error()}
	case errors.As(err, &nf):
		return spec{status: 404, code: problem.NotFoundCode(entityPseudoUser), title: "Псевдопользователь не найден", detail: nf.detail}
	case errors.As(err, &ce):
		return spec{status: 409, code: problem.CodeConflict, title: "Конфликт состояния", detail: ce.detail}
	case errors.As(err, &re):
		return spec{status: re.status, code: re.code, title: "Исход записи неизвестен", detail: re.detail}
	case errors.As(err, &oe):
		return spec{status: 504, code: problem.CodeOutcomeUnknown, title: "Исход записи неизвестен", detail: oe.detail}
	case errors.As(err, &ge):
		return guardSpec(ge.Reason)
	case errors.As(err, &we):
		return spec{status: 429, code: problem.CodeUpstreamRateLimited, title: "Лимит запросов к IPEYE",
			detail: "очередь к веб-ЛК занята", retryAfter: we.RetryAfter}
	case errors.As(err, &ie):
		return ipeyeSpec(ie)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return spec{status: 502, code: problem.CodeUpstreamUnavailable, title: "IPEYE недоступен",
			detail: "IPEYE не ответил вовремя"}
	}
	return spec{status: 500, code: problem.CodeInternal, title: "Внутренняя ошибка"}
}

func guardSpec(detail string) spec {
	return spec{status: 403, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой", detail: detail}
}

// ipeyeSpec — ответ на ошибку адаптера IPEYE.
func ipeyeSpec(e *ipeye.Error) spec {
	unavailable := spec{status: 502, code: problem.CodeUpstreamUnavailable, title: "IPEYE недоступен", detail: e.Error()}
	switch e.Kind {
	case ipeye.KindMutationNotAllowed:
		return guardSpec("изменение не прошло защиту адаптера IPEYE")
	case ipeye.KindSpecialAccess:
		if e.NotApplied {
			return guardSpec("у псевдопользователя или группы специальные права — шлюз их не меняет")
		}
		return spec{status: 504, code: problem.CodeOutcomeUnknown, title: "Исход записи неизвестен", detail: e.Error()}
	case ipeye.KindUserNotFound:
		return spec{status: 404, code: problem.NotFoundCode(entityPseudoUser), title: "Псевдопользователь не найден",
			detail: "псевдопользователя с таким логином нет в ЛК"}
	case ipeye.KindLoginTaken:
		return spec{status: 409, code: problem.CodeConflict, title: "Конфликт состояния",
			detail: "логин уже используется в IPEYE (в том числе в другом кабинете)"}
	case ipeye.KindValidation:
		return spec{status: 400, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: e.Error()}
	case ipeye.KindRateLimited:
		return spec{status: 429, code: problem.CodeUpstreamRateLimited, title: "Лимит запросов к IPEYE",
			detail: "IPEYE ограничил запросы", retryAfter: upstreamRetryAfter}
	case ipeye.KindCaptcha:
		unavailable.detail = "ЛК требует капчу при входе: войдите вручную, автоматический вход приостановлен"
	case ipeye.KindUnauthorized:
		unavailable.detail = "IPEYE не принял вход учётной записи шлюза"
	}
	return unavailable
}

// settle — ошибка изменения после отправки: если неизвестно, выполнено ли
// изменение, — outcomeError (504, ответ сохраняется под ключом). Точно не
// выполненным считается то, что адаптер пометил NotApplied (отказ до отправки,
// проверка полей, перепроверка после сбоя), и ответы IPEYE, после которых
// запрос не исполняется (4xx, капча, отказ во входе).
func settle(err error) error {
	if err == nil || ipeye.IsNotApplied(err) {
		return err
	}
	var (
		ie *ipeye.Error
		we *gate.WaitError
		ge *domain.GuardError
	)
	if errors.As(err, &we) || errors.As(err, &ge) {
		return err
	}
	if errors.As(err, &ie) {
		switch ie.Kind {
		case ipeye.KindUnauthorized, ipeye.KindCaptcha, ipeye.KindRateLimited, ipeye.KindBadRequest,
			ipeye.KindForbidden, ipeye.KindNotFound, ipeye.KindNotImplemented, ipeye.KindUserNotFound,
			ipeye.KindValidation, ipeye.KindLoginTaken, ipeye.KindMutationNotAllowed:
			return err
		}
	}
	return &outcomeError{err: err, detail: "запрос ушёл в IPEYE, итог не подтверждён: не повторяйте, сверьте состояние"}
}

// writeError — ResponseErrorHandlerFunc strict-сервера: ошибка обработчика →
// problem+json. Ошибка логируется здесь один раз: 5xx и 429 — с причиной (тексты
// ошибок адаптера без секретов, логины маскированы), остальное — только журнал запросов.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	sp := classify(err)
	switch {
	case sp.status == 500:
		s.log.ErrorContext(r.Context(), "внутренняя ошибка", "request_id", reqid.FromContext(r.Context()),
			"operation", operationOf(r), "err", err.Error())
	case sp.status >= 500 || sp.status == 429:
		s.log.WarnContext(r.Context(), "ошибка обращения к IPEYE", "request_id", reqid.FromContext(r.Context()),
			"operation", operationOf(r), "code", string(sp.code), "err", err.Error())
	}
	if sp.retryAfter > 0 {
		problem.UpstreamRateLimited(w, r, sp.retryAfter, sp.detail)
		return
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
		problem.PayloadTooLarge(w, r, "тело запроса больше предела шлюза")
		return
	}
	problem.ValidationFailed(w, r, "тело запроса не разобрано: ожидается JSON по контракту")
}

// paramError — ошибка разбора параметров пути, query и заголовков. В detail —
// только имя параметра: значение (логин) — ПДн.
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
