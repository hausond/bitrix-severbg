package app

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/config"
)

const pilotSendWindow = 2 * time.Minute

func runCabinetPilot(ctx context.Context, client *bitrix.Client, roots *x509.CertPool, log *slog.Logger) {
	ctx = reqid.WithID(ctx, reqid.New())
	log = log.With("request_id", reqid.FromContext(ctx))
	session, err := loadCabinetSession(os.Getenv(config.EnvCabinetSession))
	if err != nil {
		log.Warn("cabinet_pilot", "result", cabinetResult(err))
		return
	}
	reader, err := client.NewCabinetReader(roots)
	if err != nil {
		log.Warn("cabinet_pilot", "result", cabinetResult(err))
		return
	}
	terms, err := reader.Read(ctx, session)
	if err != nil {
		log.Warn("cabinet_pilot", "result", cabinetResult(err))
		return
	}
	result := "ok"
	if terms.PortalPlan.Error != "" || terms.Marketplace.Error != "" {
		result = "partial"
	}
	log.Info("cabinet_pilot", "result", result, "session_renewal_hint", terms.SessionRenewalHint,
		cabinetProduct("portal_plan", terms.PortalPlan), cabinetProduct("marketplace", terms.Marketplace))
}

func loadCabinetSession(value string) (bitrix.CabinetSession, error) {
	var payload struct {
		Origin  string
		Cookies []struct{ Name, Value string }
	}
	if len(value) > 16<<10 || json.Unmarshal([]byte(value), &payload) != nil ||
		payload.Origin == "" || len(payload.Cookies) == 0 {
		return bitrix.CabinetSession{}, bitrix.ErrCabinetSession
	}
	result := bitrix.CabinetSession{Origin: payload.Origin, Cookies: make([]http.Cookie, 0, len(payload.Cookies))}
	for _, cookie := range payload.Cookies {
		result.Cookies = append(result.Cookies, http.Cookie{Name: cookie.Name, Value: cookie.Value})
	}
	return result, nil
}

func cabinetProduct(key string, terms bitrix.CabinetProductTerms) slog.Attr {
	return slog.Group(key, "displayed_end_date", terms.DisplayedEndDate, "paid_through_date", terms.PaidThroughDate,
		"next_charge_date", terms.NextChargeDate, "error", terms.Error)
}

func cabinetResult(err error) string {
	for _, known := range []error{
		bitrix.ErrCabinetOrigin, bitrix.ErrCabinetSession, bitrix.ErrCabinetSessionExpired,
		bitrix.ErrCabinetForbidden, bitrix.ErrCabinetRedirect, bitrix.ErrCabinetTransport, bitrix.ErrCabinetResponse,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	var be *bitrix.Error
	switch {
	case errors.As(err, &be) && be.Kind == bitrix.KindRateLimited:
		return "queue_rejected"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "cabinet_error"
	}
}

func observePilotSend(log *slog.Logger, until time.Time) bitrix.PortalSendObserver {
	return func(ctx context.Context, source string, at time.Time) {
		if at.Before(until) {
			log.Info("cabinet_pilot_portal_send", "source", source, "sent_at_utc", at.UTC(),
				"request_id", reqid.FromContext(ctx))
		}
	}
}
