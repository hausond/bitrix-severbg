package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye/ipeyetest"
)

const balanceRoute = "/v1/account/balance"

func TestAccountBalanceExactAmount(t *testing.T) {
	e := newEnv(t, domain.WriteOff)
	for _, tc := range []struct{ name, value, want string }{
		{"decimal", "9007199254740993.1234500", "9007199254740993.1234500"},
		{"zero", "0.00", "0.00"},
		{"negative", "-100.0100", "-100.0100"},
		{"negative_exponent", "15.0e-3", "0.0150"},
		{"positive_exponent", "0.12e2", "12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.api.AccountResponse = json.RawMessage(`{"status":true,"message":{"login":"` +
				ipeyetest.Login + `","balance":` + tc.value + `}}`)
			start := time.Now()
			r := e.doAs(t, accountBalanceToken, http.MethodGet, balanceRoute, "", nil)
			if r.status != http.StatusOK || r.header.Get("X-Request-ID") == "" {
				t.Fatalf("status = %d, request ID present = %t", r.status, r.header.Get("X-Request-ID") != "")
			}
			var body map[string]string
			if err := json.Unmarshal(r.body, &body); err != nil || len(body) != 2 || body["amount"] != tc.want {
				t.Fatal("expected exactly the decimal amount and observation time")
			}
			observed, err := time.Parse(time.RFC3339Nano, body["observed_at"])
			if err != nil || !strings.HasSuffix(body["observed_at"], "Z") ||
				observed.Before(start) || observed.After(time.Now()) {
				t.Fatal("expected the read time in UTC")
			}
			logs := e.logs.String()
			if strings.Contains(logs, ipeyetest.Login) || (len(tc.want) > 6 && strings.Contains(logs, tc.want)) {
				t.Fatal("account or amount leaked to the log")
			}
		})
	}
	e.api.ExpireTokens()
	r := e.doAs(t, accountBalanceToken, http.MethodGet, balanceRoute, "", nil)
	if r.status != http.StatusOK || e.api.Count("POST /users/login") != 1 ||
		e.api.Count("POST /users/refresh") != 1 || e.api.Count("GET /users/account") != 7 {
		t.Fatal("account reads should reuse and refresh the shared client's Bearer token")
	}
}

func TestAccountBalanceUpstreamErrors(t *testing.T) {
	const otherLogin = "unexpected-private-account"
	const privateAmount = "31318987.10450"
	validLogin := `"login":"` + ipeyetest.Login + `"`
	for _, tc := range []struct {
		name, body string
		upstream   int
		wantStatus int
		wantCode   string
	}{
		{"missing_login", `{"status":true,"message":{"balance":` + privateAmount + `}}`, 0, 502, "upstream_unavailable"},
		{"null_login", `{"status":true,"message":{"login":null,"balance":0}}`, 0, 502, "upstream_unavailable"},
		{"wrong_login", `{"status":true,"message":{"login":"` + otherLogin + `","balance":` + privateAmount + `}}`, 0, 502, "upstream_unavailable"},
		{"missing_balance", `{"status":true,"message":{` + validLogin + `}}`, 0, 502, "upstream_unavailable"},
		{"null_balance", `{"status":true,"message":{` + validLogin + `,"balance":null}}`, 0, 502, "upstream_unavailable"},
		{"string_balance", `{"status":true,"message":{` + validLogin + `,"balance":"0.00"}}`, 0, 502, "upstream_unavailable"},
		{"object_balance", `{"status":true,"message":{` + validLogin + `,"balance":{}}}`, 0, 502, "upstream_unavailable"},
		{"large_exponent", `{"status":true,"message":{` + validLogin + `,"balance":1e999999}}`, 0, 502, "upstream_unavailable"},
		{"invalid_json", `not JSON`, 0, 502, "upstream_unavailable"},
		{"error_envelope", `{"status":false,"statusCode":403,"message":"` + otherLogin + " " + privateAmount + `"}`, 0, 502, "upstream_unavailable"},
		{"error_without_code", `{"status":false,"message":{` + validLogin + `,"balance":0}}`, 0, 502, "upstream_unavailable"},
		{"forbidden", "", 403, 502, "upstream_unavailable"},
		{"not_found", "", 404, 502, "upstream_unavailable"},
		{"not_implemented", "", 501, 502, "upstream_unavailable"},
		{"rate_limit", "", 429, 429, "upstream_rate_limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, domain.WriteOff)
			e.api.AccountResponse = json.RawMessage(tc.body)
			if tc.upstream != 0 {
				e.api.Fail["GET /users/account"] = [2]int{tc.upstream, 10}
			}
			r := e.doAs(t, accountBalanceToken, http.MethodGet, balanceRoute, "", nil)
			if r.status != tc.wantStatus || r.problemCode() != tc.wantCode ||
				r.header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status = %d, code = %q, content type = %q", r.status, r.problemCode(), r.header.Get("Content-Type"))
			}
			if tc.wantStatus == 429 && r.header.Get("Retry-After") == "" {
				t.Fatal("missing Retry-After")
			}
			for _, value := range []string{ipeyetest.Login, otherLogin, privateAmount} {
				if strings.Contains(string(r.body), value) || strings.Contains(e.logs.String(), value) {
					t.Fatal("upstream account or amount leaked")
				}
			}
		})
	}
}

func TestAccountBalanceTokenIsolation(t *testing.T) {
	e := newEnv(t, domain.WriteAll)
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{"GET", balanceRoute, "", 401},
		{"GET", balanceRoute, "bad-token", 401},
		{"GET", balanceRoute, callerToken, 403},
		{"HEAD", balanceRoute, callerToken, 403},
		{"HEAD", balanceRoute, accountBalanceToken, 403},
		{"POST", balanceRoute, accountBalanceToken, 403},
		{"GET", "/v1/snapshot", accountBalanceToken, 403},
		{"GET", "/v1/pseudo-users/" + residentLogin, accountBalanceToken, 403},
		{"POST", "/v1/pseudo-users", accountBalanceToken, 403},
		{"POST", "/v1/pseudo-users/" + residentLogin + "/grants", accountBalanceToken, 403},
		{"PUT", "/v1/pseudo-users/" + residentLogin + "/password", accountBalanceToken, 403},
		{"DELETE", "/v1/pseudo-users/" + residentLogin, accountBalanceToken, 403},
		{"GET", "/healthz", accountBalanceToken, 403},
		{"GET", "/readyz", accountBalanceToken, 403},
		{"GET", "/metrics", accountBalanceToken, 403},
		{"GET", "/v1/unknown", accountBalanceToken, 403},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := e.doAs(t, tc.token, tc.method, tc.path, "", nil)
			if r.status != tc.want {
				t.Fatalf("status = %d, want %d", r.status, tc.want)
			}
			if tc.want == 403 && r.problemCode() != "forbidden_by_guard" {
				t.Fatalf("code = %q", r.problemCode())
			}
		})
	}
	if e.api.Count("POST /users/login") != 0 || e.api.Count("GET /users/account") != 0 || e.wizardCalls() != 0 {
		t.Fatal("a denied request reached IPEYE")
	}
	for _, tc := range []struct{ path, token string }{
		{"/healthz", ""},
		{"/metrics", "ignored-token"},
		{"/v1/snapshot", callerToken},
		{balanceRoute, accountBalanceToken},
	} {
		if r := e.doAs(t, tc.token, http.MethodGet, tc.path, "", nil); r.status != 200 {
			t.Fatalf("%s returned %d", tc.path, r.status)
		}
	}
}
