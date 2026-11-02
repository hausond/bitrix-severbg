package app

import (
	"sync"
	"time"

	"bitrix-auto/services/video-access/internal/httpapi"
)

// scheduler — состояние рабочего цикла для API панели: идёт ли цикл, поставлен ли
// внеочередной (POST /v1/cycles) и итог последнего. Безопасен для горутин.
type scheduler struct {
	mu      sync.Mutex
	running bool
	queued  bool
	last    *httpapi.CycleRun
	wake    chan struct{}
}

func newScheduler() *scheduler {
	return &scheduler{wake: make(chan struct{}, 1)}
}

// Enqueue ставит внеочередной цикл; цикл идёт или уже поставлен — httpapi.ErrCycleBusy.
func (s *scheduler) Enqueue(time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || s.queued {
		return httpapi.ErrCycleBusy
	}
	s.queued = true
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// State — последний цикл и стоит ли внеочередной.
func (s *scheduler) State() httpapi.CycleState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := httpapi.CycleState{Queued: s.queued}
	if s.last != nil {
		last := *s.last
		st.Last = &last
	}
	return st
}

// Wake — сигнал о внеочередном цикле (рабочий цикл ждёт его вместе с интервалом опроса).
func (s *scheduler) Wake() <-chan struct{} { return s.wake }

// begin отмечает начало цикла: поставленный внеочередной цикл — это он.
func (s *scheduler) begin(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.queued = true, false
	select {
	case <-s.wake:
	default:
	}
	s.last = &httpapi.CycleRun{StartedAt: now}
}

// finish отмечает конец цикла; cycleErr — ошибка цикла (текст без ПДн).
func (s *scheduler) finish(now time.Time, processed int, cycleErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	if s.last == nil {
		return
	}
	s.last.FinishedAt, s.last.Processed = now, processed
	if cycleErr != nil {
		s.last.Error = cycleErr.Error()
	}
}
