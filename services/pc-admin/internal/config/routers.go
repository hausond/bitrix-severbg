package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Переменные окружения проверки роутеров MikroTik (шаг 10.18a).
const (
	EnvRouterDefaultUser  = Prefix + "_ROUTER_DEFAULT_USER"
	EnvRouterMinInterval  = Prefix + "_ROUTER_MIN_INTERVAL"
	EnvRouterConcurrency  = Prefix + "_ROUTER_CONCURRENCY"
	EnvRouterDialTimeout  = Prefix + "_ROUTER_DIAL_TIMEOUT"
	EnvRouterCmdTimeout   = Prefix + "_ROUTER_CMD_TIMEOUT"
	EnvRouterSessionLimit = Prefix + "_ROUTER_SESSION_TIMEOUT"

	// Сбор устройств (шаг 10.18b).
	EnvRouterCollectTimeout = Prefix + "_ROUTER_COLLECT_TIMEOUT"
	EnvRouterStoreHostnames = Prefix + "_ROUTER_STORE_HOSTNAMES"
	EnvRouterMaxClients     = Prefix + "_ROUTER_MAX_CLIENTS"
	EnvRouterActiveWindow   = Prefix + "_ROUTER_ACTIVE_WINDOW"

	// Данные роутера «как в Winbox» (шаг 10.19a).
	EnvRouterRefreshTimeout = Prefix + "_ROUTER_REFRESH_TIMEOUT"
	EnvRouterObjectComments = Prefix + "_ROUTER_COLLECT_OBJECT_COMMENTS"
	EnvRouterLeaseComments  = Prefix + "_ROUTER_COLLECT_LEASE_COMMENTS"
	EnvRouterConfigKeep     = Prefix + "_ROUTER_CONFIG_KEEP"
	EnvRouterConfigMaxBytes = Prefix + "_ROUTER_CONFIG_MAX_BYTES"

	// Запись на роутеры и доступ по ключу (шаг 10.19b/c).
	EnvRouterWriteMode     = Prefix + "_ROUTER_WRITE_MODE"
	EnvRouterKeyDir        = Prefix + "_ROUTER_KEY_DIR"
	EnvRouterEraseAfterKey = Prefix + "_ROUTER_ERASE_PASSWORD_AFTER_KEY"
	EnvRouterRevertTimeout = Prefix + "_ROUTER_REVERT_TIMEOUT"
	EnvRouterSourceAddrs   = Prefix + "_ROUTER_SOURCE_ADDRS"

	// Автоопрос по расписанию (шаг 10.18c).
	EnvRouterPollEnabled    = Prefix + "_ROUTER_POLL_ENABLED"
	EnvRouterPollInterval   = Prefix + "_ROUTER_POLL_INTERVAL"
	EnvRouterPollBackoffMax = Prefix + "_ROUTER_POLL_BACKOFF_MAX"
)

// Значения по умолчанию и границы проверки роутеров. Минимальный интервал — защита от блокировки адреса на роутере
// (повторные входы в короткий срок), поэтому его нельзя сделать совсем маленьким.
const (
	DefaultRouterUser           = "admin"
	DefaultRouterMinInterval    = time.Minute
	MinRouterMinInterval        = 10 * time.Second
	DefaultRouterConcurrency    = 3
	MaxRouterConcurrency        = 10
	DefaultRouterDialTimeout    = 10 * time.Second
	DefaultRouterCmdTimeout     = 15 * time.Second
	DefaultRouterSessionTimeout = 30 * time.Second
	maxRouterTimeout            = 5 * time.Minute

	DefaultRouterCollectTimeout = 60 * time.Second
	DefaultRouterMaxClients     = 10000
	MinRouterMaxClients         = 100
	MaxRouterMaxClients         = 100000
	DefaultRouterActiveWindow   = 15 * time.Minute

	DefaultRouterRefreshTimeout = 120 * time.Second
	DefaultRouterConfigKeep     = 20
	MaxRouterConfigKeep         = 200
	DefaultRouterConfigMaxBytes = 2 << 20
	MinRouterConfigMaxBytes     = 64 << 10
	MaxRouterConfigMaxBytes     = 16 << 20
	MinRouterActiveWindow       = time.Minute
	MaxRouterActiveWindow       = 24 * time.Hour

	DefaultRouterRevertTimeout = 5 * time.Minute
	MinRouterRevertTimeout     = time.Minute
	MaxRouterRevertTimeout     = 30 * time.Minute

	// Автоопрос (шаг 10.18c). Минимум интервала — защита от частых входов на роутеры.
	DefaultRouterPollInterval   = 30 * time.Minute
	MinRouterPollInterval       = time.Minute
	DefaultRouterPollBackoffMax = 2 * time.Hour
	MaxRouterPollBackoffMax     = 12 * time.Hour
)

