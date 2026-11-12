package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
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
	MinRouterActiveWindow       = time.Minute
	MaxRouterActiveWindow       = 24 * time.Hour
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
	r.StoreHostnames = true
	if v := strings.TrimSpace(getenv(EnvRouterStoreHostnames)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return Routers{}, fmt.Errorf("%s: ожидается true или false", EnvRouterStoreHostnames)
		}
		r.StoreHostnames = b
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
	case r.MaxClients < MinRouterMaxClients || r.MaxClients > MaxRouterMaxClients:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvRouterMaxClients, MinRouterMaxClients, MaxRouterMaxClients)
	case r.ActiveWindow < MinRouterActiveWindow || r.ActiveWindow > MaxRouterActiveWindow:
		return fmt.Errorf("%s: от %s до %s", EnvRouterActiveWindow, MinRouterActiveWindow, MaxRouterActiveWindow)
	}
	return nil
}
