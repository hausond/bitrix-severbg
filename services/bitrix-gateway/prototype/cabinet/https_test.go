package main

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
)

const httpsCabinetPath = "/settings/license.php"
const httpsCabinetQuery = "IFRAME=Y&IFRAME_TYPE=SIDE_SLIDER"

const syntheticCabinet = `<!doctype html>
<link rel="stylesheet" href="/trap">
<script src="/trap"></script>
<main data-testid="license-page">
	<div data-testid="bitrix24-license-current-plan-card">
		<h1 class="bitrix24-license__title --lg">Базовый</h1>
		<div class="bitrix24-license__content-value">до 14.07.2031</div>
		<a href="/trap">Продлить тариф</a>
	</div>
	<div data-testid="bitrix24-license-market-card">
		<h2 class="bitrix24-license__content-title bitrix24-license__title">BitrixGPT + Маркетплейс</h2>
		<div class="bitrix24-license__content-value">до 03.02.2030 <span>(доступ будет закрыт через 8 дней)</span></div>
		<div class="bitrix24-license__desc-alert-title">4 февраля ваши приложения и интеграции станут недоступны</div>
		<span hidden>до 01.01.2035</span>
		<img src="/trap">
	</div>
</main>`

func newHTTPSReaders(t *testing.T, upstream *httptest.Server, queue *limiter.Queue, trust bool) (*bitrix.Client, *bitrix.CabinetReader) {
	t.Helper()
	transport := upstream.Client().Transport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	rest, err := bitrix.New(upstream.URL+"/rest/1/examplefixturetoken/", bitrix.Options{
		Limiter: queue, MaxAttempts: 1, Transport: transport,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal("fixture REST initialization failed")
	}
	roots := x509.NewCertPool()
	if trust {
		roots.AddCert(upstream.Certificate())
	}
	cabinet, err := rest.NewCabinetReader(roots)
	if err != nil {
		t.Fatal("fixture cabinet initialization failed")
	}
	return rest, cabinet
}

func syntheticSession(origin string) bitrix.CabinetSession {
	return bitrix.CabinetSession{
		Origin:  origin,
		Cookies: []http.Cookie{{Name: "fixture_session", Value: "synthetic_valid"}},
	}
}

func verifyHTTPSCabinetRequest(t *testing.T, req *http.Request) {
	t.Helper()
	cookie, err := req.Cookie("fixture_session")
	if req.TLS == nil || req.Method != http.MethodGet || req.URL.Path != httpsCabinetPath ||
		req.URL.RawQuery != httpsCabinetQuery || err != nil || cookie.Value != "synthetic_valid" ||
		len(req.Cookies()) != 1 || req.Header.Get("Authorization") != "" {
		t.Error("HTTPS cabinet request violated its fixed origin, route, or session contract")
	}
}

func verifyCabinetDates(t *testing.T, got bitrix.CabinetTerms) {
	t.Helper()
	want := bitrix.CabinetTerms{
		PortalPlan: bitrix.CabinetProductTerms{Name: "Базовый", DisplayedEndDate: "2031-07-14"},
		Marketplace: bitrix.CabinetProductTerms{
			Name: "BitrixGPT + Маркетплейс", DisplayedEndDate: "2030-02-03", PaidThroughDate: "2030-02-03",
		},
	}
	if got != want {
		t.Error("cabinet product terms did not match the fixture")
	}
}

func TestHTTPSCabinetAndRESTShareReceiverRate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	reg := metrics.New()
	queue, err := newPortalQueue(localPortalRPS, 8*time.Second, reg)
	if err != nil {
		t.Fatal(err)
	}
	var captured receiver
	var cabinetHits, restHits, unexpectedHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case httpsCabinetPath:
			cabinetHits.Add(1)
			captured.mu.Lock()
			captured.events = append(captured.events, arrival{at: time.Now(), route: "cabinet"})
			captured.mu.Unlock()
			verifyHTTPSCabinetRequest(t, req)
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = io.WriteString(w, syntheticCabinet)
		case restPath:
			restHits.Add(1)
			captured.record(t, req)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"result":{"ID":42}}`)
		default:
			unexpectedHits.Add(1)
			http.NotFound(w, req)
		}
	}))
	defer upstream.Close()
	rest, cabinet := newHTTPSReaders(t, upstream, queue, true)

	start := make(chan struct{})
	done := make(chan error, 8)
	for i := 0; i < 4; i++ {
		go func() {
			<-start
			got, err := cabinet.Read(ctx, syntheticSession(upstream.URL))
			if err == nil {
				verifyCabinetDates(t, got)
			}
			done <- err
		}()
		go func() {
			<-start
			got, err := rest.CurrentUser(ctx)
			if err == nil && got.ID != 42 {
				t.Error("unexpected REST fixture response")
			}
			done <- err
		}()
	}
	close(start)
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			t.Error("mixed HTTPS read failed")
		}
	}
	events := captured.snapshot()
	slots := reg.HistogramCount(queueWait)
	if cabinetHits.Load() != 4 || restHits.Load() != 4 || unexpectedHits.Load() != 0 || slots != uint64(len(events)) {
		t.Fatalf("receiver counts: cabinet=%d REST=%d unexpected=%d slots=%d", cabinetHits.Load(), restHits.Load(), unexpectedHits.Load(), slots)
	}
	peak := peakInSecond(events)
	t.Logf("https_receiver=%d cabinet=%d rest=%d slots=%d span=%s peak_rolling_1s=%d",
		len(events), cabinetHits.Load(), restHits.Load(), slots,
		events[len(events)-1].at.Sub(events[0].at).Round(time.Millisecond), peak)
	if peak > 2 {
		t.Errorf("HTTPS receiver exceeded two requests in a rolling second: %d", peak)
	}
}

func TestHTTPSCabinetFailureBoundaries(t *testing.T) {
	for _, scenario := range []string{"expired_401", "login_html", "foreign_redirect", "queue_rejected", "wrong_origin", "untrusted_tls"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reg := metrics.New()
			queue, err := newPortalQueue(localPortalRPS, 100*time.Millisecond, reg)
			if err != nil {
				t.Fatal(err)
			}
			var foreignHits atomic.Int32
			foreign := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				foreignHits.Add(1)
			}))
			defer foreign.Close()
			var hits, restHits atomic.Int32
			up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == restPath {
					restHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"result":{"ID":42}}`)
					return
				}
				hits.Add(1)
				verifyHTTPSCabinetRequest(t, req)
				switch scenario {
				case "expired_401":
					w.WriteHeader(http.StatusUnauthorized)
				case "login_html":
					w.Header().Set("Content-Type", "text/html")
					_, _ = io.WriteString(w, `<form><input type="password"></form>`)
				case "foreign_redirect":
					w.Header().Set("Location", foreign.URL+"/trap")
					w.WriteHeader(http.StatusFound)
				default:
					http.NotFound(w, req)
				}
			}))
			defer up.Close()
			rest, cabinet := newHTTPSReaders(t, up, queue, scenario != "untrusted_tls")
			session := syntheticSession(up.URL)
			if scenario == "wrong_origin" {
				session.Origin = foreign.URL
			}
			if scenario == "queue_rejected" {
				if _, err := rest.CurrentUser(ctx); err != nil {
					t.Fatal("REST priming read failed")
				}
			}
			_, err = cabinet.Read(ctx, session)
			if scenario == "queue_rejected" {
				if !errors.Is(err, limiter.ErrQueueTimeout) || reg.Total(queueRejected, "") != 1 {
					t.Fatal("cabinet did not report queue refusal")
				}
				time.Sleep(time.Second)
				if _, err := rest.CurrentUser(ctx); err != nil || restHits.Load() != 2 {
					t.Fatal("REST unavailable after cabinet refusal")
				}
			} else {
				want := map[string]error{
					"expired_401": bitrix.ErrCabinetSessionExpired, "login_html": bitrix.ErrCabinetSessionExpired,
					"foreign_redirect": bitrix.ErrCabinetRedirect, "wrong_origin": bitrix.ErrCabinetOrigin,
					"untrusted_tls": bitrix.ErrCabinetTransport,
				}[scenario]
				if !errors.Is(err, want) {
					t.Fatalf("cabinet outcome does not match %v", want)
				}
			}
			var wantHits int32
			if scenario == "expired_401" || scenario == "login_html" || scenario == "foreign_redirect" {
				wantHits = 1
			}
			if hits.Load() != wantHits || foreignHits.Load() != 0 {
				t.Fatalf("unexpected HTTPS handler counts: portal=%d foreign=%d", hits.Load(), foreignHits.Load())
			}
		})
	}
}

func peakInSecond(events []arrival) int {
	peak, left := 0, 0
	for right, event := range events {
		for event.at.Sub(events[left].at) >= time.Second {
			left++
		}
		peak = max(peak, right-left+1)
	}
	return peak
}