// Routers — настройки проверки роутеров.
type Routers struct {
	// DefaultUser — логин, если у роутера он не задан.
	DefaultUser string
	// MinInterval — минимальный интервал между попытками подключения к одному роутеру.
	MinInterval time.Duration
	// Concurrency — сколько роутеров проверяется одновременно.
	Concurrency    int
	DialTimeout    time.Duration
	CmdTimeout     time.Duration
	SessionTimeout time.Duration
	// CollectTimeout — весь сеанс сбора устройств с одного роутера.
	CollectTimeout time.Duration
	// StoreHostnames — хранить имена хостов из DHCP (могут содержать ФИО). false — не сохраняются и не отдаются.
	StoreHostnames bool
	// MaxClients — предел устройств на роутер; лишние отбрасываются (признак truncated).
	MaxClients int
	// ActiveWindow — как недавно DHCP-клиент должен быть виден, чтобы считаться активным по одной лишь аренде.
	ActiveWindow time.Duration
	// RefreshTimeout — весь сеанс обновления данных роутера с разделами (шаг 10.19a).
	RefreshTimeout time.Duration
	// ObjectComments — запрашивать comment у интерфейсов, правил firewall/NAT, очередей, адресов и маршрутов. По
	// умолчанию нет: в комментариях бывают названия объектов и имена людей. У аренд DHCP, ARP, Wi-Fi и пользователей
	// comment не запрашивается никогда.
	ObjectComments bool
	// LeaseComments — читать comment аренд DHCP и подставлять его в имя устройства (по умолчанию да; работает, только
	// пока включён StoreHostnames: название может содержать ФИО). Комментарии ARP, Wi-Fi и пользователей не читаются никогда.
	LeaseComments bool
	// ConfigKeep — сколько последних версий конфигурации хранить на роутер; ConfigMaxBytes — предел размера текста.
	ConfigKeep     int
	ConfigMaxBytes int

	// Guard — защита записи на роутеры (PC_ADMIN_ROUTER_WRITE_MODE: off по умолчанию; all — только на эталоне и боевом
	// сервере, проверяется вместе с ролью машины) и флаг read_only у каждого роутера.
	Guard domain.Guard
	// KeyDir — каталог закрытых ключей сервиса для роутеров (по одному на роутер, файл шифрован); пусто — доступ по
	// ключу установить нельзя.
	KeyDir string
	// EraseAfterKey — стереть сохранённый пароль администратора после проверенного входа по ключу (по умолчанию да).
	EraseAfterKey bool
	// RevertTimeout — через сколько роутер сам вернёт прежний адрес SSH, если ограничение не подтверждено.
	RevertTimeout time.Duration
	// SourceAddrs — адреса сервиса, с которых разрешён SSH после ограничения (IP или сети); пусто — ограничивать нельзя.
	SourceAddrs []string

	// Автоопрос по расписанию (шаг 10.18c): выключатель (по умолчанию выключен), интервал для успешных проверок и
	// пауза для роутеров, чья прошлая попытка не удалась.
	PollEnabled    bool
	PollInterval   time.Duration
	PollBackoffMax time.Duration
}

// LoadRouters читает настройки проверки роутеров. Ошибка называет параметр, но не значение.
func LoadRouters(getenv func(string) string) (Routers, error) {
	r := Routers{DefaultUser: orDefault(getenv(EnvRouterDefaultUser), DefaultRouterUser)}
	var err error
	for _, d := range []struct {
		dst  *time.Duration
		name string
		def  time.Duration
	}{
		{&r.MinInterval, EnvRouterMinInterval, DefaultRouterMinInterval},
		{&r.DialTimeout, EnvRouterDialTimeout, DefaultRouterDialTimeout},
		{&r.CmdTimeout, EnvRouterCmdTimeout, DefaultRouterCmdTimeout},
		{&r.SessionTimeout, EnvRouterSessionLimit, DefaultRouterSessionTimeout},
		{&r.CollectTimeout, EnvRouterCollectTimeout, DefaultRouterCollectTimeout},
		{&r.ActiveWindow, EnvRouterActiveWindow, DefaultRouterActiveWindow},
		{&r.RefreshTimeout, EnvRouterRefreshTimeout, DefaultRouterRefreshTimeout},
		{&r.PollInterval, EnvRouterPollInterval, DefaultRouterPollInterval},
		{&r.PollBackoffMax, EnvRouterPollBackoffMax, DefaultRouterPollBackoffMax},
	} {
		if *d.dst, err = durationEnv(getenv, d.name, d.def); err != nil {
			return Routers{}, err
		}
	}
	if r.Concurrency, err = intEnv(getenv, EnvRouterConcurrency, DefaultRouterConcurrency); err != nil {
		return Routers{}, err
	}
	if r.MaxClients, err = intEnv(getenv, EnvRouterMaxClients, DefaultRouterMaxClients); err != nil {
		return Routers{}, err
	}
	if r.ConfigKeep, err = intEnv(getenv, EnvRouterConfigKeep, DefaultRouterConfigKeep); err != nil {
		return Routers{}, err
	}
	if r.ConfigMaxBytes, err = intEnv(getenv, EnvRouterConfigMaxBytes, DefaultRouterConfigMaxBytes); err != nil {
		return Routers{}, err
	}
	if v := strings.TrimSpace(getenv(EnvRouterObjectComments)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterObjectComments)
		}
		r.ObjectComments = b
	}
	r.LeaseComments = true
	if v := strings.TrimSpace(getenv(EnvRouterLeaseComments)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterLeaseComments)
		}
		r.LeaseComments = b
	}
	mode, err := domain.ParseWriteMode(getenv(EnvRouterWriteMode))
	if err != nil {
		return Routers{}, fmt.Errorf("%s: %w", EnvRouterWriteMode, err)
	}
	if r.Guard, err = domain.NewGuard(mode); err != nil {
		return Routers{}, fmt.Errorf("%s: %w", EnvRouterWriteMode, err)
	}
	r.KeyDir = strings.TrimSpace(getenv(EnvRouterKeyDir))
	if r.RevertTimeout, err = durationEnv(getenv, EnvRouterRevertTimeout, DefaultRouterRevertTimeout); err != nil {
		return Routers{}, err
	}
	r.EraseAfterKey = true
	if v := strings.TrimSpace(getenv(EnvRouterEraseAfterKey)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterEraseAfterKey)
		}
		r.EraseAfterKey = b
	}
	if r.SourceAddrs, err = domain.ParseSourceAddrs(getenv(EnvRouterSourceAddrs)); err != nil {
		return Routers{}, fmt.Errorf("%s: %w", EnvRouterSourceAddrs, err)
	}
	r.StoreHostnames = true
	if v := strings.TrimSpace(getenv(EnvRouterStoreHostnames)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterStoreHostnames)
		}
		r.StoreHostnames = b
	}
	if v := strings.TrimSpace(getenv(EnvRouterPollEnabled)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterPollEnabled)
		}
		r.PollEnabled = b
	}
	return r, nil
}

