package ipeyegw

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// Ready проверяет готовность шлюза (GET /readyz, без повторов): шлюз сам IPEYE
// на /readyz не опрашивает. Ошибка — без тела ответа.
func (c *Client) Ready(ctx context.Context) error {
	resp, err := c.api.GetReadyz(ctx)
	if err != nil {
		return transportError("readyz", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ipeye-gateway не готов (HTTP %d)", resp.StatusCode)
	}
	return nil
}
