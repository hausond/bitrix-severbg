package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"

	"bitrix-auto/services/video-access/internal/domain/requests"
	"bitrix-auto/services/video-access/internal/domain/workflow"
	"bitrix-auto/services/video-access/internal/httpapi/gen"
)

// GetHealthz — процесс жив: всегда 200, зависимости не проверяются.
func (s *Server) GetHealthz(_ context.Context, _ gen.GetHealthzRequestObject) (gen.GetHealthzResponseObject, error) {
	return newJSON(http.StatusOK, gen.Health{Status: gen.HealthStatusOk})
}

// GetReadyz — база и обязательные зависимости; 503 с перечнем неготовых.
func (s *Server) GetReadyz(ctx context.Context, _ gen.GetReadyzRequestObject) (gen.GetReadyzResponseObject, error) {
	checks := s.readiness(ctx)
	out := gen.Readiness{Status: gen.ReadinessStatusOk, Checks: checks}
	status := http.StatusOK
	for _, c := range checks {
		if !c.Ok {
			out.Status, status = gen.ReadinessStatusUnavailable, http.StatusServiceUnavailable
		}
	}
	return newJSON(status, out)
}

// readiness проверяет базу и зависимости (их /readyz — параллельно, каждую со
// сроком CheckTimeout) и добавляет итог последнего цикла: внешние системы на
// каждый запрос не опрашиваются — это делают шлюзы и рабочий цикл.
func (s *Server) readiness(ctx context.Context) []gen.DependencyCheck {
	now := s.o.Now().UTC()
	checks := make([]gen.DependencyCheck, 1+len(s.o.Dependencies))
	var wg sync.WaitGroup
	run := func(i int, name gen.DependencyCheckName, check func(context.Context) error) {
		defer wg.Done()
		cctx, cancel := context.WithTimeout(ctx, s.o.CheckTimeout)
		defer cancel()
		c := gen.DependencyCheck{Name: name, Ok: true, CheckedAt: &now}
		if err := check(cctx); err != nil {
			detail := err.Error()
			c.Ok, c.Detail = false, &detail
		}
		checks[i] = c
	}
	wg.Add(len(checks))
	go run(0, gen.Db, func(ctx context.Context) error {
		if err := s.o.DB.Ping(ctx); err != nil {
			return fmt.Errorf("база недоступна")
		}
		return nil
	})
	for i, d := range s.o.Dependencies {
		go run(i+1, d.Name, d.Ready)
	}
	wg.Wait()
	h := s.o.Engine.Health()
	for i := range checks {
		if problemText := cycleProblem(h, checks[i].Name); checks[i].Ok && problemText != "" {
			checks[i].Ok, checks[i].Detail = false, &problemText
		}
	}
	return checks
}

// cycleProblem — что не так с зависимостью по итогам последнего цикла. Текст
// ошибки цикла наружу не идёт — только факт.
func cycleProblem(h workflow.Health, name gen.DependencyCheckName) string {
	switch {
	case name == gen.BitrixGateway && h.LastPollError != "":
		return "последний опрос воронки через шлюз не удался"
	case name == gen.IpeyeGateway && h.IPEYEError != "":
		return "последнее чтение ЛК IPEYE через шлюз не удалось"
	case name == gen.Documents && h.OCRError != "":
		return "последняя проверка распознавания не удалась"
	}
	return ""
}

// GetMetrics — метрики в текстовом формате Prometheus. Без ПДн и меток с
// высокой кардинальностью: статусы, вердикты, коды причин, шаги.
func (s *Server) GetMetrics(ctx context.Context, _ gen.GetMetricsRequestObject) (gen.GetMetricsResponseObject, error) {
	st, err := s.o.DB.Stats(ctx)
	if err != nil {
		return nil, fmt.Errorf("метрики: база: %w", err)
	}
	var b bytes.Buffer
	writeMetrics(&b, st, s.o.Engine.Health())
	return jsonResponse{status: http.StatusOK, contentType: "text/plain; version=0.0.4; charset=utf-8", body: b.Bytes()}, nil
}

func writeMetrics(b *bytes.Buffer, st requests.Stats, h workflow.Health) {
	p := func(format string, a ...any) { fmt.Fprintf(b, format+"\n", a...) }
	p("# HELP ipeye_requests Заявки в базе по статусу.")
	p("# TYPE ipeye_requests gauge")
	for _, s := range requests.Statuses {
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
	for _, s := range requests.ActionSteps {
		p(`ipeye_actions_done{step=%q} %d`, s, st.ActionsDone[s])
	}
	p("# HELP ipeye_check_seconds_avg Среднее время проверки документов.")
	p("# TYPE ipeye_check_seconds_avg gauge")
	p("ipeye_check_seconds_avg %.1f", st.AvgCheck.Seconds())
	writeRuntimeMetrics(p, st, h)
}

func writeRuntimeMetrics(p func(string, ...any), st requests.Stats, h workflow.Health) {
	p("# HELP ipeye_polls_total Опросы воронки с запуска.")
	p("# TYPE ipeye_polls_total counter")
	p("ipeye_polls_total %d", h.Polls)
	p("# HELP ipeye_poll_errors_total Неудачные опросы с запуска.")
	p("# TYPE ipeye_poll_errors_total counter")
	p("ipeye_poll_errors_total %d", h.PollErrors)
	p("# HELP ipeye_processed_total Обработанные с запуска заявки по итоговому статусу.")
	p("# TYPE ipeye_processed_total counter")
	for _, s := range requests.Statuses {
		if n := h.Processed[s]; n > 0 {
			p(`ipeye_processed_total{status=%q} %d`, s, n)
		}
	}
	p("# HELP ipeye_api_up ЛК IPEYE читается (по последнему чтению).")
	p("# TYPE ipeye_api_up gauge")
	p("ipeye_api_up %d", boolGauge(h.IPEYEError == ""))
	p("# HELP ipeye_user_paths Пути выдачи доступа: existing — повторная, requested — дело сотруднику.")
	p("# TYPE ipeye_user_paths gauge")
	for _, k := range sortedKeys(st.ByUserResult) {
		p(`ipeye_user_paths{path=%q} %d`, k, st.ByUserResult[k])
	}
	p("# HELP ipeye_ocr_up OCR-сервис доступен (по последней проверке).")
	p("# TYPE ipeye_ocr_up gauge")
	p("ipeye_ocr_up %d", boolGauge(h.OCRError == ""))
	if !h.LastPollOKAt.IsZero() {
		p("# HELP ipeye_last_poll_ok_timestamp_seconds Время последнего успешного опроса.")
		p("# TYPE ipeye_last_poll_ok_timestamp_seconds gauge")
		p("ipeye_last_poll_ok_timestamp_seconds %d", h.LastPollOKAt.Unix())
	}
}

func boolGauge(ok bool) int {
	if ok {
		return 1
	}
	return 0
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
