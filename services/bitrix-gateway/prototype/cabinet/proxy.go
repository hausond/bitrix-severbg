package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/limiter"
	"bitrix-auto/services/bitrix-gateway/internal/metrics"
)

const (
	portalOrigin  = "http://portal.test"
	foreignOrigin = "http://foreign.portal.test"

	browserRequests = "bitrix_gw_cabinet_requests_total"
	queueRejected   = "bitrix_gw_rate_limit_rejected_total"
	queueWait       = "bitrix_gw_rate_limit_wait_seconds"
)

func newPortalQueue(rps float64, maxWait time.Duration, reg *metrics.Registry) (*limiter.Queue, error) {
	reg.Counter(browserRequests, "Обращения браузера по исходам.", "result")
	reg.Counter(queueRejected, "Запросы без слота общего лимита.")
	reg.Histogram(queueWait, "Ожидание слота общего лимита.", metrics.DurationBuckets)
	return limiter.New(limiter.Options{
		RPS: rps, MaxWait: maxWait, Burst: 1,
		Observer: func(wait time.Duration, rejected bool) {
			if rejected {
				reg.Inc(queueRejected)
			} else {
				reg.Observe(queueWait, wait)
			}
		},
	})
}

// The proxy has exactly one upstream: the loopback fixture server. The
// browser's absolute URL selects an allowlisted route, never a dial address.
func newReadProxy(scope context.Context, queue *limiter.Queue, upstream *httptest.Server, fixture string, observe func(string)) *httptest.Server {
	transport := &http.Transport{DisableKeepAlives: true}
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !allowedFixtureRequest(r, fixture) {
			observe("blocked")
			w.WriteHeader(http.StatusForbidden)
			return
		}

		ctx, stop := context.WithCancel(scope)
		defer stop()
		stopWithRequest := context.AfterFunc(r.Context(), stop)
		defer stopWithRequest()
		if r.Context().Err() != nil {
			stop()
		}
		obtainSlot := func() error {
			observe("queued")
			if err := ctx.Err(); err != nil {
				return err
			}
			return queue.Wait(ctx)
		}
		if err := obtainSlot(); err != nil || ctx.Err() != nil || r.Context().Err() != nil {
			if ctx.Err() != nil || r.Context().Err() != nil {
				observe("canceled")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			observe("queue_rejected")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}

		// Build a fresh request so cookies, referer, authorization and other
		// browser headers never reach the local backend or its metrics.
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL+r.URL.RequestURI(), nil)
		if err != nil {
			observe("upstream_error")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		resp, err := transport.RoundTrip(request)
		if err != nil {
			if ctx.Err() != nil {
				observe("canceled")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			observe("upstream_error")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location, err := url.Parse(resp.Header.Get("Location"))
			// Only redirects between known read routes are passed to Chromium.
			if err != nil || location.String() == "" || location.IsAbs() || location.Host != "" ||
				!allowedFixtureURL(r.URL.ResolveReference(location), fixture) {
				observe("blocked_redirect")
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Location", location.String())
		}
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'self'; img-src 'self'; frame-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'")
		if resp.StatusCode >= 400 {
			observe("upstream_http_error")
		} else {
			observe("ok")
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	proxy.Config.ReadHeaderTimeout = 5 * time.Second
	proxy.Start()
	return proxy
}

func allowedFixtureRequest(r *http.Request, fixture string) bool {
	return r.Method == http.MethodGet && r.ContentLength == 0 && len(r.TransferEncoding) == 0 &&
		r.Header.Get("Upgrade") == "" && allowedFixtureURL(r.URL, fixture)
}

func allowedFixtureURL(target *url.URL, fixture string) bool {
	if target.Scheme != "http" || target.User != nil || target.Opaque != "" || target.Fragment != "" ||
		target.RawPath != "" || target.ForceQuery {
		return false
	}
	if target.Host != "portal.test" {
		return target.Host == "foreign.portal.test" && fixture == "foreign" &&
			target.Path == "/cabinet" && target.RawQuery == "case=foreign"
	}
	if target.Path == "/cabinet" {
		return target.RawQuery == "case="+fixture
	}
	if fixture != "traffic" || target.RawQuery != "" {
		return false
	}
	switch target.Path {
	case "/style.css", "/frame", "/ajax", "/retry", "/redirect", "/pixel.svg", "/bad-redirect":
		return true
	default:
		return false
	}
}
