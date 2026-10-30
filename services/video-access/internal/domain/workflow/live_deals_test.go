package workflow

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/actions"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// Живой режим шага 8: изменения — только в сделках LiveDeals; остальные сделки
// обрабатываются в теневом режиме (запись в базе — mode=shadow, в CRM ничего).
func TestLiveModeOnlyForLiveDeals(t *testing.T) {
	h := newHarness(t)
	h.liveDeals = map[int64]bool{1: true}
	h.portal.addDeal(1, "C5:NEW", nil)
	h.portal.addDeal(2, "C5:NEW", nil)
	e, st := h.engine()
	h.cycle(e)

	if r := get(t, st, 1); r.Mode != config.ModeLive || r.Status != requests.StatusDone {
		t.Fatalf("тестовая сделка: %+v", r)
	}
	r2 := get(t, st, 2)
	if r2.Mode != config.ModeShadow || r2.Status != requests.StatusDone {
		t.Fatalf("нетестовая сделка должна пройти в теневом режиме: %+v", r2)
	}
	for _, m := range h.rec.emails {
		if m.DealID != 1 {
			t.Fatalf("письмо по нетестовой сделке %d", m.DealID)
		}
	}
	if len(h.rec.emails) != 1 || len(h.rec.moves) != 1 || len(h.rec.passwords) != 1 {
		t.Fatalf("живые изменения: emails=%d moves=%d passwords=%d", len(h.rec.emails), len(h.rec.moves), len(h.rec.passwords))
	}
	if a, ok, _ := st.GetAction(context.Background(), 2, requests.StatusEmailing); !ok || a.Mode != config.ModeShadow {
		t.Fatalf("журнал нетестовой сделки: %+v ok=%v", a, ok)
	}
	if len(h.ip.Patches) != 1 {
		t.Fatalf("IPEYE: смен пароля %d, ожидалась одна (только тестовая сделка)", len(h.ip.Patches))
	}
}

func TestNewLiveRequiresLiveDealsAndShadowDeps(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	forms := []Form{{ID: "f", PassStage: "C5:X"}}
	shadow := actions.ShadowCRM{Log: log}
	cases := map[string]struct {
		live map[int64]bool
		d    Deps
	}{
		"no_live_deals":  {nil, Deps{Log: log, CRM: shadow, ShadowCRM: shadow, ShadowProvisioner: actions.TodoProvisioner{}}},
		"no_shadow_deps": {map[int64]bool{1: true}, Deps{Log: log, CRM: shadow}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(Options{Mode: config.ModeLive, Forms: forms, LiveDeals: tc.live}, tc.d); err == nil {
				t.Fatal("живой режим должен быть отклонён")
			}
		})
	}
}

// Неизвестный исход записи (ErrOutcomeUnknown) — остановка без повтора даже для
// идемпотентной смены стадии; «начато» остаётся в журнале.
func TestOutcomeUnknownIsNotRetried(t *testing.T) {
	h := newHarness(t)
	h.portal.addDeal(1, "C5:NEW", nil)
	h.rec.moveErr = fmt.Errorf("%w: таймаут", bitrix.ErrOutcomeUnknown)
	e, st := h.engine()
	h.cycle(e)

	r := get(t, st, 1)
	if r.Status != requests.StatusFailed || r.ResumeStatus != requests.StatusMovingStage || !r.NextAttemptAt.IsZero() {
		t.Fatalf("заявка: %+v", r)
	}
	if !contains(r.Reasons, ReasonAmbiguousAction) {
		t.Fatalf("нет причины %s: %v", ReasonAmbiguousAction, r.Reasons)
	}
	if a, ok, _ := st.GetAction(context.Background(), 1, requests.StatusMovingStage); !ok || a.State != requests.ActionStarted {
		t.Fatalf("журнал: %+v ok=%v", a, ok)
	}
	h.rec.moveErr = nil
	h.now = h.now.Add(48 * time.Hour)
	h.cycle(e)
	if len(h.rec.moves) != 0 {
		t.Fatal("стадия переведена повторно без ручной проверки")
	}
}

// testdeals send-letter: то же письмо жильцу ещё раз — только для живых тестовых
// сделок, без лимита «раз в сутки», отдельным шагом журнала; стадия не меняется.
func TestResendResidentEmail(t *testing.T) {
	h := newHarness(t)
	h.liveDeals = map[int64]bool{1: true}
	h.portal.addDeal(1, "C5:NEW", map[string]any{fEGRN: nil})
	h.portal.addDeal(2, "C5:NEW", map[string]any{fEGRN: nil})
	e, st := h.engine()
	h.cycle(e)
	if len(h.rec.emails) != 1 || len(h.rec.moves) != 1 {
		t.Fatalf("после цикла: писем %d, стадий %d", len(h.rec.emails), len(h.rec.moves))
	}
	before := get(t, st, 1)
	ctx := context.Background()
	for i := 1; i <= 2; i++ {
		step, err := e.ResendResidentEmail(ctx, 1)
		if err != nil || string(step) != fmt.Sprintf("resend:emailing_resident:%d", i) {
			t.Fatalf("повтор %d: %q, %v", i, step, err)
		}
	}
	if len(h.rec.emails) != 3 || h.rec.emails[2].Subject != h.rec.emails[0].Subject || h.rec.emails[2].Body != h.rec.emails[0].Body {
		t.Fatalf("повторные письма: %d", len(h.rec.emails))
	}
	if after := get(t, st, 1); after.Status != before.Status || len(h.rec.moves) != 1 {
		t.Fatalf("статус/стадия изменились: %s → %s, стадий %d", before.Status, after.Status, len(h.rec.moves))
	}
	if a, ok, _ := st.GetAction(ctx, 1, "resend:emailing_resident:2"); !ok || a.State != requests.ActionDone || a.Mode != config.ModeLive {
		t.Fatalf("журнал: %+v ok=%v", a, ok)
	}
	if _, err := e.ResendResidentEmail(ctx, 2); err == nil {
		t.Fatal("нетестовая сделка: повтор должен быть запрещён")
	}
	if len(h.rec.emails) != 3 {
		t.Fatalf("писем: %d", len(h.rec.emails))
	}
}
