package ipeye

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const accountBalancePath = "/users/account"
const accountBalanceOp = "GET " + accountBalancePath

// AccountBalance хранит сумму IPEYE без преобразования единиц и время чтения.
type AccountBalance struct {
	Amount     string
	ObservedAt time.Time
}

// GetAccountBalance читает баланс только для учётной записи клиента.
func (c *Client) GetAccountBalance(ctx context.Context) (AccountBalance, error) {
	var account struct {
		Login   string          `json:"login"`
		Balance json.RawMessage `json:"balance"`
	}
	if err := c.do(ctx, request{method: http.MethodGet, path: accountBalancePath, retry: true}, &account); err != nil {
		// IPEYE может отразить логин или сумму в тексте ошибки.
		var upstream *Error
		if errors.As(err, &upstream) {
			if upstream.Kind == KindUnexpectedResponse {
				return AccountBalance{}, invalidAccountResponse("неверный формат ответа о балансе")
			}
			return AccountBalance{}, &Error{Op: accountBalanceOp, Kind: upstream.Kind, HTTPStatus: upstream.HTTPStatus}
		}
		return AccountBalance{}, err
	}
	if account.Login == "" || account.Login != c.opts.Login {
		return AccountBalance{}, invalidAccountResponse("IPEYE не подтвердил учётную запись шлюза")
	}
	amount := accountAmount(account.Balance)
	if amount == "" {
		return AccountBalance{}, invalidAccountResponse("IPEYE не вернул числовой баланс в поддерживаемом формате")
	}
	return AccountBalance{Amount: amount, ObservedAt: c.opts.Now().UTC()}, nil
}

func invalidAccountResponse(message string) *Error {
	return &Error{Op: accountBalanceOp, Kind: KindUnexpectedResponse, Message: message}
}

// accountAmount сохраняет десятичные цифры и приводит запись с экспонентой к
// обычной десятичной строке. Предел защищает от раздувания ответа экспонентой.
func accountAmount(raw json.RawMessage) string {
	const maxLength = 1024
	if len(raw) > maxLength {
		return ""
	}
	parts := accountNumber.FindStringSubmatch(string(raw))
	if parts == nil {
		return ""
	}
	if parts[4] == "" {
		return parts[0]
	}
	exponent, err := strconv.Atoi(parts[4])
	if err != nil || exponent < -maxLength || exponent > maxLength {
		return ""
	}
	digits := parts[2] + parts[3]
	point := len(parts[2]) + exponent
	var amount string
	switch {
	case point <= 0:
		amount = "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		amount = digits + strings.Repeat("0", point-len(digits))
	default:
		amount = digits[:point] + "." + digits[point:]
	}
	amount = strings.TrimLeft(amount, "0")
	if amount == "" || amount[0] == '.' {
		amount = "0" + amount
	}
	amount = parts[1] + amount
	if len(amount) > maxLength {
		return ""
	}
	return amount
}

var accountNumber = regexp.MustCompile(`^(-?)(0|[1-9][0-9]*)(?:\.([0-9]+))?(?:[eE]([+-]?[0-9]+))?$`)
