package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
)

// GetHealthz — процесс жив; зависимости не проверяются.
func (s *Server) GetHealthz(_ context.Context, _ gen.GetHealthzRequestObject) (gen.GetHealthzResponseObject, error) {
	return ok(gen.Health{Status: gen.HealthStatusOk})
}

// GetReadyz — база доступна, вебхук задан, последнее обращение к порталу не
// показало отказа доступа. Портал на каждый /readyz не опрашивается (лимит общий).
func (s *Server) GetReadyz(ctx context.Context, _ gen.GetReadyzRequestObject) (gen.GetReadyzResponseObject, error) {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	checks := []gen.ReadinessCheck{{Name: "db", Ok: true}, {Name: "webhook", Ok: true}}
	if err := s.o.Store.Ping(pctx); err != nil {
		detail := "база недоступна"
		checks[0] = gen.ReadinessCheck{Name: "db", Ok: false, Detail: &detail}
	}
	portalOK, detail := s.o.PortalHealth()
	portal := gen.ReadinessCheck{Name: "portal", Ok: portalOK}
	if detail != "" {
		portal.Detail = &detail
	}
	checks = append(checks, portal)
	out := gen.Readiness{Status: gen.ReadinessStatusOk, Checks: checks}
	status := http.StatusOK
	for _, c := range checks {
		if !c.Ok {
			out.Status, status = gen.ReadinessStatusUnavailable, http.StatusServiceUnavailable
		}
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
