package problem

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"bitrix-auto/libs/go/reqid"
)

const testRequestID = "0192c3a4-5b6c-7d8e-9f00-112233445566"

func newRequest() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/deals/9001", nil)
	return r.WithContext(reqid.WithID(context.Background(), testRequestID))
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) Details {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != ContentType {
		t.Fatalf("Content-Type = %q, want %q", ct, ContentType)
	}
	var d Details
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("тело не JSON: %v", err)
	}
	if d.Status != rec.Code {
		t.Errorf("status в теле %d, в ответе %d", d.Status, rec.Code)
	}
	if d.Type != TypeBlank {
		t.Errorf("type = %q, want %q", d.Type, TypeBlank)
	}
	if d.RequestID != testRequestID {
		t.Errorf("request_id = %q, want %q", d.RequestID, testRequestID)
	}
	if d.Title == "" {
		t.Error("пустой title")
	}
	return d
}

func TestHelpers(t *testing.T) {
	tests := []struct {
		name       string
		write      func(w http.ResponseWriter, r *http.Request)
		wantStatus int
		wantCode   Code
		wantDetail string
	}{
		{"validation_failed", func(w http.ResponseWriter, r *http.Request) {
			ValidationFailed(w, r, "limit: ожидается число")
		},
			400, CodeValidationFailed, "limit: ожидается число"},
		{"unauthorized", Unauthorized, 401, CodeUnauthorized, ""},
		{"forbidden_by_guard", func(w http.ResponseWriter, r *http.Request) { ForbiddenByGuard(w, r, "режим off") },
			403, CodeForbiddenByGuard, "режим off"},
		{"not_found", func(w http.ResponseWriter, r *http.Request) {
			NotFound(w, r, "deal", "Сделка не найдена", "сделка 9001")
		},
			404, "deal_not_found", "сделка 9001"},
		{"conflict", func(w http.ResponseWriter, r *http.Request) { Conflict(w, r, "ключ занят") },
			409, CodeConflict, "ключ занят"},
		{"payload_too_large", func(w http.ResponseWriter, r *http.Request) { PayloadTooLarge(w, r, "больше 30 МБ") },
			413, CodePayloadTooLarge, "больше 30 МБ"},
		{"upstream_unavailable", func(w http.ResponseWriter, r *http.Request) {
			UpstreamUnavailable(w, r, "портал недоступен")
		},
			502, CodeUpstreamUnavailable, "портал недоступен"},
		{"outcome_unknown", func(w http.ResponseWriter, r *http.Request) {
			OutcomeUnknown(w, r, "таймаут после отправки")
		},
			504, CodeOutcomeUnknown, "таймаут после отправки"},
		{"internal", Internal, 500, CodeInternal, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tt.write(rec, newRequest())
			if rec.Code != tt.wantStatus {
				t.Fatalf("статус = %d, want %d", rec.Code, tt.wantStatus)
			}
			d := decode(t, rec)
			if d.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", d.Code, tt.wantCode)
			}
			if d.Detail != tt.wantDetail {
				t.Errorf("detail = %q, want %q", d.Detail, tt.wantDetail)
			}
		})
	}
}

func TestUnauthorized_SetsChallenge(t *testing.T) {
	rec := httptest.NewRecorder()
	Unauthorized(rec, newRequest())
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
}

func TestUpstreamRateLimited_RetryAfter(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter time.Duration
		want       string
	}{
		{"rounds_up", 1500 * time.Millisecond, "2"},
		{"whole_seconds", 3 * time.Second, "3"},
		{"zero_is_one", 0, "1"},
		{"negative_is_one", -time.Second, "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			UpstreamRateLimited(rec, newRequest(), tt.retryAfter, "")
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("статус = %d", rec.Code)
			}
			if got := rec.Header().Get("Retry-After"); got != tt.want {
				t.Errorf("Retry-After = %q, want %q", got, tt.want)
			}
			if d := decode(t, rec); d.Code != CodeUpstreamRateLimited {
				t.Errorf("code = %q", d.Code)
			}
		})
	}
}

func TestWrite_KeepsExplicitFields(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	Write(rec, r, Details{Type: "https://example.test/err", Title: "т", Status: 418, Code: "teapot", RequestID: "x"})
	var d Details
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Type != "https://example.test/err" || d.RequestID != "x" || rec.Code != 418 {
		t.Errorf("поля переопределены: %+v, статус %d", d, rec.Code)
	}
}

func TestWrite_OmitsEmptyOptional(t *testing.T) {
	rec := httptest.NewRecorder()
	Internal(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"detail", "request_id"} {
		if _, ok := m[k]; ok {
			t.Errorf("пустое поле %q есть в ответе", k)
		}
	}
}

func TestNotFoundCode(t *testing.T) {
	if got := NotFoundCode("pseudo_user"); got != "pseudo_user_not_found" {
		t.Errorf("NotFoundCode = %q", got)
	}
}
