package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/metrics"
	"github.com/chromedp/chromedp"
)

//go:embed fixture.html
var fixturePage []byte

var fixtureNames = map[string]bool{
	"complete": true, "renamed": true, "countdown": true, "missing": true,
	"ambiguous": true, "invalid": true, "explicit-charge": true,
	"foreign": true, "expired": true, "conflicting-cutoff": true, "ambiguous-charge": true,
	"traffic": true,
}

// Keep headroom below the upstream ceiling when measuring arrivals on the stand.
const localPortalRPS = 1.8

func main() {
	fixture := os.Getenv("CABINET_FIXTURE")
	if fixture == "" {
		fixture = "complete"
	}
	reg := metrics.New()
	result, err := runFixture(fixture, reg)
	if err != nil {
		_ = json.NewEncoder(os.Stderr).Encode(map[string]string{"error": err.Error()})
		os.Exit(1)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		os.Exit(1)
	}
	if os.Getenv("CABINET_METRICS") == "1" {
		_ = reg.WriteText(os.Stderr)
	}
}

func runFixture(fixture string, reg *metrics.Registry) (observation, error) {
	if !fixtureNames[fixture] {
		return observation{}, errors.New("unknown_fixture")
	}
	queue, err := newPortalQueue(localPortalRPS, 15*time.Second, reg)
	if err != nil {
		return observation{}, errors.New("invalid_queue")
	}
	upstream := httptest.NewServer(fixtureHandler(fixture))
	defer upstream.Close()
	scope, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	observe := func(code string) { reg.Inc(browserRequests, code) }
	proxy := newReadProxy(scope, queue, upstream, fixture, observe)
	defer proxy.Close()
	return readFixture(scope, proxy.URL, fixture, observe)
}

func fixtureHandler(fixture string) http.Handler {
	var retries atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !allowedFixtureURL(fixtureURL(r), fixture) {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/cabinet":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(fixturePage)
		case "/style.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte("main { display: block }"))
		case "/frame":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<p>fixture frame</p>"))
		case "/ajax", "/retry":
			if r.URL.Path == "/retry" && retries.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
		case "/redirect":
			http.Redirect(w, r, "/pixel.svg", http.StatusFound)
		case "/pixel.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte("<svg xmlns='http://www.w3.org/2000/svg' width='1' height='1'/>"))
		case "/bad-redirect":
			http.Redirect(w, r, "http://"+r.Host+"/trap", http.StatusFound)
		}
	})
}

func fixtureURL(r *http.Request) *url.URL {
	target := *r.URL
	target.Scheme = "http"
	target.Host = "portal.test"
	return &target
}

func readFixture(ctx context.Context, proxyURL, fixture string, observe func(string)) (observation, error) {
	origin := portalOrigin
	if fixture == "foreign" {
		origin = foreignOrigin
	}
	page, err := browse(ctx, proxyURL, origin+"/cabinet?case="+fixture, observe, true)
	if err != nil {
		return observation{}, err
	}
	return readPage(page, portalOrigin), nil
}

func browse(ctx context.Context, proxyURL, target string, observe func(string), snapshot bool) (renderedPage, error) {
	options := append(chromedp.DefaultExecAllocatorOptions[:0:0],
		chromedp.Flag("proxy-server", proxyURL),
		chromedp.Flag("proxy-bypass-list", "<-loopback>"),
		chromedp.Flag("disable-quic", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"),
	)
	if executable := os.Getenv("CABINET_CHROMIUM_PATH"); executable != "" {
		options = append(options, chromedp.ExecPath(executable))
	}
	allocator, stopAllocator := chromedp.NewExecAllocator(ctx, options...)
	defer stopAllocator()
	browser, stopBrowser := chromedp.NewContext(allocator, chromedp.WithErrorf(func(string, ...any) {
		observe("chromium_diagnostic")
	}))
	defer stopBrowser()

	var page renderedPage
	actions := []chromedp.Action{chromedp.Navigate(target)}
	if snapshot {
		actions = append(actions, chromedp.WaitVisible("main", chromedp.ByQuery), chromedp.Evaluate(snapshotScript, &page))
	}
	if err := chromedp.Run(browser, actions...); err != nil {
		if ctx.Err() != nil {
			return renderedPage{}, errors.New("browser_canceled")
		}
		return renderedPage{}, errors.New("browser_read_failed")
	}
	return page, nil
}

const snapshotScript = `(() => {
 const visible = node => node.getClientRects().length > 0 &&
   getComputedStyle(node).visibility === "visible";
 const text = node => node.innerText.trim();
 const read = (node, selector) => Array.from(node.querySelectorAll(selector)).filter(visible).map(text);
 const expired = Array.from(document.querySelectorAll("main input[type=password]")).some(visible);
 const cards = Array.from(document.querySelectorAll("main > section")).filter(visible).map(card => ({
  headings: read(card, ":scope > h2"),
  actions: read(card, "button, a"),
  lines: card.innerText.split("\n").map(line => line.trim()).filter(Boolean)
 }));
 return {origin: location.origin, expired, cards};
})()`
