package ipeyegw

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// problemBody — ответ шлюза об ошибке (RFC 9457): код и detail без ПДн.
type problemBody struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// problemError переводит ответ шлюза об ошибке в *ipeye.Error, как от прямого
// клиента. NotApplied — изменение точно не выполнено (повтор безопасен):
//
//	400 validation_failed     → KindValidation, NotApplied
//	401 unauthorized          → KindUnauthorized (токен шлюза), NotApplied
//	403 forbidden_by_guard    → KindMutationNotAllowed (ErrMutationNotAllowed), NotApplied
//	404 pseudo_user_not_found → KindUserNotFound (ErrUserNotFound), NotApplied
//	409 conflict              → создание: KindLoginTaken, NotApplied (логин занят в IPEYE);
//	                            прочие изменения: KindServer — ключ занят, исход неизвестен
//	429 upstream_rate_limited → KindRateLimited, NotApplied (временная)
//	502 upstream_unavailable  → KindServer, у изменений NotApplied (шлюз: точно не выполнено)
//	504 outcome_unknown, 5xx  → KindServer, исход неизвестен
func problemError(op string, write bool, resp *http.Response) error {
	var p problemBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&p)
	e := &ipeye.Error{Op: "ipeye-gateway " + op, HTTPStatus: resp.StatusCode, Message: p.Detail}
	if e.Message == "" {
		e.Message = p.Code
	}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		e.Kind, e.NotApplied = ipeye.KindValidation, true
	case http.StatusUnauthorized:
		e.Kind, e.NotApplied = ipeye.KindUnauthorized, true
	case http.StatusForbidden:
		e.Kind, e.NotApplied, e.Err = ipeye.KindMutationNotAllowed, true, ipeye.ErrMutationNotAllowed
	case http.StatusNotFound:
		e.Kind, e.NotApplied = ipeye.KindUserNotFound, true
	case http.StatusConflict:
		e.Kind = ipeye.KindServer
		if op == "POST /v1/pseudo-users" {
			e.Kind, e.NotApplied = ipeye.KindLoginTaken, true
		}
	case http.StatusTooManyRequests:
		e.Kind, e.NotApplied = ipeye.KindRateLimited, true
	case http.StatusBadGateway:
		e.Kind, e.NotApplied = ipeye.KindServer, write
	default:
		e.Kind = ipeye.KindUnexpectedResponse
		if resp.StatusCode >= 500 {
			e.Kind = ipeye.KindServer
		}
	}
	return e
}

// transportError — шлюз не ответил (сеть, таймаут). Текст *url.Error содержит
// адрес и логин из пути — в ошибку берётся только причина.
func transportError(op string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return &ipeye.Error{Op: "ipeye-gateway " + op, Kind: ipeye.KindTransport, Err: err}
}
