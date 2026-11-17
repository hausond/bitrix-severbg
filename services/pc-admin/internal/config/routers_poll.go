package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Переменные окружения расписания опроса роутеров, событий и выгрузок (шаг 10.21). Сам опрос включают и настраивают
// переменные шага 10.18c (PC_ADMIN_ROUTER_POLL_ENABLED, PC_ADMIN_ROUTER_POLL_INTERVAL, PC_ADMIN_ROUTER_POLL_BACKOFF_MAX,
// PC_ADMIN_ROUTER_CONCURRENCY, PC_ADMIN_ROUTER_MIN_INTERVAL) — их имена и значения не менялись. Значения по умолчанию
// безопасны: сеансы те же, что у опроса шага 10.18c (одна проверка связи на роутер за интервал).
const (
	EnvRouterPollCollect          = Prefix + "_ROUTER_POLL_COLLECT"
	EnvRouterPollSectionsInterval = Prefix + "_ROUTER_POLL_SECTIONS_INTERVAL"
	EnvRouterPollConfigInterval   = Prefix + "_ROUTER_POLL_CONFIG_INTERVAL"
	EnvRouterPollTick             = Prefix + "_ROUTER_POLL_TICK"
	EnvRouterBreakerWindow        = Prefix + "_ROUTER_BREAKER_WINDOW"
	EnvRouterBreakerThreshold     = Prefix + "_ROUTER_BREAKER_THRESHOLD"
	EnvRouterNetworkMinSample     = Prefix + "_ROUTER_NETWORK_MIN_SAMPLE"
	EnvRouterClientKeep           = Prefix + "_ROUTER_CLIENT_KEEP"
	EnvRouterGoneAfter            = Prefix + "_ROUTER_GONE_AFTER"
	EnvRouterAlertUnreachable     = Prefix + "_ROUTER_ALERT_UNREACHABLE_AFTER"
	EnvRouterEventsRetentionDays  = Prefix + "_ROUTER_EVENTS_RETENTION_DAYS"
	EnvRouterExportMaxRows        = Prefix + "_ROUTER_EXPORT_MAX_ROWS"
)

// Значения по умолчанию и границы.
const (
	DefaultRouterPollSectionsInterval = 6 * time.Hour
	DefaultRouterPollConfigInterval   = 24 * time.Hour
	DefaultRouterPollTick             = 15 * time.Second
	DefaultRouterBreakerWindow        = 10 * time.Minute
	DefaultRouterBreakerThreshold     = 3
	DefaultRouterNetworkMinSample     = 3
	DefaultRouterEventsRetentionDays  = 90
	DefaultRouterExportMaxRows        = 100000
	maxRouterExportMaxRows            = 1000000
	// minRouterPollIntervalDev — на роли dev интервал опроса может быть короче минимума (проверки на поддельных
	// роутерах); на эталоне и боевом сервере минимум — MinRouterPollInterval.
	minRouterPollIntervalDev = time.Second
)

// RouterPoll — настройки расписания опроса роутеров и журнала событий. Enabled, Interval, MaxBackoff и Concurrency —
// копии настроек опроса из Routers (PC_ADMIN_ROUTER_POLL_ENABLED, _INTERVAL, _BACKOFF_MAX и PC_ADMIN_ROUTER_CONCURRENCY).
type RouterPoll struct {
	// Enabled — стартовое состояние планировщика. Рантайм-переключатель (enable/disable в API) его не меняет и не
	// переживает перезапуск.
	Enabled bool
	// Collect — опрос по расписанию собирает устройства (лёгкий профиль) и, по своим интервалам, разделы и конфигурацию.
	// false (по умолчанию) — как опрос шага 10.18c: только проверка связи; события устройств тогда не создаются.
	Collect bool
	// Interval — интервал лёгкого профиля (проверка; с Collect — ещё клиенты и соседи); SectionsInterval — тяжёлого (+ разделы
	// данных); ConfigInterval — снимка конфигурации. Тяжёлый профиль и конфигурация работают только с Collect.
	Interval         time.Duration
	SectionsInterval time.Duration
	ConfigInterval   time.Duration
	// MaxBackoff — пауза перед следующей попыткой у роутера, чья прошлая попытка не удалась (как на эталоне: сразу
	// потолок, без наращивания).
	MaxBackoff time.Duration
	// Concurrency — сколько роутеров опрашивается одновременно: общий предел PC_ADMIN_ROUTER_CONCURRENCY.
	Concurrency int
	// Tick — как часто планировщик просматривает расписание.
	Tick time.Duration
	// BreakerWindow и BreakerThreshold — общий предохранитель: не меньше BreakerThreshold разных роутеров с отказом
	// входа за BreakerWindow останавливают все автоматические подключения.
	BreakerWindow    time.Duration
	BreakerThreshold int
	// NetworkMinSample — сколько роутеров должно быть опрошено за цикл, чтобы оценивать сетевую проблему на нашей стороне.
	NetworkMinSample int
	// ClientKeep — сколько хранить пропавшее устройство после последнего присутствия.
	ClientKeep time.Duration
	// GoneAfter — через сколько отсутствия создаётся событие device_gone.
	GoneAfter time.Duration
	// AlertUnreachableAfter — через сколько недоступности создаётся событие router_unreachable.
	AlertUnreachableAfter time.Duration
	// EventsRetention — сколько хранить события.
	EventsRetention time.Duration
	// ExportMaxRows — предел строк одной выгрузки CSV.
	ExportMaxRows int
}

