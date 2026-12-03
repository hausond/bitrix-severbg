package httpapi

import (
	"context"
	"errors"
	"net/http"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/max-gateway/internal/alerts"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/maxclient"
)

// fieldError — запрос не прошёл проверку (400 validation_failed). Detail без ПДн:
// называет поле и что именно не так.
type fieldError struct {
	field  string
	reason string
}

func (e *fieldError) Error() string { return e.field + ": " + e.reason }

// spec — ответ об ошибке по стандарту §6.4.
type spec struct {
	status int
	code   problem.Code
	title  string
	detail string
}

// classify сопоставляет ошибку ответу. Тексты ошибок адаптера MAX очищены от
// токена (maxclient.scrubToken), поэтому в detail секретов нет.
func classify(err error) spec {
	var (
		fe *fieldError
		nf *notFoundError
		me *maxclient.Error
	)
	switch {
	case errors.Is(err, alerts.ErrBusy):
		return spec{status: http.StatusConflict, code: problem.CodeConflict,
			title: "Конфликт состояния", detail: "цикл проверки уже выполняется"}
	case errors.As(err, &nf):
		return spec{status: http.StatusNotFound, code: problem.NotFoundCode("registry_entry"),
			title: "Запись не найдена"}
	case errors.As(err, &fe):
		return spec{status: http.StatusBadRequest, code: problem.CodeValidationFailed,
			title: "Неверный запрос", detail: fe.Error()}
	case errors.As(err, &me):
		// Недоступность MAX (в том числе повторяемая) — 502: запись точно не
		// выполнена, вызывающий может повторить.
		return spec{status: http.StatusBadGateway, code: problem.CodeUpstreamUnavailable,
			title: "MAX недоступен", detail: me.Error()}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return spec{status: http.StatusBadGateway, code: problem.CodeUpstreamUnavailable,
			title: "Внешняя система недоступна", detail: "внешняя система не ответила вовремя"}
	}
	return spec{status: http.StatusInternalServerError, code: problem.CodeInternal, title: "Внутренняя ошибка"}
}

// writeError — ResponseErrorHandlerFunc strict-сервера: ошибка обработчика →
// problem+json. Причина логируется один раз: 500 — на уровне error, прочие 5xx
// (недоступность внешних систем) — на уровне warn. Detail наружу уже без
// секретов, тела запросов в журнал не пишутся.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	sp := classify(err)
	switch {
	case sp.status == http.StatusInternalServerError:
		s.log.ErrorContext(r.Context(), "внутренняя ошибка",
			"request_id", reqid.FromContext(r.Context()), "operation", operationOf(r), "err", err.Error())
	case sp.status >= http.StatusInternalServerError:
		s.log.WarnContext(r.Context(), "ошибка обращения к внешней системе",
			"request_id", reqid.FromContext(r.Context()), "operation", operationOf(r),
			"code", string(sp.code), "err", err.Error())
	}
	problem.Write(w, r, problem.Details{Title: sp.title, Status: sp.status, Code: sp.code, Detail: sp.detail})
}

// operationOf — эндпоинт текущего запроса (для журналов), проставляет
// operationMiddleware.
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
// только имя параметра, без значения.
func (s *Server) paramError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		pf *gen.InvalidParamFormatError
		rp *gen.RequiredParamError
		hc *gen.TooManyValuesForParamError
	)
	switch {
	case errors.As(err, &pf):
		problem.ValidationFailed(w, r, pf.ParamName+": неверный формат")
	case errors.As(err, &rp):
		problem.ValidationFailed(w, r, rp.ParamName+": обязательный параметр")
	case errors.As(err, &hc):
		problem.ValidationFailed(w, r, hc.ParamName+": слишком много значений")
	default:
		problem.ValidationFailed(w, r, "неверные параметры запроса")
	}
}

// problemBody собирает тело ошибки в типе контракта (gen.Problem). Нужно там, где
// обработчик отдаёт не jsonResponse, а сгенерированный тип ответа (409 у цикла,
// 503 у тестового оповещения). Тип — about:blank, request_id — из контекста.
func problemBody(ctx context.Context, status int, code problem.Code, title, detail string) gen.Problem {
	p := gen.Problem{Type: problem.TypeBlank, Title: title, Status: status, Code: string(code)}
	if detail != "" {
		p.Detail = &detail
	}
	if id := reqid.FromContext(ctx); id != "" {
		p.RequestId = &id
	}
	return p
}
