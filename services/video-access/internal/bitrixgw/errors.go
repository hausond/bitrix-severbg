package bitrixgw

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

func bgwEmail(s string) openapi_types.Email { return openapi_types.Email(strings.TrimSpace(s)) }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// problemBody — ответ шлюза об ошибке (RFC 9457).
type problemBody struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// problemError переводит ответ шлюза об ошибке в ошибки, которые ждёт автомат
// (как от прямого клиента):
//
//	400 validation_failed     → KindBadRequest
//	401 unauthorized          → KindUnauthorized
//	403 forbidden_by_guard    → KindMethodNotAllowed (ErrMethodNotAllowed: запись точно не выполнена)
//	404 <entity>_not_found    → KindNotFound (ErrNotFound)
//	409 conflict              → ErrOutcomeUnknown (ключ занят: первая попытка ещё идёт или прервалась)
//	429 upstream_rate_limited → KindQueryLimit (временная, чтение повторяется)
//	502 upstream_unavailable, 500 → KindServer (временная)
//	504 outcome_unknown       → ErrOutcomeUnknown
//
// Тело ответа об ошибке — только код и detail шлюза, без ПДн.
func problemError(what string, resp *http.Response) error {
	var p problemBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&p)
	e := &bitrix.Error{Method: "bitrix-gateway " + what, Code: p.Code, Description: p.Detail, HTTPStatus: resp.StatusCode}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		e.Kind = bitrix.KindBadRequest
	case http.StatusUnauthorized:
		e.Kind = bitrix.KindUnauthorized
	case http.StatusForbidden:
		e.Kind, e.Err = bitrix.KindMethodNotAllowed, bitrix.ErrMethodNotAllowed
	case http.StatusNotFound:
		e.Kind = bitrix.KindNotFound
	case http.StatusConflict, http.StatusGatewayTimeout:
		e.Kind = bitrix.KindTransport
		return fmt.Errorf("%w: %w", bitrix.ErrOutcomeUnknown, e)
	case http.StatusTooManyRequests:
		e.Kind = bitrix.KindQueryLimit
	default:
		if resp.StatusCode >= 500 {
			e.Kind = bitrix.KindServer
		} else {
			e.Kind = bitrix.KindUnexpectedResponse
		}
	}
	return e
}

// transportError — шлюз не ответил (сеть, таймаут). Текст *url.Error содержит
// адрес — в ошибку берётся только причина.
func transportError(what string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return &bitrix.Error{Method: "bitrix-gateway " + what, Kind: bitrix.KindTransport, Err: err}
}
