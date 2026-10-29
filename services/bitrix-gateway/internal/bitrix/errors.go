package bitrix

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	b24 "github.com/bitrix24/b24gosdk"
)

// Kind — класс ошибки Битрикс24. По нему решается, повторять ли запрос,
// и что подсказать пользователю.
type Kind int

const (
	KindUnknown            Kind = iota
	KindMethodNotAllowed        // метод не входит в whitelist (защита от изменяющих вызовов)
	KindQueryLimit              // QUERY_LIMIT_EXCEEDED, HTTP 503: превышена частота запросов
	KindOperationTimeLimit      // OPERATION_TIME_LIMIT, HTTP 429: превышен лимит ресурсоёмкости метода
	KindUnauthorized            // неверный/просроченный вебхук
	KindInsufficientScope       // у вебхука нет нужного права (scope)
	KindAccessDenied            // у пользователя вебхука нет доступа к данным
	KindNotFound                // сущность не найдена
	KindMethodNotFound          // метод не существует на портале
	KindBadRequest              // прочие ошибки запроса (HTTP 400)
	KindServer                  // 5xx без кода — шлюз/прокси, результат неизвестен
	KindTransport               // сеть, таймаут, TLS
	KindUnexpectedResponse      // ответ пришёл, но формат не тот, что ожидался
	KindBlocked                 // OVERLOAD_LIMIT: портал заблокировал REST-запросы, повтор бесполезен
	KindRateLimited             // очередь общего лимита шлюза не дождалась слота: запрос не отправлялся
)

// Сигнальные ошибки для errors.Is.
var (
	ErrMethodNotAllowed   = errors.New("метод запрещён whitelist-ом шлюза")
	ErrQueryLimit         = errors.New("превышен лимит частоты запросов (QUERY_LIMIT_EXCEEDED)")
	ErrOperationTimeLimit = errors.New("превышен лимит ресурсоёмкости метода (OPERATION_TIME_LIMIT)")
	ErrUnauthorized       = errors.New("вебхук не принят порталом")
	ErrInsufficientScope  = errors.New("у вебхука нет нужных прав (scope)")
	ErrAccessDenied       = errors.New("доступ запрещён")
	ErrNotFound           = errors.New("не найдено")
	ErrMethodNotFound     = errors.New("метод не найден")
	ErrBadRequest         = errors.New("некорректный запрос")
	ErrServer             = errors.New("ошибка сервера")
	ErrTransport          = errors.New("сетевая ошибка")
	ErrUnexpectedResponse = errors.New("неожиданный формат ответа")
	ErrBlocked            = errors.New("REST-запросы заблокированы порталом (OVERLOAD_LIMIT)")
	ErrRateLimited        = errors.New("очередь общего лимита запросов к порталу переполнена")
)

var kindSentinels = map[Kind]error{
	KindMethodNotAllowed:   ErrMethodNotAllowed,
	KindQueryLimit:         ErrQueryLimit,
	KindOperationTimeLimit: ErrOperationTimeLimit,
	KindUnauthorized:       ErrUnauthorized,
	KindInsufficientScope:  ErrInsufficientScope,
	KindAccessDenied:       ErrAccessDenied,
	KindNotFound:           ErrNotFound,
	KindMethodNotFound:     ErrMethodNotFound,
	KindBadRequest:         ErrBadRequest,
	KindServer:             ErrServer,
	KindTransport:          ErrTransport,
	KindUnexpectedResponse: ErrUnexpectedResponse,
	KindBlocked:            ErrBlocked,
	KindRateLimited:        ErrRateLimited,
}

// Error — типизированная ошибка вызова метода Битрикс24.
// Не содержит URL вебхука: текст причины проходит через redact.
type Error struct {
	Method      string
	Kind        Kind
	Code        string // код ошибки портала, например QUERY_LIMIT_EXCEEDED; пуст для сетевых ошибок
	Description string
	HTTPStatus  int
	Err         error // исходная ошибка (уже без секретов)
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("битрикс24: ")
	b.WriteString(e.Method)
	b.WriteString(": ")
	switch {
	case e.Code != "":
		b.WriteString(e.Code)
		if e.Description != "" {
			b.WriteString(": ")
			b.WriteString(e.Description)
		}
	case e.Description != "":
		b.WriteString(e.Description)
	case e.Err != nil:
		b.WriteString(e.Err.Error())
	default:
		if s, ok := kindSentinels[e.Kind]; ok {
			b.WriteString(s.Error())
		} else {
			b.WriteString("неизвестная ошибка")
		}
	}
	if e.HTTPStatus != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.HTTPStatus)
	}
	return b.String()
}

