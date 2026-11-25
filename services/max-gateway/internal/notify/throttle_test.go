package notify

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/max-gateway/internal/maxclient"
)

// Все данные в тестах выдуманы.

// fakeSender — подмена отправки: первые fails попыток падают (retryable — вид
// ошибки, false — постоянная), дальше успех. Считает попытки.
type fakeSender struct {
	mu        sync.Mutex
	fails     int
	retryable bool
	calls     []int64
}

func (s *fakeSender) Send(_ context.Context, chatID int64, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, chatID)
	if len(s.calls) <= s.fails {
		if s.retryable {
			return "", &maxclient.Error{Op: "send", Retryable: true}
		}
		return "", errors.New("чат не найден")
	}
	return "mid", nil
}

func (s *fakeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func TestSenderRetriesRetryable(t *testing.T) {
	inner := &fakeSender{fails: 2, retryable: true}
	s := New(inner, Options{
		MinInterval: time.Nanosecond, // почти без пауз: тест про ретраи
		Retries:     2,
		Backoff:     func(int) time.Duration { return time.Millisecond },
	})

	id, err := s.Send(context.Background(), 1, "текст")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if id != "mid" {
		t.Errorf("id = %q, ожидалось mid", id)
	}
	// Первая попытка + 2 повтора = 3 вызова.
	if got := inner.count(); got != 3 {
		t.Errorf("вызовов %d, ожидалось 3", got)
	}
}

func TestSenderRetriesExhausted(t *testing.T) {
	inner := &fakeSender{fails: 10, retryable: true}
	s := New(inner, Options{
		MinInterval: time.Nanosecond,
		Retries:     2,
		Backoff:     func(int) time.Duration { return time.Millisecond },
	})

	if _, err := s.Send(context.Background(), 1, "текст"); err == nil {
		t.Fatal("ожидалась ошибка после исчерпания повторов")
	}
	if got := inner.count(); got != 3 {
		t.Errorf("вызовов %d, ожидалось 3 (1 попытка + 2 повтора)", got)
	}
}

func TestSenderNonRetryableImmediate(t *testing.T) {
	// Постоянная ошибка (4xx): повторов быть не должно.
	inner := &fakeSender{fails: 1, retryable: false}
	s := New(inner, Options{
		MinInterval: time.Nanosecond,
		Retries:     5,
		Backoff:     func(int) time.Duration { return time.Millisecond },
	})

	if _, err := s.Send(context.Background(), 1, "текст"); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if got := inner.count(); got != 1 {
		t.Errorf("вызовов %d, ожидалось 1 (без повторов)", got)
	}
}

func TestSenderDefaults(t *testing.T) {
	s := New(&fakeSender{}, Options{})
	if s.minInterval != DefaultMinInterval {
		t.Errorf("minInterval = %v, ожидалось %v", s.minInterval, DefaultMinInterval)
	}
	if s.retries != DefaultRetries {
		t.Errorf("retries = %d, ожидалось %d", s.retries, DefaultRetries)
	}
	if s.backoff(1) != time.Second || s.backoff(2) != 2*time.Second {
		t.Errorf("backoff = %v, %v; ожидалось 1s, 2s", s.backoff(1), s.backoff(2))
	}
}

// Между отправками в один чат выдерживается минимальная пауза; в другой чат
// пауза первого не переносится.
func TestSenderThrottlePerChat(t *testing.T) {
	s := New(&fakeSender{}, Options{
		MinInterval: 40 * time.Millisecond,
		Retries:     0,
		Backoff:     func(int) time.Duration { return 0 },
	})
	ctx := context.Background()

	start := time.Now()
	if _, err := s.Send(ctx, 1, "a"); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	if _, err := s.Send(ctx, 1, "b"); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Errorf("пауза между отправками в один чат %v, ожидалось не меньше 40ms", elapsed)
	}

	start = time.Now()
	if _, err := s.Send(ctx, 2, "c"); err != nil {
		t.Fatalf("Send 3: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Millisecond {
		t.Errorf("отправка в другой чат ждала %v, ожидалось сразу", elapsed)
	}
}

// Отмена контекста прерывает паузу троттлинга.
func TestSenderThrottleRespectsContext(t *testing.T) {
	s := New(&fakeSender{}, Options{
		MinInterval: time.Hour,
		Retries:     0,
		Backoff:     func(int) time.Duration { return 0 },
	})
	ctx := context.Background()
	if _, err := s.Send(ctx, 1, "первое"); err != nil {
		t.Fatalf("Send: %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Send(cctx, 1, "второе"); !errors.Is(err, context.Canceled) {
		t.Errorf("ошибка = %v, ожидалось context.Canceled", err)
	}
}
