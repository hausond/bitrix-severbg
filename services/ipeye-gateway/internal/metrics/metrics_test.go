package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestRegistry_WriteText(t *testing.T) {
	r := New()
	r.Counter("ipeye_gw_upstream_calls_total", "Вызовы IPEYE.", "method", "result")
	r.Histogram("ipeye_gw_lk_queue_wait_seconds", "Ожидание очереди веб-ЛК.", []float64{0.5, 1})
	r.Inc("ipeye_gw_upstream_calls_total", "GET /users/members", "ok")
	r.Inc("ipeye_gw_upstream_calls_total", "GET /users/members", "ok")
	r.Inc("ipeye_gw_upstream_calls_total", "PATCH /users/members", "error")
	r.Inc("ipeye_gw_upstream_calls_total", "only-one-label") // неверное число меток — игнорируется
	r.Observe("ipeye_gw_lk_queue_wait_seconds", 700*time.Millisecond)

	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"# TYPE ipeye_gw_upstream_calls_total counter",
		`ipeye_gw_upstream_calls_total{method="GET /users/members",result="ok"} 2`,
		`ipeye_gw_upstream_calls_total{method="PATCH /users/members",result="error"} 1`,
		`ipeye_gw_lk_queue_wait_seconds_bucket{le="0.5"} 0`,
		`ipeye_gw_lk_queue_wait_seconds_bucket{le="1"} 1`,
		`ipeye_gw_lk_queue_wait_seconds_bucket{le="+Inf"} 1`,
		"ipeye_gw_lk_queue_wait_seconds_count 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("нет строки %q в\n%s", want, out)
		}
	}
	if got := r.Total("ipeye_gw_upstream_calls_total", "method", "PATCH /users/members"); got != 1 {
		t.Errorf("Total(update) = %v, ожидалось 1", got)
	}
	if got := r.Total("ipeye_gw_upstream_calls_total", ""); got != 3 {
		t.Errorf("Total(все) = %v, ожидалось 3", got)
	}
	if got := r.HistogramCount("ipeye_gw_lk_queue_wait_seconds"); got != 1 {
		t.Errorf("HistogramCount = %d, ожидалось 1", got)
	}
}
