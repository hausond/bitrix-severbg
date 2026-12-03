package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
)

// GetHealthz — процесс жив; зависимости не проверяются (liveness).
func (s *Server) GetHealthz(_ context.Context, _ gen.GetHealthzRequestObject) (gen.GetHealthzResponseObject, error) {
	return ok(gen.Health{Status: "ok"})
}

// GetReadyz — готовность к работе (readiness): доступны база, источник панелей и
// (если оповещения настроены) MAX. Проверки идут параллельно под общим сроком
// ReadyTimeout, чтобы недоступная зависимость не растягивала ответ. Любая неудача
// — 503: шлюз не должен получать трафик, пока не может читать панели или писать.
func (s *Server) GetReadyz(ctx context.Context, _ gen.GetReadyzRequestObject) (gen.GetReadyzResponseObject, error) {
	rctx, cancel := context.WithTimeout(ctx, s.o.ReadyTimeout)
	defer cancel()

	checks := []gen.DependencyCheck{
		readinessCheck(gen.Db, s.o.Store.Ping(rctx), "база недоступна"),
		readinessCheck(gen.Panel, s.o.Source.Ready(rctx), "источник списка панелей недоступен"),
	}
	if s.o.Discovery != nil {
		if failed := s.o.Discovery.Ready(rctx); len(failed) > 0 {
			detail := "источники камер недоступны: " + strings.Join(failed, ", ")
			for _, name := range failed {
				checks = append(checks, gen.DependencyCheck{Name: gen.DependencyCheckName(name), Ok: false, Detail: &detail})
			}
		}
	}
	if s.o.Sender != nil {
		checks = append(checks, readinessCheck(gen.Max, s.o.Sender.Me(rctx), "MAX не отвечает или токен бота не принят"))
	}

	out := gen.Readiness{Status: gen.Ok, Checks: checks}
	status := http.StatusOK
	for _, c := range checks {
		if !c.Ok {
			out.Status, status = gen.Unavailable, http.StatusServiceUnavailable
		}
	}
	return newJSON(status, out)
}

// readinessCheck — итог одной проверки; detail без текста ошибки (в нём может
// быть адрес панели).
func readinessCheck(name gen.DependencyCheckName, err error, detail string) gen.DependencyCheck {
	if err == nil {
		return gen.DependencyCheck{Name: name, Ok: true}
	}
	return gen.DependencyCheck{Name: name, Ok: false, Detail: &detail}
}

// GetMetrics — метрики в текстовом формате Prometheus.
func (s *Server) GetMetrics(_ context.Context, _ gen.GetMetricsRequestObject) (gen.GetMetricsResponseObject, error) {
	var b bytes.Buffer
	if err := s.o.Metrics.WriteText(&b); err != nil {
		return nil, err
	}
	return newText(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", b.String()), nil
}

// GetInfo — сведения о сервисе и текущих настройках оповещений. Настройки берутся
// из базы (с подстановкой значений по умолчанию из конфигурации), чтобы панель
// видела фактическое состояние, а не только стартовое.
func (s *Server) GetInfo(ctx context.Context, _ gen.GetInfoRequestObject) (gen.GetInfoResponseObject, error) {
	settings, err := s.o.Store.LoadAlertSettings(ctx, s.o.Defaults)
	if err != nil {
		return nil, err
	}
	info := gen.Info{
		Service:         "max-gateway",
		Version:         s.o.Version,
		IntervalSeconds: int(s.o.Interval.Seconds()),
		Alerts:          settings.Enabled,
		Thresholds: gen.Thresholds{
			DownAfterSeconds: settings.DownAfterSeconds,
			ConfirmOk:        settings.ConfirmOK,
		},
		ChatIdSet: s.o.ChatID != 0,
		Discovery: ptr(s.o.DiscoveryEnabled),
	}
	// Сколько устройств в последнем известном списке — по числу состояний в базе,
	// с разбивкой по видам.
	if statuses, err := s.o.Store.Statuses(ctx); err == nil {
		n := len(statuses)
		info.Devices = &n
		var dom, cam, cloud int
		for _, st := range statuses {
			switch st.Device.Kind {
			case domain.KindDomophone:
				dom++
			case domain.KindCamera:
				cam++
			case domain.KindCloudCamera:
				cloud++
			}
		}
		info.Domophones = &dom
		info.Cameras = &cam
		info.CloudCameras = &cloud
	}
	return ok(info)
}
