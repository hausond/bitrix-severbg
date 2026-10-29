package snapshot

import (
	"context"
	"errors"
	"sync"
	"time"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

// Loader читает снимок из IPEYE (реализация — ipeye.Client.Snapshot).
type Loader func(ctx context.Context) (*ipeye.Snapshot, error)

// Cache — кэш снимка. Создаётся New; безопасен для горутин.
type Cache struct {
	load Loader
	ttl  time.Duration
	now  func() time.Time

	mu       sync.Mutex // одно чтение за раз: остальные ждут его результат
	snap     *ipeye.Snapshot
	loadedAt time.Time
}

// New создаёт кэш. ttl = 0 — без кэша (каждый запрос читает IPEYE); now — часы
// (nil — time.Now).
func New(load Loader, ttl time.Duration, now func() time.Time) (*Cache, error) {
	if load == nil {
		return nil, errors.New("снимок: не задано чтение IPEYE")
	}
	if ttl < 0 {
		return nil, errors.New("снимок: срок кэша не может быть отрицательным")
	}
	if now == nil {
		now = time.Now
	}
	return &Cache{load: load, ttl: ttl, now: now}, nil
}

// Get возвращает снимок: из кэша, если он моложе TTL и refresh = false, иначе
// читает IPEYE. hit — снимок из кэша. Неудачное чтение кэш не меняет.
func (c *Cache) Get(ctx context.Context, refresh bool) (snap *ipeye.Snapshot, hit bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !refresh && c.snap != nil && c.now().Sub(c.loadedAt) < c.ttl {
		return c.snap, true, nil
	}
	s, err := c.load(ctx)
	if err != nil {
		return nil, false, err
	}
	c.snap, c.loadedAt = s, c.now()
	return s, false, nil
}

// Invalidate сбрасывает кэш (после изменения IPEYE).
func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.snap = nil
	c.mu.Unlock()
}
