// Package watch проверяет доступность панелей домофонов по TCP и превращает
// наблюдения в переходы состояния через движок оповещений.
package watch

import (
	"context"
	"net"
	"sync"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/panelsrc"
)

// Checker — проверка одной панели. Отдельный тип, чтобы подменять в тестах.
type Checker func(ctx context.Context, p domain.Panel, timeout time.Duration) domain.Observation

// TCPChecker проверяет панель TCP-подключением к порту 80 (как «пинг»).
// В контейнере ICMP недоступен, а TCP :80 у панели Beward всегда открыт.
func TCPChecker(ctx context.Context, p domain.Panel, timeout time.Duration) domain.Observation {
	obs := domain.Observation{Panel: p, At: time.Now().UTC()}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(p.Host, "80"))
	if err != nil {
		obs.Err = "нет связи"
		return obs
	}
	_ = conn.Close()
	obs.Online = true
	return obs
}

// CheckAll проверяет все панели параллельно и возвращает наблюдения в порядке
// входного списка (чтобы результат был детерминированным).
func CheckAll(ctx context.Context, src panelsrc.Source, check Checker, timeout time.Duration, concurrency int) ([]domain.Observation, error) {
	panels, err := src.List(ctx)
	if err != nil {
		return nil, err
	}
	if concurrency <= 0 {
		concurrency = 8
	}
	obs := make([]domain.Observation, len(panels))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, p := range panels {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p domain.Panel) {
			defer wg.Done()
			defer func() { <-sem }()
			obs[i] = check(ctx, p, timeout)
		}(i, p)
	}
	wg.Wait()
	return obs, nil
}
