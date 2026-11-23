package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Переменные окружения обслуживания роутеров (шаг 10.22): бинарные бэкапы, перезагрузка, обновление RouterOS и прошивки.
// Значения по умолчанию безопасны: плановые бэкапы выключены, ожидания возврата умеренные. Сама запись разрешается
// только PC_ADMIN_ROUTER_WRITE_MODE=all (и флагом read_only=false у роутера) — эти переменные её не включают.
const (
	EnvRouterBackupInterval  = Prefix + "_ROUTER_BACKUP_INTERVAL"
	EnvRouterBackupKeep      = Prefix + "_ROUTER_BACKUP_KEEP"
	EnvRouterBackupMaxBytes  = Prefix + "_ROUTER_BACKUP_MAX_BYTES"
	EnvRouterRebootWait      = Prefix + "_ROUTER_REBOOT_WAIT"
	EnvRouterUpdateWait      = Prefix + "_ROUTER_UPDATE_WAIT"
	EnvRouterRebootCooldown  = Prefix + "_ROUTER_REBOOT_COOLDOWN"
	EnvRouterMaintenanceLock = Prefix + "_ROUTER_MAINTENANCE_LOCK"
	EnvRouterUpdateMinFree   = Prefix + "_ROUTER_UPDATE_MIN_FREE_BYTES"
)

// Значения по умолчанию и границы.
const (
	DefaultRouterBackupKeep     = domain.DefaultBackupKeep
	MaxRouterBackupKeep         = 20
	DefaultRouterBackupMaxBytes = domain.DefaultBackupMaxBytes
	MinRouterBackupMaxBytes     = 1 << 20
	MaxRouterBackupMaxBytes     = 64 << 20
	MinRouterBackupInterval     = time.Hour
	DefaultRouterRebootWait     = 5 * time.Minute
	DefaultRouterUpdateWait     = 15 * time.Minute
	DefaultRouterRebootCooldown = 10 * time.Minute
	DefaultRouterUpdateMinFree  = 30 << 20
	MinRouterUpdateMinFree      = 1 << 20
	MaxRouterUpdateMinFree      = 512 << 20
)

// RouterMaint — настройки обслуживания роутеров.
type RouterMaint struct {
	// BackupInterval — интервал плановых бинарных бэкапов; 0 — выключены (по умолчанию). Работают только для роутеров с
	// read_only=false и включёнными правами обслуживания.
	BackupInterval time.Duration
	// BackupKeep — сколько обычных бэкапов хранить на роутер (бэкапы pre-update хранятся отдельно, не больше двух).
	BackupKeep int
	// BackupMaxBytes — предел размера файла бэкапа.
	BackupMaxBytes int64
	// RebootWait и UpdateWait — сколько ждать возврата роутера после перезагрузки и после обновления (прошивки).
	RebootWait, UpdateWait time.Duration
	// RebootCooldown — не чаще этого интервала перезагружать один и тот же роутер.
	RebootCooldown time.Duration
	// Lock — общий замок парка: не больше одной тяжёлой операции за раз. Отключить нельзя на эталоне и боевом сервере.
	Lock bool
	// UpdateMinFree — минимум свободного места на роутере для обновления RouterOS (значение не подтверждено на живых роутерах).
	UpdateMinFree int64
}

// LoadRouterMaint читает настройки обслуживания роутеров. Ошибка называет параметр, но не значение.
func LoadRouterMaint(getenv func(string) string) (RouterMaint, error) {
	var (
		m   RouterMaint
		err error
	)
	if m.BackupInterval, err = durationEnv(getenv, EnvRouterBackupInterval, 0); err != nil {
		return RouterMaint{}, err
	}
	if m.BackupKeep, err = intEnv(getenv, EnvRouterBackupKeep, DefaultRouterBackupKeep); err != nil {
		return RouterMaint{}, err
	}
	if m.BackupMaxBytes, err = int64Env(getenv, EnvRouterBackupMaxBytes, DefaultRouterBackupMaxBytes); err != nil {
		return RouterMaint{}, err
	}
	if m.RebootWait, err = durationEnv(getenv, EnvRouterRebootWait, DefaultRouterRebootWait); err != nil {
		return RouterMaint{}, err
	}
	if m.UpdateWait, err = durationEnv(getenv, EnvRouterUpdateWait, DefaultRouterUpdateWait); err != nil {
		return RouterMaint{}, err
	}
	if m.RebootCooldown, err = durationEnv(getenv, EnvRouterRebootCooldown, DefaultRouterRebootCooldown); err != nil {
		return RouterMaint{}, err
	}
	if m.UpdateMinFree, err = int64Env(getenv, EnvRouterUpdateMinFree, DefaultRouterUpdateMinFree); err != nil {
		return RouterMaint{}, err
	}
	m.Lock = true
	if v := strings.TrimSpace(getenv(EnvRouterMaintenanceLock)); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return RouterMaint{}, fmt.Errorf("%s: ожидается true или false", EnvRouterMaintenanceLock)
		}
		m.Lock = b
	}
	return m, nil
}

func int64Env(getenv func(string) string, name string, def int64) (int64, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается целое число", name)
	}
	return n, nil
}

// Validate проверяет границы. liveRole — роль машины reference или production: общий замок парка там отключить нельзя.
func (m RouterMaint) Validate(liveRole bool) error {
	switch {
	case m.BackupInterval != 0 && m.BackupInterval < MinRouterBackupInterval:
		return fmt.Errorf("%s: 0 (выключено) или не меньше %s", EnvRouterBackupInterval, MinRouterBackupInterval)
	case m.BackupKeep < 1 || m.BackupKeep > MaxRouterBackupKeep:
		return fmt.Errorf("%s: ожидается число от 1 до %d", EnvRouterBackupKeep, MaxRouterBackupKeep)
	case m.BackupMaxBytes < MinRouterBackupMaxBytes || m.BackupMaxBytes > MaxRouterBackupMaxBytes:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvRouterBackupMaxBytes, MinRouterBackupMaxBytes, MaxRouterBackupMaxBytes)
	case m.RebootWait < time.Minute || m.RebootWait > 30*time.Minute:
		return fmt.Errorf("%s: от 1m до 30m", EnvRouterRebootWait)
	case m.UpdateWait < 5*time.Minute || m.UpdateWait > time.Hour:
		return fmt.Errorf("%s: от 5m до 1h", EnvRouterUpdateWait)
	case m.RebootCooldown < time.Minute || m.RebootCooldown > 24*time.Hour:
		return fmt.Errorf("%s: от 1m до 24h", EnvRouterRebootCooldown)
	case m.UpdateMinFree < MinRouterUpdateMinFree || m.UpdateMinFree > MaxRouterUpdateMinFree:
		return fmt.Errorf("%s: ожидается число от %d до %d", EnvRouterUpdateMinFree, MinRouterUpdateMinFree, MaxRouterUpdateMinFree)
	case !m.Lock && liveRole:
		return fmt.Errorf("%s=false запрещён на эталоне и боевом сервере: общий замок тяжёлых операций обязателен", EnvRouterMaintenanceLock)
	}
	return nil
}
