// Package watch проверяет доступность устройств и превращает наблюдения в
// переходы состояния через движок оповещений.
//
// Проверка зависит от вида устройства: домофоны и локальные камеры проверяются
// TCP-подключением к :80 (как «пинг»), облачные камеры — статусом online из
// облака IPEYE (в сети их может не быть; снимок облака читается один раз за цикл).
package watch

import (
	"context"
	"net"
	"sync"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
)

// Checker — проверка одного устройства. Отдельный тип, чтобы подменять в тестах.
type Checker func(ctx context.Context, d domain.Device, timeout time.Duration) domain.Observation

// TCPChecker проверяет устройство TCP-подключением к порту 80 (как «пинг»).
// В контейнере ICMP недоступен, а TCP :80 у панели Beward и у камер открыт.
func TCPChecker(ctx context.Context, d domain.Device, timeout time.Duration) domain.Observation {
	obs := domain.Observation{Device: d, At: time.Now().UTC(), Known: true}
	if d.Host == "" {
		// Нет адреса — проверить нечего: состояние не трогаем.
		obs.Known = false
		return obs
	}
	dial := net.Dialer{Timeout: timeout}
	conn, err := dial.DialContext(ctx, "tcp", net.JoinHostPort(d.Host, "80"))
	if err != nil {
		obs.Err = "нет связи"
		return obs
	}
	_ = conn.Close()
	obs.Online = true
	return obs
}

// CheckAll проверяет устройства параллельно и возвращает наблюдения в порядке
// входного списка (чтобы результат был детерминированным). Устройства с внешним
// состоянием (облачные камеры IPEYE, камеры за шлюзом Redline) не пингуются: их
// состояние берётся из external (карта «id устройства → состояние»).
func CheckAll(ctx context.Context, devices []domain.Device, checker Checker,
	external map[string]domain.CloudState, timeout time.Duration, concurrency int) []domain.Observation {
	if concurrency <= 0 {
		concurrency = 8
	}
	obs := make([]domain.Observation, len(devices))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, d := range devices {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, d domain.Device) {
			defer wg.Done()
			defer func() { <-sem }()
			obs[i] = checkOne(ctx, d, checker, external, timeout)
		}(i, d)
	}
	wg.Wait()
	return obs
}

// usesExternalState — состояние устройства берётся из внешнего источника, а не
// TCP-подключением (облачная камера, камера за шлюзом).
func usesExternalState(k domain.Kind) bool {
	return k == domain.KindCloudCamera || k == domain.KindGatewayCamera
}

// checkOne выбирает проверку по виду устройства.
func checkOne(ctx context.Context, d domain.Device, checker Checker,
	external map[string]domain.CloudState, timeout time.Duration) domain.Observation {
	if usesExternalState(d.Kind) {
		st, ok := external[d.ID]
		if !ok {
			return domain.Observation{Device: d, At: time.Now().UTC(), Known: false}
		}
		return domain.Observation{Device: d, At: time.Now().UTC(), Online: st.Online, Err: st.Err, Known: st.Known}
	}
	if checker == nil {
		checker = TCPChecker
	}
	return checker(ctx, d, timeout)
}
