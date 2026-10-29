package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
)

// validationError — запрос не прошёл проверку (400 validation_failed).
type validationError struct{ detail string }

func (e *validationError) Error() string { return e.detail }

func invalid(detail string) error { return &validationError{detail: detail} }

// notFoundError — объект не найден (404 <entity>_not_found).
type notFoundError struct{ entity, title, detail string }

func (e *notFoundError) Error() string { return e.detail }

func notFound(entity, title, detail string) error {
	return &notFoundError{entity: entity, title: title, detail: detail}
}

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

// spec — ответ об ошибке.
type spec struct {
	status     int
	code       problem.Code
	title      string
	detail     string
	retryAfter time.Duration
}

// portalRetryAfter — Retry-After, когда лимит исчерпан у самого портала.
const portalRetryAfter = 2 * time.Second

// classify сопоставляет ошибку ответу по стандарту §6.4. Detail — без ПДн:
// описания ошибок портала (могут повторять значения полей) наружу не идут —
// только метод и код.
func classify(err error) spec {
	var (
		ve *validationError
		nf *notFoundError
		ce *conflictError
		re *replayedError
		ge *domain.GuardError
		be *bitrix.Error
		we *limiter.WaitError
	)
	switch {
	case errors.As(err, &ve):
		return spec{status: 400, code: problem.CodeValidationFailed, title: "Неверный запрос", detail: ve.detail}
	case errors.As(err, &nf):
		return spec{status: 404, code: problem.NotFoundCode(nf.entity), title: nf.title, detail: nf.detail}
	case errors.As(err, &ce):
		return spec{status: 409, code: problem.CodeConflict, title: "Конфликт состояния", detail: ce.detail}
	case errors.As(err, &re):
		return spec{status: re.status, code: re.code, title: "Исход записи неизвестен", detail: re.detail}
	case errors.As(err, &ge):
		return spec{status: 403, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой", detail: ge.Reason}
	case errors.Is(err, bitrix.ErrFileTooLarge):
		return spec{status: 403, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой",
			detail: "файл больше предела шлюза"}
	case errors.Is(err, bitrix.ErrMethodNotAllowed):
		return spec{status: 403, code: problem.CodeForbiddenByGuard, title: "Действие запрещено защитой",
			detail: "метод портала не входит в whitelist шлюза"}
	case errors.Is(err, bitrix.ErrOutcomeUnknown):
		return spec{status: 504, code: problem.CodeOutcomeUnknown, title: "Исход записи неизвестен",
			detail: "запрос ушёл в портал, ответа нет: не повторяйте, сверьте состояние"}
	case errors.As(err, &we):
		return spec{status: 429, code: problem.CodeUpstreamRateLimited, title: "Лимит запросов к Битрикс24",
			detail: "очередь к порталу переполнена", retryAfter: we.RetryAfter}
	case errors.Is(err, bitrix.ErrQueryLimit), errors.Is(err, bitrix.ErrOperationTimeLimit):
		return spec{status: 429, code: problem.CodeUpstreamRateLimited, title: "Лимит запросов к Битрикс24",
			detail: "портал ограничил запросы", retryAfter: portalRetryAfter}
	case errors.As(err, &be):
		return spec{status: 502, code: problem.CodeUpstreamUnavailable, title: "Битрикс24 недоступен",
			detail: upstreamDetail(be)}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return spec{status: 502, code: problem.CodeUpstreamUnavailable, title: "Битрикс24 недоступен",
			detail: "портал не ответил вовремя"}
	}
	return spec{status: 500, code: problem.CodeInternal, title: "Внутренняя ошибка"}
}

func upstreamDetail(e *bitrix.Error) string {
	d := "битрикс24: " + e.Method
	if e.Code != "" {
		d += ": " + e.Code
	}
	if e.HTTPStatus != 0 {
		d += " (HTTP " + strconv.Itoa(e.HTTPStatus) + ")"
	}
	return d
}

// writeError — ResponseErrorHandlerFunc strict-сервера: ошибка обработчика →
// problem+json. Ошибка логируется здесь один раз: 5xx — с причиной (тексты
// ошибок портала уже без секретов), остальное — только журнал запросов.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	sp := classify(err)
	switch {
	case sp.status == 500:
		s.log.ErrorContext(r.Context(), "внутренняя ошибка", "request_id", reqid.FromContext(r.Context()),
			"path", r.URL.Path, "err", logText(err))
	case sp.status >= 500 || sp.status == 429:
		s.log.WarnContext(r.Context(), "ошибка обращения к порталу", "request_id", reqid.FromContext(r.Context()),
			"code", string(sp.code), "err", logText(err))
	}
	if sp.retryAfter > 0 {
		problem.UpstreamRateLimited(w, r, sp.retryAfter, sp.detail)
		return
	}
	problem.Write(w, r, problem.Details{Title: sp.title, Status: sp.status, Code: sp.code, Detail: sp.detail})
}

// logText — текст ошибки для журнала. У ошибок портала — только метод, класс,
// код и статус: описание портала может повторять значения полей (ПДн).
func logText(err error) string {
	var be *bitrix.Error
	if errors.As(err, &be) {
		t := upstreamDetail(be)
		if errors.Is(err, bitrix.ErrOutcomeUnknown) {
			t = "исход записи неизвестен: " + t
		}
		return t
	}
	return err.Error()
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
// только имя параметра: значение может быть чем угодно.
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

func itoa[T ~int | ~int64](n T) string { return strconv.FormatInt(int64(n), 10) }
