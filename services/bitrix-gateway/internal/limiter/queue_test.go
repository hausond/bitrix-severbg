package limiter

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestNew_Validation(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    Options
	}{
		{"zero_rps", Options{MaxWait: time.Second}},
		{"zero_wait", Options{RPS: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.o); err == nil {
				t.Fatal("ожидалась ошибка")
			}
		})
	}
}

func TestQueue_Wait_SpacesRequests(t *testing.T) {
	q, err := New(Options{RPS: 20, MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := q.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// Первый — сразу, ещё два — через 50 мс каждый.
	if d := time.Since(start); d < 90*time.Millisecond {
		t.Errorf("3 запроса при 20/с прошли за %s, ожидалось ≥ 100 мс", d)
	}
}

func TestQueue_Wait_RejectsWhenQueueTooLong(t *testing.T) {
	var mu sync.Mutex
	rejected := 0
	q, err := New(Options{RPS: 1, MaxWait: 500 * time.Millisecond, Observer: func(_ time.Duration, r bool) {
		mu.Lock()
		defer mu.Unlock()
		if r {
			rejected++
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Следующий слот — через 1 с, а ждать можно 0,5 с.
	err = q.Wait(context.Background())
	var we *WaitError
	if !errors.As(err, &we) || !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("ожидался WaitError, получено %v", err)
	}
	if we.RetryAfter <= 0 || we.RetryAfter > time.Second {
		t.Errorf("RetryAfter = %s, ожидалось (0, 1с]", we.RetryAfter)
	}
	if rejected != 1 {
		t.Errorf("отказов в метриках %d, ожидался 1", rejected)
	}
}

func TestQueue_Wait_RespectsContextDeadline(t *testing.T) {
	q, err := New(Options{RPS: 1, MaxWait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_ = q.Wait(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := q.Wait(ctx); !errors.Is(err, ErrQueueTimeout) {
		t.Fatalf("срок ctx короче очереди — ожидался отказ очереди, получено %v", err)
	}
}

func TestQueue_Wait_CancelReturnsSlot(t *testing.T) {
	q, err := New(Options{RPS: 5, MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_ = q.Wait(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- q.Wait(ctx) }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("ожидалась отмена, получено %v", err)
	}
}
