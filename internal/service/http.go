package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"ipeye-access/internal/store"
)

// HTTPHandler — /healthz и /metrics. Без ПДн: только статусы и счётчики.
//
// pollInterval — для проверки свежести последнего опроса Битрикс24
// (портал не дёргается на каждый /healthz: лимит запросов общий).
func (e *Engine) HTTPHandler(pollInterval time.Duration) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		e.serveHealth(w, r, pollInterval)
	})
	mux.HandleFunc("/metrics", e.serveMetrics)
	return mux
}

type component struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Info  string `json:"info,omitempty"`
}

func (e *Engine) serveHealth(w http.ResponseWriter, r *http.Request, pollInterval time.Duration) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	h := e.Health()
	now := e.d.Now()

	bx := component{OK: true}
	switch {
	case h.LastPollAt.IsZero():
		bx = component{OK: false, Error: "опроса ещё не было"}
	case h.LastPollError != "":
		bx = component{OK: false, Error: h.LastPollError}
	case now.Sub(h.LastPollOKAt) > 3*pollInterval+time.Minute:
		bx = component{OK: false, Error: "давно не было успешного опроса"}
	}
	if !h.LastPollOKAt.IsZero() {
		bx.Info = "последний успешный опрос " + h.LastPollOKAt.Format(time.RFC3339)
	}

	ocr := component{OK: true}
	if engines, err := e.d.OCR.Health(ctx); err != nil {
		ocr = component{OK: false, Error: err.Error()}
	} else {
		ocr.Info = "движки: " + strings.Join(engines, ", ")
	}

	db := component{OK: true}
	if err := e.d.Store.Ping(ctx); err != nil {
		db = component{OK: false, Error: err.Error()}
	}

	// IPEYE — по последнему чтению ЛК в цикле (на каждый /healthz API не дёргаем).
	ip := component{OK: true, Info: "ещё не читался"}
	switch {
	case h.IPEYEError != "":
		ip = component{OK: false, Error: h.IPEYEError}
	case !h.IPEYEOKAt.IsZero():
		ip.Info = "последнее чтение ЛК " + h.IPEYEOKAt.Format(time.RFC3339)
	}

	status := http.StatusOK
	if !bx.OK || !ocr.OK || !db.OK || !ip.OK {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{
		"ok":      status == http.StatusOK,
		"mode":    e.opts.Mode,
		"bitrix":  bx,
		"ocr":     ocr,
		"ipeye":   ip,
		"db":      db,
		"checked": now.Format(time.RFC3339),
	})
}

// serveMetrics — формат Prometheus (text exposition).
func (e *Engine) serveMetrics(w http.ResponseWriter, r *http.Request) {
	st, err := e.d.Store.Stats(r.Context())
	if err != nil {
		http.Error(w, "база: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	h := e.Health()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	p := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }

	p("# HELP ipeye_requests Заявки в базе по статусу.")
	p("# TYPE ipeye_requests gauge")
	for _, s := range store.Statuses {
		p(`ipeye_requests{status=%q} %d`, s, st.ByStatus[s])
	}
	p("# HELP ipeye_requests_gave_up Заявки failed без автоматического повтора (нужен человек).")
	p("# TYPE ipeye_requests_gave_up gauge")
	p("ipeye_requests_gave_up %d", st.GaveUp)
	p("# HELP ipeye_verdicts Вердикты проверки.")
	p("# TYPE ipeye_verdicts gauge")
	for _, v := range sortedKeys(st.ByVerdict) {
		p(`ipeye_verdicts{verdict=%q} %d`, v, st.ByVerdict[v])
	}
	p("# HELP ipeye_reasons Коды причин REVIEW и ошибок.")
	p("# TYPE ipeye_reasons gauge")
	for _, c := range sortedKeys(st.ByReason) {
		p(`ipeye_reasons{code=%q} %d`, c, st.ByReason[c])
	}
	p("# HELP ipeye_actions_done Выполненные действия по шагам.")
	p("# TYPE ipeye_actions_done gauge")
	for _, s := range store.ActionSteps {
		p(`ipeye_actions_done{step=%q} %d`, s, st.ActionsDone[s])
	}
	p("# HELP ipeye_check_seconds_avg Среднее время проверки документов.")
	p("# TYPE ipeye_check_seconds_avg gauge")
	p("ipeye_check_seconds_avg %.1f", st.AvgCheck.Seconds())
	p("# HELP ipeye_polls_total Опросы воронки с запуска.")
	p("# TYPE ipeye_polls_total counter")
	p("ipeye_polls_total %d", h.Polls)
	p("# HELP ipeye_poll_errors_total Неудачные опросы с запуска.")
	p("# TYPE ipeye_poll_errors_total counter")
	p("ipeye_poll_errors_total %d", h.PollErrors)
	p("# HELP ipeye_processed_total Обработанные с запуска заявки по итоговому статусу.")
	p("# TYPE ipeye_processed_total counter")
	for _, s := range store.Statuses {
		if n := h.Processed[s]; n > 0 {
			p(`ipeye_processed_total{status=%q} %d`, s, n)
		}
	}
	ipeyeUp := 1
	if h.IPEYEError != "" {
		ipeyeUp = 0
	}
	p("# HELP ipeye_api_up ЛК IPEYE читается (по последнему чтению).")
	p("# TYPE ipeye_api_up gauge")
	p("ipeye_api_up %d", ipeyeUp)
	p("# HELP ipeye_user_paths Пути выдачи доступа: existing — повторная, requested — дело сотруднику.")
	p("# TYPE ipeye_user_paths gauge")
	for _, k := range sortedKeys(st.ByUserResult) {
		p(`ipeye_user_paths{path=%q} %d`, k, st.ByUserResult[k])
	}
	ocrUp := 1
	if h.OCRError != "" {
		ocrUp = 0
	}
	p("# HELP ipeye_ocr_up OCR-сервис доступен (по последней проверке).")
	p("# TYPE ipeye_ocr_up gauge")
	p("ipeye_ocr_up %d", ocrUp)
	if !h.LastPollOKAt.IsZero() {
		p("# HELP ipeye_last_poll_ok_timestamp_seconds Время последнего успешного опроса.")
		p("# TYPE ipeye_last_poll_ok_timestamp_seconds gauge")
		p("ipeye_last_poll_ok_timestamp_seconds %d", h.LastPollOKAt.Unix())
	}
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
