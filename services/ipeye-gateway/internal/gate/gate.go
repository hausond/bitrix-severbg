package gate

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrQueueTimeout — очередь к веб-ЛК не дошла за время ожидания.
var ErrQueueTimeout = errors.New("очередь к веб-ЛК IPEYE: не дождались своей очереди")

// WaitError — отказ очереди: операция в веб-ЛК не начиналась.
type WaitError struct {
	// RetryAfter — когда имеет смысл повторить.
	RetryAfter time.Duration
}

func (e *WaitError) Error() string {
	return fmt.Sprintf("%s (повторить через %s)", ErrQueueTimeout, e.RetryAfter.Round(time.Second))
}

// Unwrap позволяет проверять отказ через errors.Is(err, ErrQueueTimeout).
func (e *WaitError) Unwrap() error { return ErrQueueTimeout }

// Observer получает время ожидания и признак отказа (для метрик).
type Observer func(wait time.Duration, rejected bool)

// Gate — очередь из одного места. Создаётся New; безопасна для горутин.
type Gate struct {
	slot    chan struct{}
	maxWait time.Duration
	obs     Observer
}

// New создаёт очередь; maxWait — больше 0.
func New(maxWait time.Duration, obs Observer) (*Gate, error) {
	if maxWait <= 0 {
		return nil, errors.New("время ожидания очереди к веб-ЛК должно быть больше 0")
	}
	if obs == nil {
		obs = func(time.Duration, bool) {}
	}
	return &Gate{slot: make(chan struct{}, 1), maxWait: maxWait, obs: obs}, nil
}

// Acquire ждёт своей очереди и возвращает release — его нужно вызвать после
// операции. Не дождались за MaxWait — *WaitError; отмена ctx — ошибка ctx.
func (g *Gate) Acquire(ctx context.Context) (func(), error) {
	start := time.Now()
	t := time.NewTimer(g.maxWait)
	defer t.Stop()
	select {
	case g.slot <- struct{}{}:
		g.obs(time.Since(start), false)
		return func() { <-g.slot }, nil
	case <-t.C:
		g.obs(time.Since(start), true)
		return nil, &WaitError{RetryAfter: g.maxWait}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
