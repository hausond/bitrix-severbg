package gate

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestNew_RejectsZeroWait(t *testing.T) {
	if _, err := New(0, nil); err == nil {
		t.Fatal("ожидалась ошибка")
	}
}

func TestAcquire_OneAtATime(t *testing.T) {
	var (
		mu       sync.Mutex
		rejected int
	)
	g, err := New(50*time.Millisecond, func(_ time.Duration, r bool) {
		if r {
			mu.Lock()
			rejected++
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Место занято: второй не дождётся и получит отказ с RetryAfter.
	_, err = g.Acquire(context.Background())
	var we *WaitError
	if !errors.As(err, &we) || !errors.Is(err, ErrQueueTimeout) || we.RetryAfter != 50*time.Millisecond || we.Error() == "" {
		t.Fatalf("ожидался отказ очереди, получено %v", err)
	}
	mu.Lock()
	if rejected != 1 {
		t.Errorf("отказов %d, ожидался 1", rejected)
	}
	mu.Unlock()

	// После освобождения место снова доступно.
	release()
	release2, err := g.Acquire(context.Background())
	if err != nil {
		t.Fatalf("после освобождения: %v", err)
	}
	release2()
}

func TestAcquire_ContextCanceled(t *testing.T) {
	g, _ := New(time.Minute, nil)
	release, _ := g.Acquire(context.Background())
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ожидалась отмена, получено %v", err)
	}
}

func TestAcquire_WaitsForRelease(t *testing.T) {
	g, _ := New(time.Minute, nil)
	release, _ := g.Acquire(context.Background())
	got := make(chan error, 1)
	go func() {
		r, err := g.Acquire(context.Background())
		if err == nil {
			r()
		}
		got <- err
	}()
	release()
	if err := <-got; err != nil {
		t.Fatalf("второй должен дождаться: %v", err)
	}
}
