package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestRegistry_WriteText(t *testing.T) {
	r := New()
	r.Counter("pc_admin_http_requests_total", "Запросы.", "method", "result")
	r.Histogram("pc_admin_http_request_duration_seconds", "Длительность.", []float64{0.5, 1})
	r.Inc("pc_admin_http_requests_total", "listMachines", "ok")
	r.Inc("pc_admin_http_requests_total", "listMachines", "ok")
	r.Inc("pc_admin_http_requests_total", "createMachine", "error")
	r.Inc("pc_admin_http_requests_total", "only-one-label") // неверное число меток — игнорируется
	r.Observe("pc_admin_http_request_duration_seconds", 700*time.Millisecond)

	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"# TYPE pc_admin_http_requests_total counter",
		`pc_admin_http_requests_total{method="listMachines",result="ok"} 2`,
		`pc_admin_http_requests_total{method="createMachine",result="error"} 1`,
		`pc_admin_http_request_duration_seconds_bucket{le="0.5"} 0`,
		`pc_admin_http_request_duration_seconds_bucket{le="1"} 1`,
		`pc_admin_http_request_duration_seconds_bucket{le="+Inf"} 1`,
		"pc_admin_http_request_duration_seconds_count 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("нет строки %q в\n%s", want, out)
		}
	}
	if got := r.Total("pc_admin_http_requests_total", "method", "createMachine"); got != 1 {
		t.Errorf("Total(update) = %v, ожидалось 1", got)
	}
	if got := r.Total("pc_admin_http_requests_total", ""); got != 3 {
		t.Errorf("Total(все) = %v, ожидалось 3", got)
	}
	if got := r.HistogramCount("pc_admin_http_request_duration_seconds"); got != 1 {
		t.Errorf("HistogramCount = %d, ожидалось 1", got)
	}
}

func TestRegistry_Gauge(t *testing.T) {
	r := New()
	r.Gauge("pc_admin_poll_queue_depth", "Очередь.")
	r.Gauge("pc_admin_by_kind", "По видам.", "kind")
	r.Set("pc_admin_poll_queue_depth", 5)
	r.Set("pc_admin_poll_queue_depth", 2) // значение заменяется, а не складывается
	r.Set("pc_admin_by_kind", 7, "ports")
	r.Set("pc_admin_by_kind", 1, "too", "many") // неверное число меток — игнорируется
	if got := r.GaugeValue("pc_admin_poll_queue_depth"); got != 2 {
		t.Errorf("значение: %v", got)
	}
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# TYPE pc_admin_poll_queue_depth gauge", "pc_admin_poll_queue_depth 2", `pc_admin_by_kind{kind="ports"} 7`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("нет %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "too") {
		t.Error("значение с неверным числом меток попало в вывод")
	}
}