// Validate проверяет границы.
func (r Routers) Validate() error {
	switch {
	case !sshUserRe.MatchString(r.DefaultUser):
		return fmt.Errorf("%s: ожидаются латинские буквы, цифры, «_», «.», «-», до 64 символов", EnvRouterDefaultUser)
	case r.MinInterval < MinRouterMinInterval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterMinInterval, MinRouterMinInterval)
	case r.PollInterval < MinRouterPollInterval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollInterval, MinRouterPollInterval)
	case r.PollBackoffMax < r.PollInterval:
		return fmt.Errorf("%s: не меньше %s", EnvRouterPollBackoffMax, EnvRouterPollInterval)
	case r.PollBackoffMax > MaxRouterPollBackoffMax:
		return fmt.Errorf("%s: не больше %s", EnvRouterPollBackoffMax, MaxRouterPollBackoffMax)
	case r.Concurrency < 1 || r.Concurrency > MaxRouterConcurrency:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvRouterConcurrency, MaxRouterConcurrency)
	case r.DialTimeout < time.Second || r.DialTimeout > maxRouterTimeout:
		return fmt.Errorf("%s: от 1s до %s", EnvRouterDialTimeout, maxRouterTimeout)
	case r.CmdTimeout < time.Second || r.CmdTimeout > maxRouterTimeout:
		return fmt.Errorf("%s: от 1s до %s", EnvRouterCmdTimeout, maxRouterTimeout)
	case r.SessionTimeout < r.DialTimeout || r.SessionTimeout > maxRouterTimeout:
		return fmt.Errorf("%s: не меньше %s и не больше %s", EnvRouterSessionLimit, EnvRouterDialTimeout, maxRouterTimeout)
	case r.CollectTimeout < r.DialTimeout || r.CollectTimeout > maxRouterTimeout:
		return fmt.Errorf("%s: не меньше %s и не больше %s", EnvRouterCollectTimeout, EnvRouterDialTimeout, maxRouterTimeout)
	case r.RefreshTimeout < r.DialTimeout || r.RefreshTimeout > maxRouterTimeout:
		return fmt.Errorf("%s: не меньше %s и не больше %s", EnvRouterRefreshTimeout, EnvRouterDialTimeout, maxRouterTimeout)
	case r.ConfigKeep < 1 || r.ConfigKeep > MaxRouterConfigKeep:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvRouterConfigKeep, MaxRouterConfigKeep)
	case r.ConfigMaxBytes < MinRouterConfigMaxBytes || r.ConfigMaxBytes > MaxRouterConfigMaxBytes:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvRouterConfigMaxBytes, MinRouterConfigMaxBytes, MaxRouterConfigMaxBytes)
	case r.MaxClients < MinRouterMaxClients || r.MaxClients > MaxRouterMaxClients:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvRouterMaxClients, MinRouterMaxClients, MaxRouterMaxClients)
	case r.ActiveWindow < MinRouterActiveWindow || r.ActiveWindow > MaxRouterActiveWindow:
		return fmt.Errorf("%s: от %s до %s", EnvRouterActiveWindow, MinRouterActiveWindow, MaxRouterActiveWindow)
	case r.RevertTimeout < MinRouterRevertTimeout || r.RevertTimeout > MaxRouterRevertTimeout:
		return fmt.Errorf("%s: от %s до %s", EnvRouterRevertTimeout, MinRouterRevertTimeout, MaxRouterRevertTimeout)
	}
	return nil
}
