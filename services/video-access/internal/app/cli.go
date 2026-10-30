package app

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"bitrix-auto/services/video-access/internal/bitrixgw"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/ipeyegw"
)

// Общее для video-access и video-access-tools: флаги конфига, логгеры и клиенты
// сервисов.

// ErrUsage — ошибка в аргументах; текст уже выведен flag-пакетом.
var ErrUsage = errors.New("неверные аргументы")

// CommonFlags — флаги конфига, общие для всех команд.
type CommonFlags struct {
	ConfigPath string
	EnvPath    string
	LogLevel   string
}

// Register добавляет флаги --config, --env и --log-level.
func (c *CommonFlags) Register(fs *flag.FlagSet) {
	fs.StringVar(&c.ConfigPath, "config", "config.yaml", "путь к YAML-конфигу")
	fs.StringVar(&c.EnvPath, "env", ".env", "путь к файлу .env")
	fs.StringVar(&c.LogLevel, "log-level", "", "уровень логов: debug | info | warn | error")
}

// Load читает конфиг; --config, заданный явно, обязан существовать.
func (c *CommonFlags) Load(fs *flag.FlagSet) (config.Config, error) {
	configExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configExplicit = true
		}
	})
	cfg, err := config.Load(c.ConfigPath, c.EnvPath, configExplicit)
	if err != nil {
		return cfg, err
	}
	if c.LogLevel != "" {
		cfg.Log.Level = c.LogLevel
	}
	return cfg, nil
}

// ParseFlags разбирает флаги; лишние позиционные аргументы — ошибка.
func ParseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return ErrUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "лишние аргументы: %v\n", fs.Args())
		return ErrUsage
	}
	return nil
}

// ParseLevel — уровень логов по названию.
func ParseLevel(level string) (slog.Level, error) {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("неизвестный уровень логов %q", level)
}

// NewLogger — текстовый лог диагностических команд.
func NewLogger(level string, w io.Writer) (*slog.Logger, error) {
	l, err := ParseLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: l})), nil
}

// NewServiceLogger — slog JSON в консоль и (если задан) в файл.
func NewServiceLogger(level, file string, console io.Writer) (*slog.Logger, func(), error) {
	l, err := ParseLevel(level)
	if err != nil {
		return nil, nil, err
	}
	w, closeFn := console, func() {}
	if file != "" {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return nil, nil, err
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, nil, err
		}
		w, closeFn = io.MultiWriter(console, f), func() { f.Close() }
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l})), closeFn, nil
}

// NewBitrixGateway — клиент bitrix-gateway: сделки, справочники и запись живого
// режима (тестовые объекты шлюз проверяет по своей политике и реестру).
func NewBitrixGateway(cfg config.Config, logger *slog.Logger) (*bitrixgw.Client, error) {
	if err := cfg.RequireBitrix(); err != nil {
		return nil, err
	}
	return bitrixgw.New(bitrixgw.Options{
		BaseURL:         cfg.BitrixGatewayURL,
		Token:           cfg.BitrixGatewayToken,
		Timeout:         cfg.Bitrix.GatewayTimeout,
		DownloadTimeout: cfg.Bitrix.DownloadTimeout,
		Logger:          logger,
	})
}

// NewIPEYEGateway — клиент ipeye-gateway (API и веб-ЛК IPEYE). Изменения разрешает
// режим записи шлюза (по умолчанию off; test_logins — только тестовые логины).
func NewIPEYEGateway(cfg config.Config, logger *slog.Logger) (*ipeyegw.Client, error) {
	if err := cfg.RequireIPEYE(); err != nil {
		return nil, err
	}
	return ipeyegw.New(ipeyegw.Options{
		BaseURL: cfg.IPEYEGatewayURL,
		Token:   cfg.IPEYEGatewayToken,
		Timeout: cfg.IPEYE.GatewayTimeout,
		Logger:  logger,
	})
}

// StringsFlag — повторяемый строковый флаг.
type StringsFlag []string

func (f *StringsFlag) String() string { return strings.Join(*f, ", ") }

// Set добавляет значение.
func (f *StringsFlag) Set(s string) error {
	*f = append(*f, s)
	return nil
}

// DealsFlag — повторяемый флаг с ID сделок.
type DealsFlag []int64

func (f *DealsFlag) String() string {
	parts := make([]string, len(*f))
	for i, id := range *f {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

// Set добавляет ID сделки.
func (f *DealsFlag) Set(s string) error {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return errors.New("ожидается положительный ID сделки")
	}
	*f = append(*f, id)
	return nil
}

// IDs — множество заданных сделок; nil — не заданы.
func (f DealsFlag) IDs() map[int64]bool {
	if len(f) == 0 {
		return nil
	}
	m := make(map[int64]bool, len(f))
	for _, id := range f {
		m[id] = true
	}
	return m
}
