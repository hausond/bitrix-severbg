package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/limiter"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
)

const restPath = "/rest/1/examplefixturetoken/user.current.json"

type arrival struct {
	at    time.Time
	route string
}

type receiver struct {
	mu     sync.Mutex
	events []arrival
}

func (r *receiver) record(t *testing.T, req *http.Request) {
	event := arrival{at: time.Now(), route: req.URL.Path}
	if event.route == restPath {
		event.route = "rest"
	}
	if req.Header.Get("Cookie") != "" || req.Header.Get("Referer") != "" || req.Header.Get("Authorization") != "" {
		t.Error("upstream received a private browser header")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *receiver) snapshot() []arrival {
	r.mu.Lock()
	defer r.mu.Unlock()
	events := append([]arrival(nil), r.events...)
	sort.Slice(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	return events
}

func fixtureREST(t *testing.T, upstream string, queue *limiter.Queue) *bitrix.Client {
	t.Helper()
	client, err := bitrix.New(upstream+"/rest/1/examplefixturetoken/", bitrix.Options{
		Limiter: queue, MaxAttempts: 2, RetryBaseDelay: 10 * time.Millisecond,
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Transport: &http.Transport{DisableKeepAlives: true},
	})
	if err != nil {
		t.Fatal("fixture REST initialization failed")
	}
	return client
}

func TestSharedQueueTrafficAtReceiver(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	reg := metrics.New()
	queue, err := newPortalQueue(localPortalRPS, 15*time.Second, reg)
	if err != nil {
		t.Fatal(err)
	}

	var captured receiver
	var restAttempts atomic.Int32
	documentSeen := make(chan struct{}, 1)
	handler := fixtureHandler("traffic")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.record(t, r)
		switch r.URL.Path {
		case restPath:
			w.Header().Set("Content-Type", "application/json")
			if restAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "{\"error\":\"QUERY_LIMIT_EXCEEDED\"}")
				return
			}
			_, _ = io.WriteString(w, "{\"result\":{\"ID\":42}}")
		case "/cabinet":
			select {
			case documentSeen <- struct{}{}:
			default:
			}
			handler.ServeHTTP(w, r)
		default:
			handler.ServeHTTP(w, r)
		}
	}))
	defer upstream.Close()
	observe := func(code string) { reg.Inc(browserRequests, code) }
	proxy := newReadProxy(ctx, queue, upstream, "traffic", observe)
	defer proxy.Close()

	rest := fixtureREST(t, upstream.URL, queue)
	type browserResult struct {
		got observation
		err error
	}
	browserDone := make(chan browserResult, 1)
	go func() {
		got, err := readFixture(ctx, proxy.URL, "traffic", observe)
		browserDone <- browserResult{got, err}
	}()

	select {
	case <-documentSeen:
	case result := <-browserDone:
		t.Fatalf("browser terminated before document arrival: %v", result.err)
	case <-ctx.Done():
		t.Fatal("fixture document did not reach receiver")
	}
	restDone := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			user, err := rest.CurrentUser(ctx)
			if err == nil && user.ID != 42 {
				t.Error("unexpected REST response")
			}
			restDone <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-restDone; err != nil {
			t.Fatal("concurrent REST request failed")
		}
	}
	result := <-browserDone
	if result.err != nil || result.got.PortalPlan.DisplayedEndDate != "2031-07-14" ||
		result.got.Marketplace.PaidThroughDate != "2030-02-03" {
		t.Fatalf("fixture snapshot failed: %v", result.err)
	}

	// Navigate to the real receiver socket in a separate Chromium process.
	// The implicit loopback proxy bypass would deliver /trap to the receiver.
	beforeProbe := reg.Total(browserRequests, "result", "blocked")
	_, _ = browse(ctx, proxy.URL, upstream.URL+"/trap", observe, false)
	if reg.Total(browserRequests, "result", "blocked") <= beforeProbe {
		t.Error("loopback probe did not reach the proxy")
	}

	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal("fixture proxy URL invalid")
	}
	tlsProbe := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}}
	connect, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://portal.test/cabinet?case=traffic", nil)
	if err != nil {
		t.Fatal("fixture CONNECT probe invalid")
	}
	beforeConnect := reg.Total(browserRequests, "result", "blocked")
	if resp, err := tlsProbe.Do(connect); err == nil {
		_ = resp.Body.Close()
		t.Error("CONNECT passed through the read proxy")
	}
	if reg.Total(browserRequests, "result", "blocked") != beforeConnect+1 {
		t.Error("proxy did not reject CONNECT")
	}

	events := captured.snapshot()
	expected := map[string]int{
		"/cabinet": 1, "/style.css": 1, "/frame": 1, "/ajax": 1, "/retry": 2,
		"/redirect": 1, "/pixel.svg": 1, "/bad-redirect": 1, "rest": 3,
	}
	var order []string
	for _, event := range events {
		order = append(order, event.route)
		expected[event.route]--
	}
	for route, remaining := range expected {
		if remaining != 0 {
			t.Errorf("receiver count mismatch for %s: difference %+d", route, remaining)
		}
	}
	if reg.Total(browserRequests, "result", "blocked") < 4 ||
		reg.Total(browserRequests, "result", "blocked_redirect") != 1 {
		t.Error("proxy denial metrics did not cover the negative probes")
	}
	slots := reg.HistogramCount(queueWait)
	if slots != uint64(len(events)) {
		t.Errorf("receiver saw %d requests for %d shared slots", len(events), slots)
	}

	minGap := time.Hour
	for i := 1; i < len(events); i++ {
		minGap = min(minGap, events[i].at.Sub(events[i-1].at))
	}
	peak := 0
	for right, event := range events {
		left := right
		for left > 0 && event.at.Sub(events[left-1].at) < time.Second {
			left--
		}
		peak = max(peak, right-left+1)
	}
	t.Logf("receiver requests=%d slots=%d span=%s min_gap=%s peak_rolling_1s=%d order=%s",
		len(events), slots, events[len(events)-1].at.Sub(events[0].at).Round(time.Millisecond),
		minGap.Round(time.Microsecond), peak, strings.Join(order, ","))
	if peak > 2 {
		t.Errorf("receiver exceeded two requests in a rolling second: %d", peak)
	}
}

