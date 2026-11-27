package app

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/config"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
)

type pilotLogs struct {
	mu      sync.Mutex
	lines   []string
	started chan string
	result  chan map[string]any
}

func (m *pilotLogs) Write(data []byte) (int, error) {
	m.mu.Lock()
	m.lines = append(m.lines, string(data))
	m.mu.Unlock()
	var event map[string]any
	if json.Unmarshal(data, &event) == nil {
		switch event["msg"] {
		case "шлюз запущен":
			m.started <- event["addr"].(string)
		case "cabinet_pilot":
			m.result <- event
		}
	}
	return len(data), nil
}

func TestCabinetPilotWithRunningGateway(t *testing.T) {
	for _, tt := range []struct {
		name, mode, result string
		cabinetHits        int32
	}{
		{"default_off", "", "", 0},
		{"success", "once", "ok", 1},
		{"expired", "once", "session_expired", 1},
		{"changed_markup", "once", "partial", 1},
		{"invalid_session", "once", "cabinet_invalid_session", 0},
		{"off_after_cleanup", "off", "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(config.EnvCabinetPilot, tt.mode)
			for _, env := range os.Environ() {
				key, _, _ := strings.Cut(env, "=")
				if strings.HasPrefix(key, config.Prefix+"_TOKEN_") {
					t.Setenv(key, "")
				}
			}
			const bearerToken = "example-internal-gateway-access"
			t.Setenv(config.Prefix+"_TOKEN_PILOTTEST", bearerToken)
			var cabinetHits, restHits, unexpected atomic.Int32
			var receiveMu sync.Mutex
			var arrivals []time.Time
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received := time.Now()
				receiveMu.Lock()
				arrivals = append(arrivals, received)
				receiveMu.Unlock()
				switch r.URL.Path {
				case "/settings/license.php":
					cabinetHits.Add(1)
					session, err := r.Cookie("fixture_session")
					if r.TLS == nil || r.Method != http.MethodGet || r.URL.RawQuery != "IFRAME=Y&IFRAME_TYPE=SIDE_SLIDER" ||
						err != nil || session.Value != "synthetic-cabinet-secret" {
						t.Error("unexpected cabinet request contract")
					}
					select {
					case entered <- struct{}{}:
					default:
					}
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					if tt.name == "expired" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					http.SetCookie(w, &http.Cookie{Name: "fixture_session", Value: "synthetic-rotated-secret", MaxAge: 900})
					w.Header().Set("Content-Type", "text/html")
					_, _ = io.WriteString(w, "<main data-testid='license-page'><script>synthetic-raw-html</script>")
					if tt.name != "changed_markup" {
						_, _ = io.WriteString(w, "<section data-testid='bitrix24-license-current-plan-card'><h1 class='bitrix24-license__title'>Базовый</h1><div class='bitrix24-license__content-value'>до 14.07.2031</div></section>")
					}
					_, _ = io.WriteString(w, "<section data-testid='bitrix24-license-market-card'><h2 class='bitrix24-license__title'>BitrixGPT + Маркетплейс</h2><div class='bitrix24-license__content-value'>до 03.02.2030</div><div class='bitrix24-license__desc-alert-title'>4 февраля ваши приложения и интеграции станут недоступны</div></section></main>")
				case "/rest/1/examplefixturetoken/user.current.json":
					restHits.Add(1)
					if r.Header.Get("Cookie") != "" {
						t.Error("cabinet session appeared on REST call")
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, "{\"result\":{\"ID\":42}}")
				default:
					unexpected.Add(1)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			defer unblock()

			env := "{\"origin\":" + strconv.Quote(upstream.URL) + ",\"cookies\":[{\"name\":\"fixture_session\",\"value\":\"synthetic-cabinet-secret\"}]}"
			if tt.name == "invalid_session" {
				env = "synthetic-invalid-session-input"
			}
			if tt.name == "off_after_cleanup" {
				env = ""
			}
			t.Setenv(config.EnvCabinetSession, env)
			policy, err := domain.NewPolicy("pilottest", domain.PolicySpec{Operations: []string{"getCurrentUser"}})
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{Addr: "127.0.0.1:0", WebhookURL: upstream.URL + "/rest/1/examplefixturetoken/", DBPath: filepath.Join(t.TempDir(), "pilot.db"),
				Rate: 1.8, RateMaxWait: 3 * time.Second, MaxFileBytes: 1 << 20, MaxBodyBytes: 1 << 20, IdempotencyTTL: domain.MinIdempotencyTTL,
				Policies: config.Policies{ByCaller: map[string]domain.Policy{"pilottest": policy}},
			}
			logs := &pilotLogs{started: make(chan string, 1), result: make(chan map[string]any, 1)}
			log := slog.New(slog.NewJSONHandler(logs, nil))
			roots := x509.NewCertPool()
			roots.AddCert(upstream.Certificate())
			ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			done := make(chan error, 1)
			go func() {
				done <- run(ctx, cfg, log, upstreamTransport{rest: upstream.Client().Transport, cabinetRoots: roots})
			}()
			defer func() {
				stop()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(3 * time.Second):
					t.Error("gateway did not stop")
				}
			}()
			var address string
			select {
			case address = <-logs.started:
			case <-ctx.Done():
				t.Fatal("gateway did not start")
			}
			if tt.cabinetHits != 0 {
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("cabinet request did not reach HTTPS fixture")
				}
			}
			get := func(path string) string {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+bearerToken)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("%s returned %d", path, resp.StatusCode)
				}
				return string(body)
			}
			get("/readyz")
			get("/v1/users/me")
			unblock()
			if tt.result != "" {
				select {
				case result := <-logs.result:
					if result["result"] != tt.result {
						t.Error("unexpected pilot result")
					}
					if tt.name == "success" || tt.name == "changed_markup" {
						plan, _ := result["portal_plan"].(map[string]any)
						market, _ := result["marketplace"].(map[string]any)
						if market["displayed_end_date"] != "2030-02-03" || market["paid_through_date"] != "2030-02-03" ||
							market["next_charge_date"] != "" || result["session_renewal_hint"] != "cookie_expiry_advertised" {
							t.Error("unexpected Marketplace date or session metadata")
						}
						if tt.name == "success" && (plan["displayed_end_date"] != "2031-07-14" || plan["paid_through_date"] != "" || plan["next_charge_date"] != "") {
							t.Error("unexpected portal-plan date semantics")
						}
						if tt.name == "changed_markup" && plan["error"] != "product_missing" {
							t.Error("changed markup did not preserve the independent Marketplace result")
						}
					}
				case <-ctx.Done():
					t.Fatal("pilot did not finish")
				}
			}
			get("/readyz")
			get("/v1/users/me")
			metrics := get("/metrics")
			total := tt.cabinetHits + 2
			if !strings.Contains(metrics, metricWait+"_count "+strconv.Itoa(int(total))+"\n") {
				t.Error("shared slot count did not match the REST and cabinet requests")
			}
			if cabinetHits.Load() != tt.cabinetHits || restHits.Load() != 2 || unexpected.Load() != 0 {
				t.Errorf("receiver counts: cabinet=%d REST=%d unexpected=%d", cabinetHits.Load(), restHits.Load(), unexpected.Load())
			}
			receiveMu.Lock()
			if len(arrivals) == int(total) && tt.cabinetHits > 0 {
				firstGap := arrivals[1].Sub(arrivals[0])
				if firstGap < 450*time.Millisecond {
					t.Error("cabinet and REST were not paced by the same queue")
				}
				t.Logf("cabinet=%d rest=%d first_gap=%s", cabinetHits.Load(), restHits.Load(), firstGap.Round(time.Millisecond))
			}
			receiveMu.Unlock()
			logs.mu.Lock()
			allLogs := []byte(strings.Join(logs.lines, ""))
			logs.mu.Unlock()
			for _, forbidden := range []string{"synthetic-cabinet-secret", "synthetic-rotated-secret", "fixture_session", "synthetic-raw-html", "synthetic-invalid-session-input", bearerToken, "<main"} {
				if bytes.Contains(allLogs, []byte(forbidden)) {
					t.Error("gateway logs contain a fixture secret or raw HTML")
				}
			}
			pilotLogCount := bytes.Count(allLogs, []byte(`"msg":"cabinet_pilot"`))
			if tt.result == "" && pilotLogCount != 0 || tt.result != "" && pilotLogCount != 1 {
				t.Error("unexpected number of pilot result logs")
			}
			sends := bytes.Count(allLogs, []byte(`"msg":"cabinet_pilot_portal_send"`))
			if tt.mode != "once" && sends != 0 || tt.mode == "once" && sends != int(total) {
				t.Errorf("unexpected trace event count: %d", sends)
			}
		})
	}
}