// Is позволяет сравнивать ошибку с сигнальными ErrXxx через errors.Is.
func (e *Error) Is(target error) bool {
	s, ok := kindSentinels[e.Kind]
	return ok && s == target
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable — можно ли повторить чтение. Записи не повторяются никогда
// (Client.writeOnce): повтор после неоднозначной ошибки создал бы дубль.
func (e *Error) Retryable() bool {
	switch e.Kind {
	case KindQueryLimit, KindOperationTimeLimit, KindServer, KindTransport:
		return true
	}
	return false
}

// Hint — подсказка пользователю, что делать с ошибкой.
func (e *Error) Hint() string {
	switch e.Kind {
	case KindInsufficientScope:
		return "добавьте вебхуку права crm и user (Разработчикам → Другое → Входящий вебхук → Настройка прав)"
	case KindUnauthorized:
		return "проверьте BITRIX_GW_WEBHOOK_URL: вебхук мог быть удалён или пересоздан"
	case KindAccessDenied:
		return "у пользователя, от имени которого создан вебхук, нет доступа к этим данным в CRM"
	case KindBlocked:
		return "портал заблокировал REST-запросы из-за перегрузки; обратитесь в поддержку Битрикс24"
	case KindQueryLimit, KindOperationTimeLimit:
		return "портал ограничил запросы; попробуйте позже или уменьшите BITRIX_GW_RATE"
	}
	return ""
}

// classifyCode определяет класс ошибки по коду портала и HTTP-статусу.
// Код важнее статуса: OVERLOAD_LIMIT и QUERY_LIMIT_EXCEEDED оба приходят с 503.
func classifyCode(code, description string, status int) Kind {
	switch strings.ToUpper(code) {
	case "QUERY_LIMIT_EXCEEDED":
		return KindQueryLimit
	case "OPERATION_TIME_LIMIT":
		return KindOperationTimeLimit
	case "OVERLOAD_LIMIT":
		return KindBlocked
	case "INSUFFICIENT_SCOPE":
		return KindInsufficientScope
	case "ACCESS_DENIED":
		return KindAccessDenied
	case "INVALID_CREDENTIALS", "EXPIRED_TOKEN", "INVALID_TOKEN", "NO_AUTH_FOUND", "WRONG_AUTH_TYPE", "INVALID_GRANT":
		return KindUnauthorized
	case "ERROR_METHOD_NOT_FOUND", "METHOD_NOT_FOUND":
		return KindMethodNotFound
	case "NOT_FOUND":
		return KindNotFound
	case "":
		if strings.Contains(strings.ToLower(description), "not found") {
			return KindNotFound
		}
		switch {
		case status == http.StatusTooManyRequests:
			return KindQueryLimit
		case status == http.StatusUnauthorized:
			return KindUnauthorized
		case status == http.StatusForbidden:
			return KindAccessDenied
		case status == http.StatusNotFound:
			return KindNotFound
		case status >= 500:
			return KindServer
		case status == http.StatusBadRequest:
			return KindBadRequest
		}
		return KindUnknown
	}
	switch {
	case status >= 500:
		// Код есть, но статус серверный (например INTERNAL_SERVER_ERROR) —
		// для чтения повтор безопасен, для записи исход неизвестен.
		return KindServer
	case status == http.StatusBadRequest:
		return KindBadRequest
	}
	return KindUnknown
}

// classify превращает ошибку SDK в *Error. redact вычищает секреты из текста.
func classify(method string, err error, redact func(string) string) *Error {
	var own *Error
	if errors.As(err, &own) {
		return own
	}
	if errors.Is(err, ErrMethodNotAllowed) {
		return &Error{Method: method, Kind: KindMethodNotAllowed, Err: ErrMethodNotAllowed}
	}

	var apiErr *b24.APIError
	if errors.As(err, &apiErr) {
		desc := apiErr.Description
		if apiErr.Code == "" && desc == "" {
			// Ответ без JSON-кода (например HTML от прокси) — тело не показываем целиком.
			desc = http.StatusText(apiErr.HTTPStatus)
		}
		return &Error{
			Method:      method,
			Kind:        classifyCode(apiErr.Code, desc, apiErr.HTTPStatus),
			Code:        apiErr.Code,
			Description: redact(desc),
			HTTPStatus:  apiErr.HTTPStatus,
		}
	}

	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return &Error{Method: method, Kind: KindUnexpectedResponse, Err: errors.New(redact(err.Error()))}
	}

	return &Error{Method: method, Kind: KindTransport, Err: errors.New(redact(err.Error()))}
}

// unexpected — ошибка разбора успешного ответа.
func unexpected(method string, format string, args ...any) *Error {
	return &Error{Method: method, Kind: KindUnexpectedResponse, Err: fmt.Errorf(format, args...)}
}
