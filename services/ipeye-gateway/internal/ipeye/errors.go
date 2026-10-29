package ipeye

import (
	"errors"
	"fmt"
	"strings"
)

// Kind — класс ошибки IPEYE: по нему решается, повторять ли запрос.
type Kind int

const (
	KindUnknown            Kind = iota
	KindMutationNotAllowed      // изменяющий вызов запрещён защитой (логин не из тестовых, режим записи не all)
	KindUserNotFound            // псевдопользователя с таким логином нет в ЛК
	KindUnauthorized            // логин/пароль ЛК не приняты (HTTP 401)
	KindForbidden               // HTTP 403
	KindNotFound                // HTTP 404 (IPEYE так отвечает и на неверный путь/метод)
	KindBadRequest              // HTTP 400
	KindNotImplemented          // HTTP 501: неверный тип запроса
	KindRateLimited             // HTTP 429
	KindServer                  // 5xx: результат неизвестен
	KindTransport               // сеть, таймаут, TLS
	KindUnexpectedResponse      // ответ пришёл, но формат не тот
	KindCaptcha                 // веб-ЛК требует капчу при входе (не обходится)
	KindLoginTaken              // веб-ЛК: логин уже занят
	KindSpecialAccess           // у псевдопользователя специальные права — сервис его не меняет
	KindValidation              // веб-ЛК отклонил поля формы (сохранения не было)
)

// Сигнальные ошибки для errors.Is.
var (
	ErrMutationNotAllowed = errors.New("изменяющий вызов IPEYE запрещён защитой: режим записи не all, логин не из тестовых")
	ErrUserNotFound       = errors.New("псевдопользователь не найден")
	ErrUnauthorized       = errors.New("IPEYE не принял логин/пароль ЛК")
	ErrForbidden          = errors.New("доступ запрещён")
	ErrNotFound           = errors.New("не найдено (или неверный метод)")
	ErrBadRequest         = errors.New("некорректный запрос")
	ErrNotImplemented     = errors.New("неверный тип запроса")
	ErrRateLimited        = errors.New("превышена частота запросов")
	ErrServer             = errors.New("ошибка сервера IPEYE")
	ErrTransport          = errors.New("сетевая ошибка")
	ErrUnexpectedResponse = errors.New("неожиданный формат ответа")
	ErrCaptcha            = errors.New("ЛК IPEYE требует капчу при входе: войдите в ЛК вручную в браузере; автоматический вход приостановлен")
	ErrLoginTaken         = errors.New("логин уже занят")
	ErrSpecialAccess      = errors.New("у псевдопользователя включены специальные права (администрирование, все устройства, бухгалтерия, баланс) — сервис его не меняет")
	ErrValidation         = errors.New("ЛК отклонил поля формы")
)

var kindSentinels = map[Kind]error{
	KindMutationNotAllowed: ErrMutationNotAllowed,
	KindUserNotFound:       ErrUserNotFound,
	KindUnauthorized:       ErrUnauthorized,
	KindForbidden:          ErrForbidden,
	KindNotFound:           ErrNotFound,
	KindBadRequest:         ErrBadRequest,
	KindNotImplemented:     ErrNotImplemented,
	KindRateLimited:        ErrRateLimited,
	KindServer:             ErrServer,
	KindTransport:          ErrTransport,
	KindUnexpectedResponse: ErrUnexpectedResponse,
	KindCaptcha:            ErrCaptcha,
	KindLoginTaken:         ErrLoginTaken,
	KindSpecialAccess:      ErrSpecialAccess,
	KindValidation:         ErrValidation,
}

// Error — ошибка вызова IPEYE. Без секретов: логин/пароль ЛК и токены
// вычищаются из текста, логины жильцов в текст попадают только маскированными.
type Error struct {
	Op         string // например "GET /users/members"
	Kind       Kind
	HTTPStatus int
	Message    string // message из ответа IPEYE (уже без секретов)
	Err        error
	// NotApplied — изменение точно не выполнено (отказ до отправки, проверка полей,
	// перепроверка после сбоя): повтор безопасен.
	NotApplied bool
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("ipeye: ")
	b.WriteString(e.Op)
	b.WriteString(": ")
	switch {
	case e.Message != "":
		b.WriteString(e.Message)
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

// Is позволяет сравнивать с сигнальными ErrXxx через errors.Is.
func (e *Error) Is(target error) bool {
	s, ok := kindSentinels[e.Kind]
	return ok && s == target
}

func (e *Error) Unwrap() error { return e.Err }

// Temporary — сбой связи или сервиса, а не ошибка запроса: заявка не виновата,
// повтор позже уместен (неверный пароль ЛК — тоже: его исправляют в .env).
func (e *Error) Temporary() bool {
	switch e.Kind {
	case KindRateLimited, KindServer, KindTransport, KindUnauthorized, KindCaptcha:
		return true
	}
	return false
}

// IsNotApplied — изменение точно не выполнено (см. Error.NotApplied); отказ
// защиты изменяющих вызовов — тоже.
func IsNotApplied(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.NotApplied || e.Kind == KindMutationNotAllowed)
}

// notApplied помечает ошибку, случившуюся до отправки изменения (чтение списков,
// проверка полей мастера): изменение точно не выполнено. Ошибки контекста и
// чужие ошибки не меняются.
func notApplied(err error) error {
	var e *Error
	if errors.As(err, &e) {
		e.NotApplied = true
	}
	return err
}

// retryable — можно ли сразу повторить запрос внутри клиента.
func (e *Error) retryable() bool {
	switch e.Kind {
	case KindRateLimited, KindServer, KindTransport:
		return true
	}
	return false
}

// IsTemporary — ошибка IPEYE, после которой стоит повторить позже.
func IsTemporary(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Temporary()
}

func classifyStatus(status int) Kind {
	switch {
	case status == 400:
		return KindBadRequest
	case status == 401:
		return KindUnauthorized
	case status == 403:
		return KindForbidden
	case status == 404:
		return KindNotFound
	case status == 429:
		return KindRateLimited
	case status == 501:
		return KindNotImplemented
	case status >= 500:
		return KindServer
	}
	return KindUnknown
}
