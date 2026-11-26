package bearer

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"bitrix-auto/libs/go/accesslog"
	"bitrix-auto/libs/go/problem"
)

// Токены — только выдуманные.
const (
	tokenVideo   = "example-token-video-0001"
	tokenParking = "example-token-parking-0002"
)

func newAuth(t *testing.T) *Authenticator {
	t.Helper()
	a, err := New(map[string]string{"video-access": tokenVideo, "parking": tokenParking})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMiddleware(t *testing.T) {
	tests := []struct {
		name       string
		header     string
		wantStatus int
		wantCaller string
	}{
		{"video_access", "Bearer " + tokenVideo, 200, "video-access"},
		{"parking", "Bearer " + tokenParking, 200, "parking"},
		{"scheme_case_insensitive", "bearer " + tokenVideo, 200, "video-access"},
		{"extra_spaces", "  Bearer   " + tokenVideo + " ", 200, "video-access"},
		{"missing", "", 401, ""},
		{"wrong_token", "Bearer test-token-unknown", 401, ""},
		{"prefix_of_token", "Bearer " + tokenVideo[:10], 401, ""},
		{"basic_scheme", "Basic " + tokenVideo, 401, ""},
		{"no_token", "Bearer", 401, ""},
		{"empty_token", "Bearer  ", 401, ""},
	}
	a := newAuth(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			called := false
			h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				got, _ = CallerFromContext(r.Context())
			}))
			req := httptest.NewRequest(http.MethodGet, "/v1/deals", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("статус = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got != tt.wantCaller {
				t.Errorf("caller = %q, want %q", got, tt.wantCaller)
			}
			if tt.wantStatus == 401 {
				if called {
					t.Error("обработчик вызван без авторизации")
				}
				checkUnauthorized(t, rec)
			}
		})
	}
}

func checkUnauthorized(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != problem.ContentType {
		t.Errorf("Content-Type = %q", ct)
	}
	var d problem.Details
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Code != problem.CodeUnauthorized {
		t.Errorf("code = %q", d.Code)
	}
	if strings.Contains(rec.Body.String(), "test-token") {
		t.Error("токен в теле ответа")
	}
}

func TestMiddleware_CallerInAccessLog(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	h := accesslog.Middleware(logger, accesslog.Options{})(newAuth(t).Middleware(http.NotFoundHandler()))
	req := httptest.NewRequest(http.MethodGet, "/v1/deals", nil)
	req.Header.Set("Authorization", "Bearer "+tokenParking)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !strings.Contains(buf.String(), `"caller":"parking"`) {
		t.Errorf("caller не попал в журнал: %s", buf.String())
	}
	if strings.Contains(buf.String(), tokenParking) {
		t.Error("токен в журнале")
	}
}

func TestNew_Errors(t *testing.T) {
	tests := []struct {
		name   string
		tokens map[string]string
	}{
		{"empty", nil},
		{"empty_token", map[string]string{"parking": " "}},
		{"empty_name", map[string]string{"": "x"}},
		{"duplicate_token", map[string]string{"parking": "same", "video-access": "same"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.tokens)
			if err == nil {
				t.Fatal("ошибки нет")
			}
			if strings.Contains(err.Error(), "same") {
				t.Errorf("значение токена в ошибке: %v", err)
			}
		})
	}
}

func TestParseEnv(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"BITRIX_GW_TOKEN_VIDEO_ACCESS=" + tokenVideo,
		"BITRIX_GW_TOKEN_PARKING=" + tokenParking,
		"IPEYE_GW_TOKEN_VIDEO_ACCESS=test-token-other",
		"BITRIX_GW_WEBHOOK_URL=https://example.test/rest/1/x/",
	}
	a, err := parseEnv("BITRIX_GW", env)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := a.Callers(), []string{"parking", "video-access"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Callers() = %v, want %v", got, want)
	}
	if name, ok := a.Authenticate("Bearer " + tokenVideo); !ok || name != "video-access" {
		t.Errorf("authenticate = %q %v", name, ok)
	}
	if _, ok := a.Authenticate("Bearer test-token-other"); ok {
		t.Error("принят токен другого сервиса")
	}
}

func TestParseEnv_Errors(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		env    []string
	}{
		{"bad_prefix", "bitrix-gw", []string{"bitrix-gw_TOKEN_X=1"}},
		{"no_tokens", "DOCUMENTS", []string{"PATH=/usr/bin"}},
		{"bad_caller", "DOCUMENTS", []string{"DOCUMENTS_TOKEN_video-access=test-token"}},
		{"empty_value", "DOCUMENTS", []string{"DOCUMENTS_TOKEN_VIDEO_ACCESS="}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseEnv(tt.prefix, tt.env); err == nil {
				t.Fatal("ошибки нет")
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("LIBSGOTEST_TOKEN_PANEL", "test-token-panel")
	a, err := FromEnv("LIBSGOTEST")
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Callers(); len(got) != 1 || got[0] != "panel" {
		t.Errorf("Callers() = %v", got)
	}
}

func TestCallerFromContext(t *testing.T) {
	if _, ok := CallerFromContext(context.Background()); ok {
		t.Error("caller в пустом context")
	}
	if name, ok := CallerFromContext(WithCaller(context.Background(), "panel")); !ok || name != "panel" {
		t.Errorf("CallerFromContext = %q %v", name, ok)
	}
}
