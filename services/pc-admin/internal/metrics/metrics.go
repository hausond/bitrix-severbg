package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DurationBuckets — границы гистограмм длительности, секунды.
var DurationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120}

// Registry — метрики шлюза. Безопасен для горутин.
type Registry struct {
	mu       sync.Mutex
	counters map[string]*counterVec
	gauges   map[string]*counterVec
	histos   map[string]*histoVec
	order    []string
	help     map[string]string
	kind     map[string]string
}

// New создаёт пустой реестр.
func New() *Registry {
	return &Registry{counters: map[string]*counterVec{}, gauges: map[string]*counterVec{}, histos: map[string]*histoVec{},
		help: map[string]string{}, kind: map[string]string{}}
}

type counterVec struct {
	labels []string
	values map[string]float64
}

type histoVec struct {
	labels  []string
	buckets []float64
	series  map[string]*histo
}

type histo struct {
	counts []uint64
	sum    float64
	count  uint64
}

// Counter объявляет счётчик name с метками labels.
func (r *Registry) Counter(name, help string, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.kind[name]; ok {
		return
	}
	r.counters[name] = &counterVec{labels: labels, values: map[string]float64{}}
	r.declare(name, help, "counter")
}

// Gauge объявляет измеритель name с метками labels (значение, которое растёт и убывает).
func (r *Registry) Gauge(name, help string, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.kind[name]; ok {
		return
	}
	r.gauges[name] = &counterVec{labels: labels, values: map[string]float64{}}
	r.declare(name, help, "gauge")
}

// Set задаёт значение измерителя; values — значения меток по порядку объявления.
func (r *Registry) Set(name string, v float64, values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.gauges[name]
	if !ok || len(values) != len(g.labels) {
		return
	}
	g.values[labelKey(values)] = v
}

// GaugeValue возвращает значение измерителя без меток (для тестов); нет такого — 0.
func (r *Registry) GaugeValue(name string, values ...string) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g, ok := r.gauges[name]; ok {
		return g.values[labelKey(values)]
	}
	return 0
}

// Histogram объявляет гистограмму name с границами buckets и метками labels.
func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.kind[name]; ok {
		return
	}
	r.histos[name] = &histoVec{labels: labels, buckets: buckets, series: map[string]*histo{}}
	r.declare(name, help, "histogram")
}

func (r *Registry) declare(name, help, kind string) {
	r.order = append(r.order, name)
	r.help[name] = help
	r.kind[name] = kind
}

// Inc увеличивает счётчик на 1; values — значения меток по порядку объявления.
func (r *Registry) Inc(name string, values ...string) {
	r.Add(name, 1, values...)
}

// Add увеличивает счётчик на delta.
func (r *Registry) Add(name string, delta float64, values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.counters[name]
	if !ok || len(values) != len(c.labels) {
		return
	}
	c.values[labelKey(values)] += delta
}

// Observe добавляет наблюдение в гистограмму.
func (r *Registry) Observe(name string, d time.Duration, values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.histos[name]
	if !ok || len(values) != len(h.labels) {
		return
	}
	key := labelKey(values)
	s, ok := h.series[key]
	if !ok {
		s = &histo{counts: make([]uint64, len(h.buckets))}
		h.series[key] = s
	}
	v := d.Seconds()
	for i, b := range h.buckets {
		if v <= b {
			s.counts[i]++
		}
	}
	s.sum += v
	s.count++
}

// Total — сумма счётчика по всем значениям меток, у которых метка label равна
// одному из values (пусто — по всем). Для итоговой записи в журнал.
func (r *Registry) Total(name, label string, values ...string) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.counters[name]
	if !ok {
		return 0
	}
	idx := -1
	for i, l := range c.labels {
		if l == label {
			idx = i
		}
	}
	want := map[string]bool{}
	for _, v := range values {
		want[v] = true
	}
	var sum float64
	for key, v := range c.values {
		if idx < 0 || len(values) == 0 || want[splitKey(key)[idx]] {
			sum += v
		}
	}
	return sum
}

// HistogramCount — число наблюдений гистограммы по всем меткам.
func (r *Registry) HistogramCount(name string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.histos[name]
	if !ok {
		return 0
	}
	var n uint64
	for _, s := range h.series {
		n += s.count
	}
	return n
}

// WriteText пишет все метрики в текстовом формате Prometheus 0.0.4.
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, name := range r.order {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, r.help[name], name, r.kind[name])
		if c, ok := r.counters[name]; ok {
			for _, key := range sortedKeys(c.values) {
				fmt.Fprintf(&b, "%s%s %s\n", name, labelText(c.labels, splitKey(key), "", ""), formatFloat(c.values[key]))
			}
			continue
		}
		if g, ok := r.gauges[name]; ok {
			for _, key := range sortedKeys(g.values) {
				fmt.Fprintf(&b, "%s%s %s\n", name, labelText(g.labels, splitKey(key), "", ""), formatFloat(g.values[key]))
			}
			continue
		}
		h := r.histos[name]
		keys := make([]string, 0, len(h.series))
		for k := range h.series {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			writeHisto(&b, name, h, key)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeHisto(b *strings.Builder, name string, h *histoVec, key string) {
	s := h.series[key]
	values := splitKey(key)
	for i, bound := range h.buckets {
		fmt.Fprintf(b, "%s_bucket%s %d\n", name, labelText(h.labels, values, "le", formatFloat(bound)), s.counts[i])
	}
	fmt.Fprintf(b, "%s_bucket%s %d\n", name, labelText(h.labels, values, "le", "+Inf"), s.count)
	fmt.Fprintf(b, "%s_sum%s %s\n", name, labelText(h.labels, values, "", ""), formatFloat(s.sum))
	fmt.Fprintf(b, "%s_count%s %d\n", name, labelText(h.labels, values, "", ""), s.count)
}

const keySep = "\x00"

func labelKey(values []string) string { return strings.Join(values, keySep) }

func splitKey(key string) []string {
	if key == "" {
		return nil
	}
	return strings.Split(key, keySep)
}

func sortedKeys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func labelText(labels, values []string, extraName, extraValue string) string {
	var parts []string
	for i, l := range labels {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		parts = append(parts, l+"="+strconv.Quote(v))
	}
	if extraName != "" {
		parts = append(parts, extraName+"="+strconv.Quote(extraValue))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func formatFloat(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
