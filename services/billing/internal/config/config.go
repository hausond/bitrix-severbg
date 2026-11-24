package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"bitrix-auto/libs/go/bearer"
)

// Config содержит проверенные настройки процесса биллинга.
type Config struct {
	Browser      Browser
	Addr         string
	DBPath       string
	LoadFixtures bool
	Auth         *bearer.Authenticator
	WriteCallers []string
	Sync         Sync
}

// Load читает и проверяет переменные BILLING_*.
func Load() (Config, error) {
	cfg := Config{
		Addr:   env("BILLING_ADDR", "127.0.0.1:8088"),
		DBPath: env("BILLING_DB_PATH", "billing.db"),
	}
	_, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return Config{}, errors.New("BILLING_ADDR: ожидается адрес host:port")
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return Config{}, errors.New("BILLING_ADDR: ожидается порт от 1 до 65535")
	}
	if strings.TrimSpace(cfg.DBPath) == "" || strings.HasPrefix(filepath.ToSlash(cfg.DBPath), "//") {
		return Config{}, errors.New("BILLING_DB_PATH: ожидается путь к локальному файлу")
	}
	cfg.LoadFixtures, err = strconv.ParseBool(env("BILLING_LOAD_FIXTURES", "false"))
	if err != nil {
		return Config{}, errors.New("BILLING_LOAD_FIXTURES: ожидается true или false")
	}
	cfg.Browser, err = loadBrowser()
	if err != nil {
		return Config{}, err
	}
	cfg.Sync, err = loadSync()
	if err != nil {
		return Config{}, err
	}
	if cfg.LoadFixtures && cfg.Sync.Enabled() {
		return Config{}, errors.New("BILLING_LOAD_FIXTURES несовместим с обновлением данных поставщиков")
	}
	cfg.Auth, err = bearer.FromEnv("BILLING")
	if err != nil {
		return Config{}, fmt.Errorf("настройка доступа к API: %w", err)
	}
	if configured := strings.TrimSpace(env("BILLING_WRITE_CALLERS", "")); configured != "" {
		callers := cfg.Auth.Callers()
		for _, entry := range strings.Split(configured, ",") {
			caller := strings.TrimSpace(entry)
			if !slices.Contains(callers, caller) {
				return Config{}, errors.New("BILLING_WRITE_CALLERS: каждому вызывающему нужен настроенный Bearer-токен")
			}
			cfg.WriteCallers = append(cfg.WriteCallers, caller)
		}
	}
	return cfg, nil
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
