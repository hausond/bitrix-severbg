package limiter

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/time/rate"
)

// ErrQueueTimeout — слот в очереди не освободится за отведённое время ожидания.
var ErrQueueTimeout = errors.New("очередь к порталу: слот не освободится за время ожидания")

// WaitError — отказ очереди: запрос к порталу не отправлялся.
type WaitError struct {
	// RetryAfter — через сколько освободится слот для нового запроса.
	RetryAfter time.Duration
}

func (e *WaitError) Error() string {
	return fmt.Sprintf("%s (повторить через %s)", ErrQueueTimeout, e.RetryAfter.Round(time.Second))
}

// Unwrap позволяет проверять отказ через errors.Is(err, ErrQueueTimeout).
func (e *WaitError) Unwrap() error { return ErrQueueTimeout }

// Observer получает время ожидания каждого запроса и признак отказа очереди.
type Observer func(wait time.Duration, rejected bool)

// Options — настройки очереди.
type Options struct {
	RPS     float64       // запросов в секунду; больше 0
	Burst   int           // размер «всплеска»; 0 — 1
	MaxWait time.Duration // сколько запрос может ждать слота; больше 0
	// Observer — для метрик; nil — не нужен.
	Observer Observer
	// Now — часы (для тестов); nil — time.Now.
	Now func() time.Time
}

// Queue — общий лимит. Слоты выдаются по порядку обращения (резервирование
// токенов rate.Limiter), поэтому очередь честная. Безопасна для горутин.
type Queue struct {
	lim     *rate.Limiter
	maxWait time.Duration
	obs     Observer
	now     func() time.Time
}

// New создаёт очередь; неверные параметры — ошибка.
func New(o Options) (*Queue, error) {
	if o.RPS <= 0 {
		return nil, errors.New("лимит запросов к порталу должен быть больше 0")
	}
	if o.MaxWait <= 0 {
		return nil, errors.New("время ожидания очереди должно быть больше 0")
	}
	if o.Burst <= 0 {
		o.Burst = 1
	}
	if o.Observer == nil {
		o.Observer = func(time.Duration, bool) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Queue{lim: rate.NewLimiter(rate.Limit(o.RPS), o.Burst), maxWait: o.MaxWait, obs: o.Observer, now: o.Now}, nil
}

// Wait ждёт своего слота. Если слот освободится позже, чем через MaxWait (или
// позже срока ctx), запрос в очередь не встаёт: *WaitError. Отмена ctx во время
// ожидания возвращает слот в очередь и ошибку ctx.
func (q *Queue) Wait(ctx context.Context) error {
	now := q.now()
	r := q.lim.ReserveN(now, 1)
	if !r.OK() {
		q.obs(0, true)
		return &WaitError{RetryAfter: q.maxWait}
	}
	delay := r.DelayFrom(now)
	limit := q.maxWait
	if dl, ok := ctx.Deadline(); ok && dl.Sub(now) < limit {
		limit = dl.Sub(now)
	}
	if delay > limit {
		r.CancelAt(now)
		q.obs(0, true)
		return &WaitError{RetryAfter: delay}
	}
	if delay <= 0 {
		q.obs(0, false)
		return nil
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-t.C:
		q.obs(delay, false)
		return nil
	case <-ctx.Done():
		r.Cancel()
		return ctx.Err()
	}
}
