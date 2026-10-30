package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
)

type fakeEngine struct{ h workflow.Health }

func (f *fakeEngine) Health() workflow.Health { return f.h }

type fakeOCR struct{ err error }

func (f fakeOCR) Health(context.Context) ([]string, error) {
	return []string{"passport", "pdf", "tesseract"}, f.err
}

type fakeDB struct{ st requests.Stats }

func (fakeDB) Ping(context.Context) error { return nil }

func (f fakeDB) Stats(context.Context) (requests.Stats, error) { return f.st, nil }

func get(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHandler(t *testing.T) {
	now := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
	eng := &fakeEngine{}
	ocr := &fakeOCR{}
	db := fakeDB{st: requests.Stats{Total: 1, ByStatus: map[requests.Status]int{requests.StatusDone: 1},
		ByVerdict: map[string]int{"PASS": 1}}}
	srv := httptest.NewServer(Handler(Deps{Engine: eng, OCR: ocr, DB: db, Mode: "shadow",
		PollInterval: 30 * time.Second, Now: func() time.Time { return now }}))
	defer srv.Close()

	if code, _ := get(t, srv, "/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("до опроса /healthz: %d", code)
	}
	eng.h = workflow.Health{LastPollAt: now, LastPollOKAt: now, Polls: 1}
	if code, body := get(t, srv, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz: %d %s", code, body)
	}
	ocr.err = errors.New("сервис распознавания недоступен")
	if code, body := get(t, srv, "/healthz"); code != http.StatusServiceUnavailable || !strings.Contains(body, "недоступен") {
		t.Fatalf("/healthz без распознавания: %d %s", code, body)
	}
	eng.h.LastPollOKAt = now.Add(-10 * time.Minute)
	ocr.err = nil
	if code, _ := get(t, srv, "/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("давний опрос: %d", code)
	}
	_, metrics := get(t, srv, "/metrics")
	for _, want := range []string{`ipeye_requests{status="done"} 1`, `ipeye_verdicts{verdict="PASS"} 1`, "ipeye_polls_total 1", "ipeye_ocr_up 1"} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("/metrics без %q:\n%s", want, metrics)
		}
	}
}
