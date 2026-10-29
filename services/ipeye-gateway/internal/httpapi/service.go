package httpapi

import (
	"bytes"
	"context"
	"net/http"

	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
)

// GetHealthz — процесс жив; зависимости не проверяются.
func (s *Server) GetHealthz(_ context.Context, _ gen.GetHealthzRequestObject) (gen.GetHealthzResponseObject, error) {
	return ok(gen.Health{Status: gen.HealthStatusOk})
}

// GetReadyz — база доступна, вход в API выполняется (по сети — только когда
// токена нет или он истекает), вход в веб-ЛК не приостановлен после отказа.
// Веб-ЛК на /readyz не опрашивается: каждое действие в нём — 3 с очереди.
func (s *Server) GetReadyz(ctx context.Context, _ gen.GetReadyzRequestObject) (gen.GetReadyzResponseObject, error) {
	rctx, cancel := context.WithTimeout(ctx, s.o.ReadyTimeout)
	defer cancel()
	checks := []gen.ReadinessCheck{
		check("db", s.o.Store.Ping(rctx), "база недоступна"),
		check("api", s.o.API.Ready(rctx), "вход в API IPEYE не выполняется"),
	}
	lk := gen.ReadinessCheck{Name: "lk", Ok: true}
	if blocked, detail := s.o.LK.LoginBlocked(); blocked {
		lk.Ok, lk.Detail = false, &detail
	}
	checks = append(checks, lk)
	out := gen.Readiness{Status: gen.ReadinessStatusOk, Checks: checks}
	status := http.StatusOK
	for _, c := range checks {
		if !c.Ok {
			out.Status, status = gen.ReadinessStatusUnavailable, http.StatusServiceUnavailable
		}
	}
	return newJSON(status, out)
}

// check — итог одной проверки; detail — без текста ошибки (в нём может быть адрес).
func check(name string, err error, detail string) gen.ReadinessCheck {
	if err == nil {
		return gen.ReadinessCheck{Name: name, Ok: true}
	}
	return gen.ReadinessCheck{Name: name, Ok: false, Detail: &detail}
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