// LoadRouterPoll читает настройки расписания; routers — уже прочитанные настройки опроса шага 10.18c. Ошибка называет
// параметр, но не значение.
func LoadRouterPoll(getenv func(string) string, routers Routers) (RouterPoll, error) {
	p := RouterPoll{Enabled: routers.PollEnabled, Interval: routers.PollInterval, MaxBackoff: routers.PollBackoffMax,
		Concurrency: routers.Concurrency}
	if v := strings.TrimSpace(getenv(EnvRouterPollCollect)); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return RouterPoll{}, fmt.Errorf("%s: ожидается true или false", EnvRouterPollCollect)
		}
		p.Collect = b
	}
	var err error
	for _, d := range []struct {
		dst  *time.Duration
		name string
		def  time.Duration
	}{
		{&p.SectionsInterval, EnvRouterPollSectionsInterval, DefaultRouterPollSectionsInterval},
		{&p.ConfigInterval, EnvRouterPollConfigInterval, DefaultRouterPollConfigInterval},
		{&p.Tick, EnvRouterPollTick, DefaultRouterPollTick},
		{&p.BreakerWindow, EnvRouterBreakerWindow, DefaultRouterBreakerWindow},
		{&p.ClientKeep, EnvRouterClientKeep, domain.DefaultClientKeep},
		{&p.GoneAfter, EnvRouterGoneAfter, domain.DefaultGoneAfter},
		{&p.AlertUnreachableAfter, EnvRouterAlertUnreachable, domain.DefaultUnreachableAfter},
	} {
		if *d.dst, err = durationEnv(getenv, d.name, d.def); err != nil {
			return RouterPoll{}, err
		}
	}
	for _, n := range []struct {
		dst  *int
		name string
		def  int
	}{
		{&p.BreakerThreshold, EnvRouterBreakerThreshold, DefaultRouterBreakerThreshold},
		{&p.NetworkMinSample, EnvRouterNetworkMinSample, DefaultRouterNetworkMinSample},
		{&p.ExportMaxRows, EnvRouterExportMaxRows, DefaultRouterExportMaxRows},
	} {
		if *n.dst, err = intEnv(getenv, n.name, n.def); err != nil {
			return RouterPoll{}, err
		}
	}
	days, err := intEnv(getenv, EnvRouterEventsRetentionDays, DefaultRouterEventsRetentionDays)
	if err != nil {
		return RouterPoll{}, err
	}
	if days < 1 || days > 3650 {
		return RouterPoll{}, fmt.Errorf("%s: ожидается число от 1 до 3650", EnvRouterEventsRetentionDays)
	}
	p.EventsRetention = time.Duration(days) * 24 * time.Hour
	return p, nil
}

// Validate проверяет границы. На роли dev интервал опроса может быть короче минимума — для проверок на поддельных
// роутерах; на эталоне и боевом сервере (isLiveRole) минимум — MinRouterPollInterval: слишком частые входы забивают
// журнал роутера и повышают риск блокировки адреса.
func (p RouterPoll) Validate(routerMinInterval time.Duration, isLiveRole bool) error {
	min := minRouterPollIntervalDev
	if isLiveRole {
		min = MinRouterPollInterval
	}
	switch {
	case p.Interval < min:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollInterval, min)
	case p.Interval < routerMinInterval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollInterval, EnvRouterMinInterval)
	case p.SectionsInterval < p.Interval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollSectionsInterval, EnvRouterPollInterval)
	case p.ConfigInterval < p.Interval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollConfigInterval, EnvRouterPollInterval)
	case p.Tick < 100*time.Millisecond || p.Tick > time.Hour:
		return fmt.Errorf("%s: от 100ms до 1h", EnvRouterPollTick)
	case p.BreakerWindow < time.Second || p.BreakerWindow > 24*time.Hour:
		return fmt.Errorf("%s: от 1s до 24h", EnvRouterBreakerWindow)
	case p.BreakerThreshold < 2 || p.BreakerThreshold > 50:
		return fmt.Errorf("%s: ожидается число от 2 до 50", EnvRouterBreakerThreshold)
	case p.NetworkMinSample < 2 || p.NetworkMinSample > 50:
		return fmt.Errorf("%s: ожидается число от 2 до 50", EnvRouterNetworkMinSample)
	case p.ClientKeep < 24*time.Hour:
		return fmt.Errorf("%s: не меньше 24h", EnvRouterClientKeep)
	case p.GoneAfter < time.Minute:
		return fmt.Errorf("%s: не меньше 1m", EnvRouterGoneAfter)
	case p.AlertUnreachableAfter < time.Minute:
		return fmt.Errorf("%s: не меньше 1m", EnvRouterAlertUnreachable)
	case p.ExportMaxRows < 1 || p.ExportMaxRows > maxRouterExportMaxRows:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvRouterExportMaxRows, maxRouterExportMaxRows)
	}
	return nil
}
