package reqid

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestNew_IsUUIDv7(t *testing.T) {
	id := New()
	u, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("New() = %q: %v", id, err)
	}
	if u.Version() != 7 {
		t.Errorf("версия = %d, want 7", u.Version())
	}
	if New() == id {
		t.Error("два вызова New дали одинаковый идентификатор")
	}
}

func TestValid(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want bool
	}{
		{"uuid_v7", "0192c3a4-5b6c-7d8e-9f00-112233445566", true},
		{"uuid_v4", "3f2b8c1e-9a4d-4e6f-8b7a-1c2d3e4f5a6b", true},
		{"empty", "", false},
		{"text", "hello world", false},
		{"braces", "{0192c3a4-5b6c-7d8e-9f00-112233445566}", false},
		{"urn", "urn:uuid:0192c3a4-5b6c-7d8e-9f00-112233445566", false},
		{"bad_hex", "0192c3a4-5b6c-7d8e-9f00-11223344556z", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Valid(tt.id); got != tt.want {
				t.Errorf("Valid(%q) = %v, want %v", tt.id, got, tt.want)
			}
		})
	}
}

func TestMiddleware(t *testing.T) {
	const incoming = "0192c3a4-5b6c-7d8e-9f00-112233445566"
	tests := []struct {
		name     string
		header   string
		wantSame bool
	}{
		{"accepts_incoming", incoming, true},
		{"creates_when_missing", "", false},
		{"replaces_invalid", "line1\nline2", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var seen string
			h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = FromContext(r.Context())
			}))
			req := httptest.NewRequest(http.MethodGet, "/v1/deals", nil)
			if tt.header != "" {
				req.Header.Set(Header, tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			got := rec.Header().Get(Header)
			if got != seen {
				t.Errorf("в ответе %q, в context %q", got, seen)
			}
			if !Valid(got) {
				t.Errorf("идентификатор %q — не UUID", got)
			}
			if (got == incoming) != tt.wantSame {
				t.Errorf("идентификатор %q, входящий %q, ожидалось совпадение: %v", got, tt.header, tt.wantSame)
			}
		})
	}
}

func TestFromContext_Empty(t *testing.T) {
	if id := FromContext(context.Background()); id != "" {
		t.Errorf("FromContext без идентификатора = %q", id)
	}
}

func TestEditRequest(t *testing.T) {
	t.Run("sets_from_context", func(t *testing.T) {
		const id = "0192c3a4-5b6c-7d8e-9f00-112233445566"
		ctx := WithID(context.Background(), id)
		req := httptest.NewRequest(http.MethodGet, "http://gw/v1/deals", nil)
		if err := EditRequest(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get(Header); got != id {
			t.Errorf("заголовок = %q, want %q", got, id)
		}
	})
	t.Run("keeps_header_without_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://gw/v1/deals", nil)
		if err := EditRequest(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get(Header); got != "" {
			t.Errorf("заголовок = %q, want пусто", got)
		}
	})
}
