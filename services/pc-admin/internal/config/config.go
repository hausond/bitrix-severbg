package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/pc-admin/internal/domain"
)

// Prefix — префикс переменных окружения сервиса.
const Prefix = "PC_ADMIN"

// Переменные окружения. Токены вызывающих (PC_ADMIN_TOKEN_<CALLER>) читает bearer.FromEnv.
const (
	EnvAddr           = Prefix + "_ADDR"
	EnvDBPath         = Prefix + "_DB_PATH"
	EnvWriteMode      = Prefix + "_WRITE_MODE"
	EnvMaxBodyKB      = Prefix + "_MAX_BODY_KB"
	EnvIdempotencyTTL = Prefix + "_IDEMPOTENCY_TTL"
	EnvLogLevel       = Prefix + "_LOG_LEVEL"
)

// DefaultAddr — адрес HTTP API по умолчанию: только локальный запуск. В образе
// Docker — PC_ADMIN_ADDR=0.0.0.0:8080 (ENV в Dockerfile).
const DefaultAddr = "127.0.0.1:8087"

// Config — настройки сервиса. Секретов в нём нет: токены вызывающих читает
// bearer.FromEnv, а служебный ключ SSH появится на этапе а.
type Config struct {
	Addr   string
	DBPath string
	// Guard — режим записи: действия на машинах (правки реестра им не ограничиваются).
	Guard          domain.Guard
	MaxBodyBytes   int64
	IdempotencyTTL time.Duration
	LogLevel       string
	// DeployRole — роль машины (файл вне репозитория): в роли dev режим записи all запрещён.
	DeployRole deployrole.Result
}

// Load читает окружение (getenv — os.Getenv или подмена в тестах). Ошибка
// называет параметр, но не его значение.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Addr:     orDefault(getenv(EnvAddr), DefaultAddr),
		DBPath:   orDefault(getenv(EnvDBPath), "/data/pc-admin.db"),
		LogLevel: orDefault(getenv(EnvLogLevel), "info"),
	}
	var err error
	if c.IdempotencyTTL, err = durationEnv(getenv, EnvIdempotencyTTL, domain.MinIdempotencyTTL); err != nil {
		return Config{}, err
	}
	bodyKB, err := intEnv(getenv, EnvMaxBodyKB, 256)
	if err != nil {
		return Config{}, err
	}
	c.MaxBodyBytes = int64(bodyKB) << 10
	mode, err := domain.ParseWriteMode(getenv(EnvWriteMode))
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvWriteMode, err)
	}
	if c.Guard, err = domain.NewGuard(mode); err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvWriteMode, err)
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	c.DeployRole = deployrole.Load(getenv)
	if err := CheckDeployRole(c.DeployRole.Role, c.Guard.Mode()); err != nil {
		return Config{}, err
	}
	return c, nil
}

// CheckDeployRole — защита «запись all только на эталоне и боевом сервере»: на
// машине с ролью dev режим записи all запрещён (off — везде).
func CheckDeployRole(role deployrole.Role, mode domain.WriteMode) error {
	if mode == domain.WriteAll && !role.AllowsLiveAll() {
		return fmt.Errorf("%s=all запрещён на машине с ролью %s (роль — файл %s; all — только reference и production)",
			EnvWriteMode, role, deployrole.EnvFile)
	}
	return nil
}

func (c Config) validate() error {
	switch {
	case strings.TrimSpace(c.DBPath) == "":
		return fmt.Errorf("%s: не задан путь к базе", EnvDBPath)
	case c.IdempotencyTTL < domain.MinIdempotencyTTL:
		return fmt.Errorf("%s: ключи хранятся не меньше %s", EnvIdempotencyTTL, domain.MinIdempotencyTTL)
	case c.MaxBodyBytes <= 0:
		return fmt.Errorf("%s: ожидается число больше 0", EnvMaxBodyKB)
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("%s: ожидается хост:порт", EnvAddr)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("%s: ожидается debug, info, warn или error", EnvLogLevel)
	}
	return nil
}

// LoadDotEnv читает файл KEY=VALUE (строки # — комментарии) и выставляет
// переменные, которых ещё нет в окружении. Нет файла — не ошибка. Значения
// никуда не выводятся.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("файл окружения %s: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("файл окружения %s: строка %d: ожидается KEY=VALUE", path, n)
		}
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if err := os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"`)); err != nil {
			return fmt.Errorf("файл окружения %s: строка %d: %w", path, n, err)
		}
	}
	return sc.Err()
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

func intEnv(getenv func(string) string, name string, def int) (int, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается целое число", name)
	}
	return n, nil
}

func durationEnv(getenv func(string) string, name string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: ожидается длительность (например 24h)", name)
	}
	return d, nil
}
