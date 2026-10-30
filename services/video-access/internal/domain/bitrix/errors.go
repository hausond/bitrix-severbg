package bitrix

import (
	"errors"
	"fmt"
	"strings"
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
)

// Сигнальные ошибки для errors.Is.
var (
	ErrMethodNotAllowed   = errors.New("метод запрещён whitelist-ом (на этом этапе разрешено только чтение)")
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
}

// Error — типизированная ошибка вызова метода Битрикс24.
// Секретов не содержит: адаптер шлюза кладёт в неё только код и текст problem+json.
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

// Retryable — можно ли повторить запрос. Все разрешённые методы только читают,
// поэтому повтор после неоднозначной ошибки (сеть, 5xx) безопасен.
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
		return "проверьте VIDEO_ACCESS_BITRIX_GW_TOKEN: шлюз не принял токен вызывающего"
	case KindAccessDenied:
		return "у пользователя, от имени которого создан вебхук, нет доступа к этим данным в CRM"
	case KindBlocked:
		return "портал заблокировал REST-запросы из-за перегрузки; обратитесь в поддержку Битрикс24"
	case KindQueryLimit, KindOperationTimeLimit:
		return "портал ограничил запросы; попробуйте позже"
	}
	return ""
}

// ErrOutcomeUnknown — исход записи неизвестен (сеть, таймаут, 5xx после отправки):
// повторять вслепую нельзя — сначала проверить портал.
var ErrOutcomeUnknown = errors.New("исход записи неизвестен: проверьте портал, повторять вслепую нельзя")

// ErrFileTooLarge — файл больше заданного предела.
var ErrFileTooLarge = errors.New("файл слишком большой")
