// Package notify оборачивает отправку в MAX ограничением частоты и повторными
// попытками. Нужен по двум причинам:
//
//   - Bot API MAX разрешает не больше двух сообщений в секунду в один чат —
//     резкий всплеск событий (пачка панелей упала в одном цикле) без троттлинга
//     получил бы 429 и часть оповещений потерялась бы;
//   - кратковременные сетевые сбои (таймаут, 5xx, 429) проходят сами, и
//     разумно повторить отправку пару раз с нарастающей паузой, а не терять
//     событие.
//
// Пакет не знает про домен и журнал: это чистая обёртка над maxclient.Sender с
// тем же интерфейсом Send(ctx, chatID, text).
package notify

import (
	"context"
	"sync"
	"time"

	"bitrix-auto/services/max-gateway/internal/maxclient"
)

// Значения по умолчанию.
const (
	// DefaultMinInterval — минимальная пауза между отправками в один чат
	// (MAX: не больше 2 сообщений/сек).
	DefaultMinInterval = 500 * time.Millisecond
	// DefaultRetries — сколько раз повторить повторяемую ошибку.
	DefaultRetries = 2
)

// Options — настройки обёртки. Нулевые поля берут значения по умолчанию.
type Options struct {
	// MinInterval — минимальная пауза между отправками в один чат.
	MinInterval time.Duration
	// Retries — сколько раз повторить отправку при повторяемой ошибке
	// (не считая первой попытки).
	Retries int
	// Backoff — пауза перед попыткой номер attempt (нумерация с 1). nil —
	// DefaultBackoff.
	Backoff func(attempt int) time.Duration
}

// Sender — отправитель MAX с троттлингом по чату и ретраями. Безопасен для
// горутин.
type Sender struct {
	inner       maxclient.Sender
	minInterval time.Duration
	retries     int
	backoff     func(attempt int) time.Duration

	mu   sync.Mutex
	last map[int64]time.Time
}

var _ maxclient.Sender = (*Sender)(nil)

// New оборачивает inner троттлингом и ретраями. Нулевые поля Options берут
// значения по умолчанию (500ms, 2 повтора, паузы 1s и 2s).
func New(inner maxclient.Sender, opts Options) *Sender {
	if opts.MinInterval <= 0 {
		opts.MinInterval = DefaultMinInterval
	}
	// Нулевое значение — «не задано»: берём значение по умолчанию. Отрицательное
	// трактуем как «без повторов».
	if opts.Retries == 0 {
		opts.Retries = DefaultRetries
	}
	if opts.Retries < 0 {
		opts.Retries = 0
	}
	if opts.Backoff == nil {
		opts.Backoff = DefaultBackoff
	}
	return &Sender{
		inner:       inner,
		minInterval: opts.MinInterval,
		retries:     opts.Retries,
		backoff:     opts.Backoff,
		last:        make(map[int64]time.Time),
	}
}

// DefaultBackoff — пауза перед попыткой attempt (с 1): 1s, 2s, 3s…
func DefaultBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	return time.Duration(attempt) * time.Second
}

// Send отправляет текст в чат с соблюдением паузы между отправками в этот чат и
// повтором повторяемых ошибок. Неповторяемую ошибку возвращает сразу.
func (s *Sender) Send(ctx context.Context, chatID int64, text string) (string, error) {
	for attempt := 0; ; attempt++ {
		if err := s.throttle(ctx, chatID); err != nil {
			return "", err
		}
		id, err := s.inner.Send(ctx, chatID, text)
		if err == nil {
			return id, nil
		}
		if attempt >= s.retries || !maxclient.IsRetryable(err) {
			return "", err
		}
		if err := sleep(ctx, s.backoff(attempt+1)); err != nil {
			return "", err
		}
	}
}

// throttle выжидает паузу после последней отправки в этот чат. Слот резервируется
// под мьютексом: параллельные Send в тот же чат встают в очередь, а не шлют
// пачкой.
func (s *Sender) throttle(ctx context.Context, chatID int64) error {
	if s.minInterval <= 0 {
		return nil
	}
	now := time.Now()
	s.mu.Lock()
	wait := time.Duration(0)
	if last, ok := s.last[chatID]; ok {
		if elapsed := now.Sub(last); elapsed < s.minInterval {
			wait = s.minInterval - elapsed
		}
	}
	// Планируемое время отправки: сразу или после паузы. Следующий вызывающий
	// для этого чата будет ждать уже от него.
	s.last[chatID] = now.Add(wait)
	s.mu.Unlock()
	return sleep(ctx, wait)
}

// sleep ждёт d, но прерывается по отмене контекста.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
