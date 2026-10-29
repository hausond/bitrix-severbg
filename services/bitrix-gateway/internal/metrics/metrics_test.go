package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestRegistry_WriteText(t *testing.T) {
	r := New()
	r.Counter("bitrix_gw_upstream_calls_total", "Вызовы портала.", "method", "result")
	r.Histogram("bitrix_gw_rate_limit_wait_seconds", "Ожидание лимита.", []float64{0.5, 1})
	r.Inc("bitrix_gw_upstream_calls_total", "crm.item.list", "ok")
	r.Inc("bitrix_gw_upstream_calls_total", "crm.item.list", "ok")
	r.Inc("bitrix_gw_upstream_calls_total", "crm.item.update", "error")
	r.Inc("bitrix_gw_upstream_calls_total", "only-one-label") // неверное число меток — игнорируется
	r.Observe("bitrix_gw_rate_limit_wait_seconds", 700*time.Millisecond)

	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"# TYPE bitrix_gw_upstream_calls_total counter",
		`bitrix_gw_upstream_calls_total{method="crm.item.list",result="ok"} 2`,
		`bitrix_gw_upstream_calls_total{method="crm.item.update",result="error"} 1`,
		`bitrix_gw_rate_limit_wait_seconds_bucket{le="0.5"} 0`,
		`bitrix_gw_rate_limit_wait_seconds_bucket{le="1"} 1`,
		`bitrix_gw_rate_limit_wait_seconds_bucket{le="+Inf"} 1`,
		"bitrix_gw_rate_limit_wait_seconds_count 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("нет строки %q в\n%s", want, out)
		}
	}
	if got := r.Total("bitrix_gw_upstream_calls_total", "method", "crm.item.update"); got != 1 {
		t.Errorf("Total(update) = %v, ожидалось 1", got)
	}
	if got := r.Total("bitrix_gw_upstream_calls_total", ""); got != 3 {
		t.Errorf("Total(все) = %v, ожидалось 3", got)
	}
	if got := r.HistogramCount("bitrix_gw_rate_limit_wait_seconds"); got != 1 {
		t.Errorf("HistogramCount = %d, ожидалось 1", got)
	}
}
