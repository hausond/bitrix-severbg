package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	gateway "bitrix-auto/clients/go/ipeye-gateway"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/store"
)

// IPEYE читает денежный остаток через внутренний API шлюза.
type IPEYE struct {
	HTTP  *http.Client
	URL   string
	Token string
}

func (p IPEYE) FetchBalance(ctx context.Context) (domain.Balance, error) {
	api, err := gateway.NewClientWithResponses(p.URL, gateway.WithHTTPClient(p.HTTP),
		gateway.WithRequestEditorFn(func(ctx context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+p.Token)
			req.Header.Set(reqid.Header, reqid.FromContext(ctx))
			return nil
		}))
	if err != nil {
		return domain.Balance{}, errors.New("не удалось создать клиент ipeye-gateway")
	}
	response, err := api.GetAccountBalanceWithResponse(ctx, &gateway.GetAccountBalanceParams{})
	if err != nil {
		return domain.Balance{}, errors.New("не удалось прочитать ответ ipeye-gateway")
	}
	if status := response.StatusCode(); status != http.StatusOK {
		return domain.Balance{}, fmt.Errorf("ipeye-gateway: HTTP %d", status)
	}
	balance := response.JSON200
	if balance == nil || balance.ObservedAt.IsZero() {
		return domain.Balance{}, errors.New("ipeye-gateway: отсутствует время наблюдения баланса")
	}
	money, err := domain.ParseMoney(balance.Amount, "RUB")
	if err != nil {
		return domain.Balance{}, fmt.Errorf("ipeye-gateway: некорректная сумма: %w", err)
	}
	return domain.Balance{
		Money:       &money,
		Observation: domain.Observation{Source: store.ProviderSource, ObservedAt: balance.ObservedAt},
	}, nil
}
