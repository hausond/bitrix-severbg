package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strconv"

	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
)

// GetHealthz — процесс жив; зависимости не проверяются.
func (s *Server) GetHealthz(_ context.Context, _ gen.GetHealthzRequestObject) (gen.GetHealthzResponseObject, error) {
	return newJSON(http.StatusOK, gen.Health{Status: gen.HealthStatusOk})
}

// GetReadyz — база доступна. Других зависимостей на этапе каркаса нет.
func (s *Server) GetReadyz(ctx context.Context, _ gen.GetReadyzRequestObject) (gen.GetReadyzResponseObject, error) {
	check := gen.ReadinessCheck{Name: "db", Ok: true}
	out := gen.Readiness{Status: gen.Ok}
	status := http.StatusOK
	if err := s.o.Store.Ping(ctx); err != nil {
		// Текст ошибки в ответ не попадает: в нём может быть путь к базе.
		detail := "база недоступна"
		check.Ok, check.Detail = false, &detail
		out.Status, status = gen.Unavailable, http.StatusServiceUnavailable
	}
	out.Checks = []gen.ReadinessCheck{check}
	// Старые пароли открытым текстом (ключа шифрования нет) — предупреждение, не ошибка.
	if n, err := s.o.Store.CountLegacyPasswords(ctx); err == nil && n > 0 {
		warn := "пароли машин хранятся открытым текстом: " + strconv.Itoa(n) + " шт.; задайте PC_ADMIN_SECRET_KEY"
		out.Checks = append(out.Checks, gen.ReadinessCheck{Name: "secrets", Ok: true, Detail: &warn})
	}
	return newJSON(status, out)
}

// metricsResponse — метрики в текстовом формате Prometheus.
type metricsResponse struct{ body []byte }

// VisitGetMetricsResponse пишет метрики.
func (m metricsResponse) VisitGetMetricsResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(m.body)
	return err
}

// GetMetrics — метрики Prometheus.
func (s *Server) GetMetrics(_ context.Context, _ gen.GetMetricsRequestObject) (gen.GetMetricsResponseObject, error) {
	var b bytes.Buffer
	if err := s.o.Metrics.WriteText(&b); err != nil {
		return nil, err
	}
	return metricsResponse{body: b.Bytes()}, nil
}
