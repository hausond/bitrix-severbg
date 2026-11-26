package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

// Mango читает баланс виртуальной АТС MANGO OFFICE.
type Mango struct {
	HTTP     *http.Client
	BaseURL  string
	APIKey   string
	APISalt  string
	Location *time.Location
}

// FetchBalance получает баланс и время его актуальности.
func (c Mango) FetchBalance(ctx context.Context) (domain.Balance, error) {
	const payload = "{}"
	sum := sha256.Sum256([]byte(c.APIKey + payload + c.APISalt))
	form := url.Values{
		"json":         {payload},
		"vpbx_api_key": {c.APIKey},
		"sign":         {hex.EncodeToString(sum[:])},
	}
	var response struct {
		Result     int         `json:"result"`
		Balance    json.Number `json:"balance"`
		Currency   string      `json:"currency"`
		ResponseAt string      `json:"response_at"`
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/vpbx/account/balance"
	if err := postForm(ctx, c.HTTP, endpoint, form, &response); err != nil {
		return domain.Balance{}, err
	}
	if response.Result != 1000 {
		return domain.Balance{}, errRejected
	}
	at, err := parseMangoTime(response.ResponseAt, c.Location)
	if err != nil {
		return domain.Balance{}, err
	}
	money, err := domain.ParseMoneyRounded(response.Balance.String(), response.Currency)
	if err != nil {
		return domain.Balance{EffectiveAt: &at}, fmt.Errorf("некорректная или неизвестная сумма баланса: %w", err)
	}
	return domain.Balance{Money: &money, EffectiveAt: &at}, nil
}

func parseMangoTime(value string, location *time.Location) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, time.DateTime + "Z07:00", time.DateTime + " Z07:00"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at.UTC(), nil
		}
	}
	if location != nil {
		if at, err := time.ParseInLocation(time.DateTime, value, location); err == nil &&
			at.Format(time.DateTime) == value {
			return at.UTC(), nil
		}
	}
	return time.Time{}, errors.New("некорректное время актуальности баланса MANGO OFFICE")
}
