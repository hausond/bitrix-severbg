package httpapi

import (
	"context"
	"fmt"
	"time"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/store"
)

// listAlertsLimit — предел журнала по умолчанию, если limit не задан.
const listAlertsLimit = 100

// ListAlerts — журнал оповещений (свежие сверху). limit ограничивает выборку;
// отсутствие или неположительное значение — предел по умолчанию.
func (s *Server) ListAlerts(ctx context.Context, req gen.ListAlertsRequestObject) (gen.ListAlertsResponseObject, error) {
	limit := listAlertsLimit
	if req.Params.Limit != nil && *req.Params.Limit > 0 {
		limit = *req.Params.Limit
	}
	records, err := s.o.Store.Alerts(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]gen.Alert, 0, len(records))
	for _, a := range records {
		out = append(out, toAlert(a))
	}
	return ok(gen.AlertList{Alerts: out})
}

// toAlert переводит запись журнала в тип контракта. Пустые адресные поля не
// отдаются как значения — только как отсутствующие.
func toAlert(a store.AlertRecord) gen.Alert {
	out := gen.Alert{
		Ts:       a.TS,
		DeviceId: a.DeviceID,
		Kind:     gen.AlertKind(a.Kind),
	}
	dk := gen.AlertDeviceKind(a.DeviceKind)
	if a.DeviceKind != "" {
		out.DeviceKind = &dk
	}
	sent := a.Sent
	out.Sent = &sent
	if a.Label != "" {
		out.Label = &a.Label
	}
	if a.Site != "" {
		out.Site = &a.Site
	}
	if a.Entrance != "" {
		out.Entrance = &a.Entrance
	}
	if a.Host != "" {
		out.Host = &a.Host
	}
	return out
}

// statsDaysDefault, statsDaysMin, statsDaysMax — границы окна сводки.
const (
	statsDaysDefault = 30
	statsDaysMin     = 1
	statsDaysMax     = 365
)

// GetAlertStats — сводка оповещений за окно наблюдения (по умолчанию 30 суток).
// days вне допустимых границ округляется к ближайшей.
func (s *Server) GetAlertStats(ctx context.Context, req gen.GetAlertStatsRequestObject) (gen.GetAlertStatsResponseObject, error) {
	days := statsDaysDefault
	if req.Params.Days != nil {
		days = *req.Params.Days
	}
	switch {
	case days < statsDaysMin:
		days = statsDaysMin
	case days > statsDaysMax:
		days = statsDaysMax
	}
	st, err := s.o.Store.AlertStats(ctx, days)
	if err != nil {
		return nil, err
	}
	out := gen.AlertStats{
		Total:      st.Total,
		Down:       st.Down,
		Up:         st.Up,
		Sent:       st.Sent,
		Failed:     st.Failed,
		WindowDays: st.WindowDays,
	}
	if !st.LastAlertAt.IsZero() {
		out.LastAlertAt = &st.LastAlertAt
	}
	if !st.LastSentAt.IsZero() {
		out.LastSentAt = &st.LastSentAt
	}
	return ok(out)
}

// UpdateAlerts — включение/выключение оповещений и пороги подтверждения. Пороги
// проверяются здесь: неверные значения — 400 validation_failed (не сохраняем
// заведомо непригодные настройки).
func (s *Server) UpdateAlerts(ctx context.Context, req gen.UpdateAlertsRequestObject) (gen.UpdateAlertsResponseObject, error) {
	if req.Body == nil {
		return nil, &fieldError{field: "body", reason: "нет тела запроса"}
	}
	settings := store.AlertSettings{
		Enabled:          req.Body.Enabled,
		DownAfterSeconds: req.Body.DownAfterSeconds,
		ConfirmOK:        req.Body.ConfirmOk,
	}
	if err := checkThresholds(settings.DownAfterSeconds, settings.ConfirmOK); err != nil {
		return nil, err
	}
	if err := s.o.Store.SaveAlertSettings(ctx, settings); err != nil {
		return nil, err
	}
	return ok(gen.AlertSettings{
		Enabled:          settings.Enabled,
		DownAfterSeconds: settings.DownAfterSeconds,
		ConfirmOk:        settings.ConfirmOK,
	})
}

// checkThresholds — пороги в допустимых границах.
func checkThresholds(downAfterSeconds, confirmOK int) error {
	th := domain.Thresholds{DownAfter: time.Duration(downAfterSeconds) * time.Second, ConfirmOK: confirmOK}
	if !th.Valid() {
		return &fieldError{field: "thresholds", reason: fmt.Sprintf(
			"down_after_seconds должен быть от %d до %d, confirm_ok — от %d до %d",
			int(domain.MinDownAfter.Seconds()), int(domain.MaxDownAfter.Seconds()), domain.MinConfirm, domain.MaxConfirm)}
	}
	return nil
}

// TestAlert — тестовое сообщение в настроенный чат MAX. Нет клиента или чата —
// 503: отправлять некуда. Ошибка отправки — тоже 503 (upstream_unavailable):
// запись точно не выполнена. Иначе — 200 с id сообщения.
func (s *Server) TestAlert(ctx context.Context, _ gen.TestAlertRequestObject) (gen.TestAlertResponseObject, error) {
	if s.o.Sender == nil || s.o.ChatID == 0 {
		return testAlertUnavailable(ctx, "оповещения не настроены: не задан токен бота или id чата MAX"), nil
	}
	id, err := s.o.Sender.Send(ctx, s.o.ChatID, "🧪 Тест оповещений max-gateway: связь с чатом MAX настроена.")
	if err != nil {
		return testAlertUnavailable(ctx, "не удалось отправить сообщение в MAX: "+err.Error()), nil
	}
	return ok(gen.TestResult{Ok: true, MessageId: &id})
}

// testAlertUnavailable собирает 503 problem+json типа контракта.
func testAlertUnavailable(ctx context.Context, detail string) gen.TestAlert503ApplicationProblemPlusJSONResponse {
	p := problemBody(ctx, 503, problem.CodeUpstreamUnavailable, "MAX недоступен", detail)
	return gen.TestAlert503ApplicationProblemPlusJSONResponse{
		UpstreamUnavailableApplicationProblemPlusJSONResponse: gen.UpstreamUnavailableApplicationProblemPlusJSONResponse(p),
	}
}
