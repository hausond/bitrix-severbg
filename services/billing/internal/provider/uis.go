package provider

import (
	"context"
	"encoding/json"
	"net/http"

	"bitrix-auto/services/billing/internal/domain"
)

// UIS читает баланс аккаунта через Data API.
type UIS struct {
	HTTP      *http.Client
	URL       string
	Token     string
	AccountID string
	Currency  string
}

// FetchBalance получает денежный баланс аккаунта без бонусов.
func (c UIS) FetchBalance(ctx context.Context) (domain.Balance, error) {
	const requestID = 1
	type params struct {
		Token string `json:"access_token"`
	}
	request := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  params `json:"params"`
	}{"2.0", requestID, "get.account", params{c.Token}}
	payload, err := json.Marshal(request)
	if err != nil {
		return domain.Balance{}, errResponse
	}
	var response struct {
		JSONRPC string    `json:"jsonrpc"`
		ID      int       `json:"id"`
		Error   *struct{} `json:"error"`
		Result  struct {
			Data []struct {
				AppID    json.Number `json:"app_id"`
				Balance  json.Number `json:"balance"`
				Currency string      `json:"currency"`
			} `json:"data"`
		} `json:"result"`
	}
	if err := post(ctx, c.HTTP, c.URL, "application/json; charset=UTF-8", string(payload), &response); err != nil {
		return domain.Balance{}, err
	}
	if response.Error != nil {
		return domain.Balance{}, errRejected
	}
	if response.JSONRPC != "2.0" || response.ID != requestID || len(response.Result.Data) != 1 {
		return domain.Balance{}, errResponse
	}
	account := response.Result.Data[0]
	if account.AppID.String() != c.AccountID {
		return domain.Balance{}, errResponse
	}
	unit := account.Currency
	if unit == "" {
		unit = c.Currency
	}
	money, err := balanceMoney(account.Balance, unit)
	return domain.Balance{Money: money}, err
}
