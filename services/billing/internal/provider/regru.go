package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"bitrix-auto/services/billing/internal/domain"
)

// Regru читает баланс и список услуг Рег.ру.
type Regru struct {
	HTTP     *http.Client
	BaseURL  string
	Username string
	Password string
}

// FetchBalance получает сумму предоплаты в рублях.
func (c Regru) FetchBalance(ctx context.Context) (domain.Balance, error) {
	var answer struct {
		Prepay   json.Number `json:"prepay"`
		Currency string      `json:"currency"`
	}
	if err := c.call(ctx, "user/get_balance", url.Values{"currency": {"RUR"}}, &answer); err != nil {
		return domain.Balance{}, err
	}
	if answer.Currency == "RUR" {
		answer.Currency = "RUB"
	}
	money, err := balanceMoney(answer.Prepay, answer.Currency)
	return domain.Balance{Money: money}, err
}

// FetchServices получает активные услуги всех типов.
func (c Regru) FetchServices(ctx context.Context) ([]domain.Service, error) {
	var answer struct {
		Services []struct {
			ID             json.Number `json:"service_id"`
			Type           string      `json:"servtype"`
			DomainName     *string     `json:"dname"`
			ExpirationDate *string     `json:"expiration_date"`
			Result         string      `json:"result"`
			ErrorCode      string      `json:"error_code"`
		} `json:"services"`
	}
	if err := c.call(ctx, "service/get_list", url.Values{}, &answer); err != nil {
		return nil, err
	}
	if answer.Services == nil {
		return nil, errResponse
	}
	services := make([]domain.Service, 0, len(answer.Services))
	for _, entry := range answer.Services {
		if entry.ErrorCode != "" || (entry.Result != "" && entry.Result != "success") {
			return nil, errRejected
		}
		id, err := strconv.ParseUint(entry.ID.String(), 10, 64)
		if err != nil || id == 0 {
			return nil, errResponse
		}
		services = append(services, domain.Service{
			ServiceID: strconv.FormatUint(id, 10), Type: entry.Type,
			DomainName: nonEmpty(entry.DomainName), ExpirationDate: nonEmpty(entry.ExpirationDate),
		})
	}
	return services, nil
}

func nonEmpty(value *string) *string {
	if value != nil && *value == "" {
		return nil
	}
	return value
}

func (c Regru) call(ctx context.Context, method string, form url.Values, answer any) error {
	form.Set("username", c.Username)
	form.Set("password", c.Password)
	form.Set("output_format", "json")
	var response struct {
		Result string          `json:"result"`
		Answer json.RawMessage `json:"answer"`
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/" + method
	if err := postForm(ctx, c.HTTP, endpoint, form, &response); err != nil {
		return err
	}
	if response.Result != "success" {
		return errRejected
	}
	if json.Unmarshal(response.Answer, answer) != nil {
		return errResponse
	}
	return nil
}