func TestQueueRefusalAndCancellationKeepRESTAvailable(t *testing.T) {
	for _, scenario := range []string{"queue_rejected", "scope_canceled", "client_canceled"} {
		t.Run(scenario, func(t *testing.T) {
			outcome := "canceled"
			if scenario == "queue_rejected" {
				outcome = scenario
			}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			proxyScope, cancelProxy := context.WithCancel(ctx)
			defer cancelProxy()
			reg := metrics.New()
			maxWait := 3 * time.Second
			if outcome == "queue_rejected" {
				maxWait = 100 * time.Millisecond
			}
			queue, err := newPortalQueue(localPortalRPS, maxWait, reg)
			if err != nil {
				t.Fatal(err)
			}
			var captured receiver
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured.record(t, r)
				if r.URL.Path != restPath {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "{\"result\":{\"ID\":42}}")
			}))
			defer upstream.Close()

			entered, finished := make(chan struct{}, 1), make(chan struct{}, 1)
			proxy := newReadProxy(proxyScope, queue, upstream, "complete", func(code string) {
				reg.Inc(browserRequests, code)
				if code == "queued" {
					entered <- struct{}{}
				}
				if code == outcome {
					finished <- struct{}{}
				}
			})
			defer proxy.Close()
			rest := fixtureREST(t, upstream.URL, queue)
			if _, err := rest.CurrentUser(ctx); err != nil {
				t.Fatal("REST priming request failed")
			}

			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal("fixture proxy URL invalid")
			}
			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}}
			requestCtx, stopRequest := context.WithCancel(ctx)
			defer stopRequest()
			req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, portalOrigin+"/cabinet?case=complete", nil)
			if err != nil {
				t.Fatal("fixture request invalid")
			}
			status := make(chan int, 1)
			go func() {
				resp, err := client.Do(req)
				if err != nil {
					status <- 0
					return
				}
				_ = resp.Body.Close()
				status <- resp.StatusCode
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("proxy did not accept the local request")
			}
			if outcome == "canceled" {
				select {
				case <-status:
					t.Fatal("request finished before cancellation")
				case <-time.After(40 * time.Millisecond):
				}
				if scenario == "scope_canceled" {
					cancelProxy()
				} else {
					stopRequest()
				}
			}
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("proxy did not report the expected queue outcome")
			}
			got := <-status
			if scenario == "scope_canceled" && got != http.StatusServiceUnavailable {
				t.Fatalf("canceled scope returned status %d", got)
			}
			if scenario == "client_canceled" && got != 0 {
				t.Fatalf("canceled client received status %d", got)
			}
			if outcome == "queue_rejected" && (got != http.StatusTooManyRequests || reg.Total(queueRejected, "") != 1) {
				t.Fatalf("queue refused with status %d", got)
			}
			// A short queue can reject the very next REST call by design.
			// Give the priming slot time to expire before checking recovery.
			if outcome == "queue_rejected" {
				time.Sleep(time.Second)
			}
			if _, err := rest.CurrentUser(ctx); err != nil {
				t.Fatal("REST did not recover after browser outcome")
			}
			events := captured.snapshot()
			if len(events) != 2 || events[0].route != "rest" || events[1].route != "rest" {
				t.Error("receiver should only see the two successful REST calls")
			}
			t.Logf("browser_outcome=%s browser_upstream=0 rest_upstream=2", scenario)
		})
	}
}
