package maxclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestClient — клиент, направленный на тестовый сервер, с подменённым
// HTTP-клиентом (без реального TLS и без встроенных сертификатов).
func newTestClient(t *testing.T, h http.HandlerFunc, opts ...func(*Options)) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	o := Options{Token: "bot-token-example", BaseURL: srv.URL, HTTPClient: srv.Client(), Timeout: 2 * time.Second}
	for _, f := range opts {
		f(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, srv
}

func TestSendSuccess(t *testing.T) {
	var (
		gotAuth  string
		gotQuery string
		gotBody  map[string]any
	)
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"mid-123"}}}`))
	})

	id, err := c.Send(context.Background(), -74235884051018, "🔴 Домофон недоступен")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if id != "mid-123" {
		t.Fatalf("id = %q, ожидалось mid-123", id)
	}
	// Токен передаётся как есть, без схемы Bearer (так устроен Bot API MAX).
	if gotAuth != "bot-token-example" {
		t.Fatalf("Authorization = %q, ожидалось bot-token-example", gotAuth)
	}
	if !strings.Contains(gotQuery, "chat_id=-74235884051018") {
		t.Fatalf("query = %q, ожидался chat_id", gotQuery)
	}
	if gotBody["text"] != "🔴 Домофон недоступен" {
		t.Fatalf("text = %v", gotBody["text"])
	}
}

func TestSendEmptyText(t *testing.T) {
	c, _ := newTestClient(t, func(_ http.ResponseWriter, _ *http.Request) {})
	if _, err := c.Send(context.Background(), 1, "   "); err == nil {
		t.Fatal("ожидалась ошибка на пустой текст")
	}
}

func TestSendServerErrorIsRetryable(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"internal","message":"oops"}`))
	})
	_, err := c.Send(context.Background(), 1, "текст")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if !IsRetryable(err) {
		t.Fatalf("500 должен быть повторяемым: %v", err)
	}
	// Токен не должен попадать в текст ошибки.
	if strings.Contains(err.Error(), "bot-token-example") {
		t.Fatalf("токен утёк в ошибку: %v", err)
	}
}

func TestSendBadRequestNotRetryable(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"chat.not.found","message":"no chat"}`))
	})
	_, err := c.Send(context.Background(), 1, "текст")
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if IsRetryable(err) {
		t.Fatalf("400 не должен быть повторяемым: %v", err)
	}
}

func TestSendNoMid(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":""}}}`))
	})
	_, err := c.Send(context.Background(), 1, "текст")
	if err == nil {
		t.Fatal("ожидалась ошибка: в ответе нет mid")
	}
	if IsRetryable(err) {
		t.Fatalf("отсутствие mid не считается повторяемым: %v", err)
	}
}

func TestMeUnauthorized(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"verify.token","message":"bad token"}`))
	})
	err := c.Me(context.Background())
	if err == nil {
		t.Fatal("ожидалась ошибка авторизации")
	}
	if IsRetryable(err) {
		t.Fatalf("401 не должен быть повторяемым: %v", err)
	}
}

func TestMeSuccess(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			t.Errorf("path = %q, ожидался /me", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"user_id":438725120,"name":"УК СБ"}`))
	})
	if err := c.Me(context.Background()); err != nil {
		t.Fatalf("Me: %v", err)
	}
}

func TestNewRequiresToken(t *testing.T) {
	if _, err := New(Options{Token: "  "}); err == nil {
		t.Fatal("ожидалась ошибка: не задан токен")
	}
}

func TestNewDefaultAPIURL(t *testing.T) {
	c, err := New(Options{Token: "t", HTTPClient: http.DefaultClient})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.base != DefaultAPIURL {
		t.Fatalf("base = %q, ожидался %q", c.base, DefaultAPIURL)
	}
}
