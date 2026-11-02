package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/config"
)

// Healthcheck — проверка запущенного сервиса для HEALTHCHECK образа: GET /healthz
// по адресу VIDEO_ACCESS_HTTP_ADDR (иначе — адрес по умолчанию; 0.0.0.0 →
// 127.0.0.1). 0 — ответ 200.
func Healthcheck(ctx context.Context, stderr io.Writer) int {
	addr := strings.TrimSpace(os.Getenv(config.EnvHTTPAddr))
	if addr == "" {
		addr = config.Default().Service.HTTPAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", config.EnvHTTPAddr+": ожидается хост:порт")
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "healthcheck: /healthz", resp.StatusCode)
		return 1
	}
	return 0
}
