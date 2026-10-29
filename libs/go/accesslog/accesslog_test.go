package accesslog

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bitrix-auto/libs/go/reqid"
)

func newLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func lastRecord(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("записей %d, want 1: %q", len(lines), buf.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("запись не JSON: %v", err)
	}
	return m
}

func TestMiddleware_Fields(t *testing.T) {
	const secret = "example-secret-9001"
	var buf bytes.Buffer
	h := reqid.Middleware(Middleware(newLogger(&buf), Options{})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			SetCaller(r.Context(), "video-access")
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"password":"` + secret + `"}`))
		})))

	req := httptest.NewRequest(http.MethodPost, "/v1/deals/9001/emails?token=abc&to=x", strings.NewReader(`{"html":"`+secret+`"}`))
	req.Header.Set("Authorization", "Bearer tok-secret")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if strings.Contains(buf.String(), secret) || strings.Contains(buf.String(), "tok-secret") ||
		strings.Contains(buf.String(), "token=abc") {
		t.Fatalf("в журнал попали тело, заголовки или query: %s", buf.String())
	}
	m := lastRecord(t, &buf)
	want := map[string]any{
		"level": "INFO", "msg": "запрос обработан", "method": "POST",
		"path": "/v1/deals/9001/emails", "status": float64(201), "caller": "video-access",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	if id, _ := m["request_id"].(string); !reqid.Valid(id) {
		t.Errorf("request_id = %v", m["request_id"])
	}
	if _, ok := m["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms = %v", m["duration_ms"])
	}
}

func TestMiddleware_StatusAndLevel(t *testing.T) {
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		wantCode  float64
		wantLevel string
	}{
		{"implicit_200", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }, 200, "INFO"},
		{"nothing_written", func(w http.ResponseWriter, r *http.Request) {}, 200, "INFO"},
		{"client_error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }, 401, "INFO"},
		{"server_error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }, 502, "ERROR"},
		{"second_write_header_ignored", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			w.WriteHeader(500)
		}, 404, "INFO"},
		{"write_then_header", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("x"))
			w.WriteHeader(500)
		}, 200, "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			h := Middleware(newLogger(&buf), Options{})(tt.handler)
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
			m := lastRecord(t, &buf)
			if m["status"] != tt.wantCode || m["level"] != tt.wantLevel {
				t.Errorf("status=%v level=%v, want %v %v", m["status"], m["level"], tt.wantCode, tt.wantLevel)
			}
			if _, ok := m["request_id"]; ok {
				t.Error("request_id без reqid.Middleware")
			}
			if _, ok := m["caller"]; ok {
				t.Error("caller без авторизации")
			}
		})
	}
}

func TestMiddleware_PathOption(t *testing.T) {
	var buf bytes.Buffer
	mask := func(r *http.Request) string { return "/v1/pseudo-users/***" }
	h := Middleware(newLogger(&buf), Options{Path: mask})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/pseudo-users/test_kv9001", nil))
	if strings.Contains(buf.String(), "test_kv9001") {
		t.Fatalf("логин в журнале: %s", buf.String())
	}
	if m := lastRecord(t, &buf); m["path"] != "/v1/pseudo-users/***" {
		t.Errorf("path = %v", m["path"])
	}
}

func TestMiddleware_Flush(t *testing.T) {
	var buf bytes.Buffer
	h := Middleware(newLogger(&buf), Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush через ResponseController: %v", err)
		}
		w.(http.Flusher).Flush()
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/deals/1/files/2", nil))
	if !rec.Flushed {
		t.Error("Flush не дошёл до исходного ResponseWriter")
	}
}

func TestSetCaller_OutsideMiddleware(t *testing.T) {
	// Без Middleware в context нет записи — вызов ничего не делает и не паникует.
	SetCaller(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "parking")
}
