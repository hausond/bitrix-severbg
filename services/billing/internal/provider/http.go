// Package provider содержит HTTP-адаптеры чтения биллинга внешних поставщиков.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
)

const (
	formContentType  = "application/x-www-form-urlencoded"
	maxResponseBytes = 4 << 20
)

var (
	errResponse = errors.New("некорректный ответ API")
	errRejected = errors.New("API отклонил запрос")
)

func post(ctx context.Context, client *http.Client, endpoint, contentType, body string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return errors.New("не удалось сформировать запрос API")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if id := reqid.FromContext(ctx); id != "" {
		req.Header.Set(reqid.Header, id)
	}
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return context.DeadlineExceeded
		default:
			return errors.New("сбой HTTP-запроса к API")
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP-статус API %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(raw) > maxResponseBytes || json.Unmarshal(raw, dst) != nil {
		return errResponse
	}
	return nil
}

func postForm(ctx context.Context, client *http.Client, endpoint string, values url.Values, dst any) error {
	return post(ctx, client, endpoint, formContentType, values.Encode(), dst)
}

func balanceMoney(amount json.Number, currency string) (*domain.Money, error) {
	money, err := domain.ParseMoney(amount.String(), currency)
	if err != nil {
		return nil, fmt.Errorf("некорректная или неизвестная сумма баланса: %w", err)
	}
	return &money, nil
}
