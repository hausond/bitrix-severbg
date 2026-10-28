package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Health ходит на /readyz: 200 — движки, 503 — сервис не готов (с перечнем проблем).
func TestOCRServiceHealthUsesReadyz(t *testing.T) {
	ready := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("запрос к %s, ждали /readyz", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable","engines":["tesseract"],"problems":["нет Tesseract"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","engines":["tesseract","pdf"]}`))
	}))
	defer srv.Close()
	s, err := NewOCRService(srv.URL, "tesseract", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	engines, err := s.Health(context.Background())
	if err != nil || len(engines) != 2 {
		t.Fatalf("готов: %v %v", engines, err)
	}
	ready = false
	if _, err := s.Health(context.Background()); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("503 должен быть ErrServiceUnavailable: %v", err)
	}
}
