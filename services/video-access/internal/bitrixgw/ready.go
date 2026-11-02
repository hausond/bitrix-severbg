package bitrixgw

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// Ready проверяет готовность шлюза (GET /readyz, без повторов): шлюз сам портал
// на /readyz не опрашивает. Ошибка — без тела ответа.
func (c *Client) Ready(ctx context.Context) error {
	resp, err := c.api.GetReadyz(ctx)
	if err != nil {
		return transportError("readyz", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bitrix-gateway не готов (HTTP %d)", resp.StatusCode)
	}
	return nil
}
