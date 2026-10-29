package problem

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"bitrix-auto/libs/go/reqid"
)

// ContentType — тип тела ответа об ошибке.
const ContentType = "application/problem+json"

// TypeBlank — значение поля type: отдельных страниц с описанием ошибок нет.
const TypeBlank = "about:blank"

// Code — стабильный код ошибки (стандарт §6.4). Переименовывать нельзя: на него
// завязаны клиенты.
type Code string

// Коды ошибок стандарта §6.4. «Не найдено» — NotFoundCode(<entity>).
const (
	CodeValidationFailed    Code = "validation_failed"
	CodeUnauthorized        Code = "unauthorized"
	CodeForbiddenByGuard    Code = "forbidden_by_guard"
	CodeConflict            Code = "conflict"
	CodePayloadTooLarge     Code = "payload_too_large"
	CodeUpstreamRateLimited Code = "upstream_rate_limited"
	CodeUpstreamUnavailable Code = "upstream_unavailable"
	CodeOutcomeUnknown      Code = "outcome_unknown"
	CodeInternal            Code = "internal"
)

// NotFoundCode — код «не найдено» для сущности entity в snake_case:
// NotFoundCode("deal") = "deal_not_found".
func NotFoundCode(entity string) Code {
	return Code(entity + "_not_found")
}

// Details — тело ответа об ошибке.
type Details struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Code      Code   `json:"code"`
	Detail    string `json:"detail,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// Write отправляет ответ d. Пустой Type заменяется на about:blank, пустой
// RequestID — на X-Request-ID из context запроса (см. пакет reqid).
func Write(w http.ResponseWriter, r *http.Request, d Details) {
	if d.Type == "" {
		d.Type = TypeBlank
	}
	if d.RequestID == "" {
		d.RequestID = reqid.FromContext(r.Context())
	}
	body, err := json.Marshal(d)
	if err != nil {
		// Details состоит из строк и чисел — сюда не попадаем.
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(d.Status)
	// Ошибка записи — клиент отключился; сообщить уже некому.
	_, _ = w.Write(body)
}

// ValidationFailed — 400: запрос не прошёл проверку; detail — что именно не так.
func ValidationFailed(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Неверный запрос", Status: http.StatusBadRequest, Code: CodeValidationFailed, Detail: detail})
}

// Unauthorized — 401: нет токена или он неверный. Выставляет WWW-Authenticate.
func Unauthorized(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	Write(w, r, Details{Title: "Требуется авторизация", Status: http.StatusUnauthorized, Code: CodeUnauthorized})
}

// ForbiddenByGuard — 403: действие запрещено защитой (политика вызывающего,
// режим записи, whitelist, тестовые объекты).
func ForbiddenByGuard(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Действие запрещено защитой", Status: http.StatusForbidden, Code: CodeForbiddenByGuard, Detail: detail})
}

// NotFound — 404 с кодом <entity>_not_found; title — по сущности («Сделка не найдена»).
func NotFound(w http.ResponseWriter, r *http.Request, entity, title, detail string) {
	Write(w, r, Details{Title: title, Status: http.StatusNotFound, Code: NotFoundCode(entity), Detail: detail})
}

// Conflict — 409: конфликт состояния (например, ключ идемпотентности с другим телом).
func Conflict(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Конфликт состояния", Status: http.StatusConflict, Code: CodeConflict, Detail: detail})
}

// PayloadTooLarge — 413: тело запроса больше допустимого; detail — предел.
func PayloadTooLarge(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Тело запроса слишком большое", Status: http.StatusRequestEntityTooLarge,
		Code: CodePayloadTooLarge, Detail: detail})
}

// UpstreamRateLimited — 429: лимит внешней системы; Retry-After — retryAfter,
// округлённое вверх до секунды (не меньше 1 с).
func UpstreamRateLimited(w http.ResponseWriter, r *http.Request, retryAfter time.Duration, detail string) {
	sec := int64(math.Ceil(retryAfter.Seconds()))
	if sec < 1 {
		sec = 1
	}
	w.Header().Set("Retry-After", strconv.FormatInt(sec, 10))
	Write(w, r, Details{Title: "Лимит запросов внешней системы", Status: http.StatusTooManyRequests,
		Code: CodeUpstreamRateLimited, Detail: detail})
}

// UpstreamUnavailable — 502: внешняя система недоступна, запись точно не выполнена.
func UpstreamUnavailable(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Внешняя система недоступна", Status: http.StatusBadGateway,
		Code: CodeUpstreamUnavailable, Detail: detail})
}

// OutcomeUnknown — 504: исход записи неизвестен; клиент не повторяет, а проверяет состояние.
func OutcomeUnknown(w http.ResponseWriter, r *http.Request, detail string) {
	Write(w, r, Details{Title: "Исход записи неизвестен", Status: http.StatusGatewayTimeout,
		Code: CodeOutcomeUnknown, Detail: detail})
}

// Internal — 500 без деталей реализации; причину логирует вызывающий.
func Internal(w http.ResponseWriter, r *http.Request) {
	Write(w, r, Details{Title: "Внутренняя ошибка", Status: http.StatusInternalServerError, Code: CodeInternal})
}
