// Команда ipeye-access — автоматизация выдачи жильцам доступа к видеонаблюдению
// IPEYE по заявкам из Битрикс24. На текущем этапе в CRM и IPEYE ничего не
// меняется: рабочий цикл (run) работает в теневом режиме.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/config"
	"ipeye-access/internal/ipeye"
	"ipeye-access/internal/requests"
)

const usage = `ipeye-access — заявки на доступ к видеонаблюдению IPEYE из Битрикс24

Использование:
  ipeye-access discover [--category <id>] [общие флаги]
  ipeye-access requests [--category <id>] [--stage <STATUS_ID>]... [--title-contains "<подстрока>"]...
                        [--limit N] [--json] [общие флаги]
  ipeye-access evaluate [--limit N] [--kind all|ipeye|keys] [--engine tesseract|paddle]
                        [--compare-ocr] [--debug-masked] [--out <каталог>] [общие флаги]
  ipeye-access run [--shadow] [--once] [--stage <STATUS_ID>]... [--limit N] [--db <путь>]
                   [--http <адрес>|off] [общие флаги]
  ipeye-access houses-scan [--out <путь>] [общие флаги]
  ipeye-access houses-reasons [--db <путь>] [--houses <путь>] [общие флаги]
  ipeye-access houses-check [--houses <путь>] [--recent 90] [--idle 365] [общие флаги]
  ipeye-access report [--db <путь>] [общие флаги]
  ipeye-access ipeye info|groups|access|passwd|delete [--login <логин>] [общие флаги]
  ipeye-access houses-ipeye [--summary <csv>]... [--stages C5:WON,C5:FINAL_INVOICE] [--out <файл>] [общие флаги]
  ipeye-access forms [общие флаги]
  ipeye-access staff-letters [--stage C5:UC_10SFAP] [--days 365] [--samples 12] [общие флаги]
  ipeye-access mail-sender [--limit 3000] [--top 6] [--format <адрес>] [общие флаги]
  ipeye-access mail-diag --ids A=<id>,... [--staff <адреса>] [--n 3] [общие флаги] (шаг 8.1: сравнение писем, чтение)
  ipeye-access mail-incoming [--deal N] [--contact C] [--mailbox <адрес> --since 1h] [общие флаги] (входящие письма, чтение)
  ipeye-access testdeals sources|create|show|cleanup [флаги] (шаг 7.11: тестовые сделки, запись в CRM)
  ipeye-access decisions export --db <база> --out <файл.csv> | diff <A.csv> <B.csv> (шаг 10.0a: эталон решений)

Общие флаги:
  --config <путь>     YAML-конфиг (по умолчанию config.yaml, необязателен)
  --env <путь>        файл с переменными окружения (по умолчанию .env)
  --log-level <ур.>   debug | info | warn | error (перекрывает конфиг)

Подробнее: ipeye-access <команда> -h
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch args[0] {
	case "discover":
		err = runDiscover(ctx, args[1:], stdout, stderr)
	case "requests":
		err = runRequests(ctx, args[1:], stdout, stderr)
	case "evaluate":
		err = runEvaluate(ctx, args[1:], stdout, stderr)
	case "run":
		err = runService(ctx, args[1:], stdout, stderr)
	case "houses-scan":
		err = runHousesScan(ctx, args[1:], stdout, stderr)
	case "houses-reasons":
		err = runHousesReasons(ctx, args[1:], stdout, stderr)
	case "houses-check":
		err = runHousesCheck(ctx, args[1:], stdout, stderr)
	case "report":
		err = runReport(ctx, args[1:], stdout, stderr)
	case "ipeye":
		err = runIPEYE(ctx, args[1:], stdout, stderr)
	case "houses-ipeye":
		err = runHousesIPEYE(ctx, args[1:], stdout, stderr)
	case "forms":
		err = runForms(ctx, args[1:], stdout, stderr)
	case "staff-letters":
		err = runStaffLetters(ctx, args[1:], stdout, stderr)
	case "mail-sender":
		err = runMailSender(ctx, args[1:], stdout, stderr)
	case "mail-diag":
		err = runMailDiag(ctx, args[1:], stdout, stderr)
	case "mail-incoming":
		err = runMailIncoming(ctx, args[1:], stdout, stderr)
	case "testdeals":
		err = runTestDeals(ctx, args[1:], stdout, stderr)
	case "decisions":
		err = runDecisions(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "неизвестная команда %q\n\n%s", args[0], usage)
		return 2
	}

	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, errDecisionsDiffer):
		return 1
	}
	fmt.Fprintln(stderr, "ошибка:", err)
	var be *bitrix.Error
	if errors.As(err, &be) && be.Hint() != "" {
		fmt.Fprintln(stderr, "подсказка:", be.Hint())
	}
	return 1
}

// errUsage — ошибка в аргументах; текст уже выведен flag-пакетом.
var errUsage = errors.New("неверные аргументы")

// commonFlags — флаги, общие для всех подкоманд.
type commonFlags struct {
	configPath string
	envPath    string
	logLevel   string
	category   categoryFlag
}

func (c *commonFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.configPath, "config", "config.yaml", "путь к YAML-конфигу")
	fs.StringVar(&c.envPath, "env", ".env", "путь к файлу .env")
	fs.StringVar(&c.logLevel, "log-level", "", "уровень логов: debug | info | warn | error")
	fs.Var(&c.category, "category", "ID воронки сделок (по умолчанию — найденная по названию из конфига)")
}

// app — всё, что нужно подкоманде для работы.
type app struct {
	cfg    config.Config
	log    *slog.Logger
	client *bitrix.Client
}

func (c *commonFlags) setup(fs *flag.FlagSet, stderr io.Writer) (*app, error) {
	cfg, err := loadConfig(fs, c)
	if err != nil {
		return nil, err
	}
	logger, err := newLogger(cfg.Log.Level, stderr)
	if err != nil {
		return nil, err
	}
	return newApp(cfg, logger)
}

// loadConfig читает конфиг; --config, заданный явно, обязан существовать.
func loadConfig(fs *flag.FlagSet, c *commonFlags) (config.Config, error) {
	configExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configExplicit = true
		}
	})
	cfg, err := config.Load(c.configPath, c.envPath, configExplicit)
	if err != nil {
		return cfg, err
	}
	if c.logLevel != "" {
		cfg.Log.Level = c.logLevel
	}
	return cfg, nil
}

func newApp(cfg config.Config, logger *slog.Logger) (*app, error) {
	client, err := bitrix.New(cfg.WebhookURL, bitrix.Options{
		RateLimitRPS:        cfg.Bitrix.RateLimitRPS,
		RateLimitBurst:      cfg.Bitrix.RateLimitBurst,
		MaxAttempts:         cfg.Bitrix.MaxAttempts,
		RetryBaseDelay:      cfg.Bitrix.RetryBaseDelay,
		RetryMaxDelay:       cfg.Bitrix.RetryMaxDelay,
		RequestTimeout:      cfg.Bitrix.RequestTimeout,
		DownloadTimeout:     cfg.Bitrix.DownloadTimeout,
		DownloadIdleTimeout: cfg.Bitrix.DownloadIdleTimeout,
		Logger:              logger,
	})
	if err != nil {
		return nil, err
	}
	logger.Debug("портал", "webhook", bitrix.MaskWebhookURL(cfg.WebhookURL))
	return &app{cfg: cfg, log: logger, client: client}, nil
}

// newIPEYE — клиент API IPEYE. live — боевой режим (изменения для любых
// логинов); иначе изменения только для ipeye.test_logins.
func newIPEYE(cfg config.Config, logger *slog.Logger, live bool) (*ipeye.Client, error) {
	if err := cfg.RequireIPEYE(); err != nil {
		return nil, err
	}
	ic := cfg.IPEYE
	return ipeye.New(ipeye.Options{
		BaseURL:        ic.BaseURL,
		Login:          cfg.IPEYELogin,
		Password:       cfg.IPEYEPassword,
		RateLimitRPS:   ic.RateLimitRPS,
		RateLimitBurst: ic.RateLimitBurst,
		MaxAttempts:    ic.MaxAttempts,
		RetryBaseDelay: ic.RetryBaseDelay,
		RetryMaxDelay:  ic.RetryMaxDelay,
		RequestTimeout: ic.RequestTimeout,
		Live:           live,
		TestLogins:     ic.TestLogins,
		Logger:         logger,
	})
}

// newLK — клиент веб-ЛК IPEYE (создание псевдопользователя и права). live —
// изменения для любых логинов; иначе только для ipeye.test_logins.
func newLK(cfg config.Config, logger *slog.Logger, live bool) (*ipeye.LK, error) {
	if err := cfg.RequireIPEYE(); err != nil {
		return nil, err
	}
	ic := cfg.IPEYE
	return ipeye.NewLK(ipeye.LKOptions{
		URL:            ic.LKURL,
		Login:          cfg.IPEYELogin,
		Password:       cfg.IPEYEPassword,
		UserGroup:      ic.LKUserGroup,
		RateLimitRPS:   ic.RateLimitRPS,
		RateLimitBurst: ic.RateLimitBurst,
		MaxAttempts:    ic.MaxAttempts,
		RetryBaseDelay: ic.RetryBaseDelay,
		RetryMaxDelay:  ic.RetryMaxDelay,
		RequestTimeout: ic.RequestTimeout,
		Live:           live,
		TestLogins:     ic.TestLogins,
		Logger:         logger,
	})
}

func parseLevel(level string) (slog.Level, error) {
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

func newLogger(level string, w io.Writer) (*slog.Logger, error) {
	l, err := parseLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: l})), nil
}

// resolveCategory выбирает воронку: по --category или по названию из конфига.
func (a *app) resolveCategory(cats []bitrix.Category, flagValue categoryFlag) (bitrix.Category, error) {
	if flagValue.set {
		for _, c := range cats {
			if c.ID == flagValue.id {
				return c, nil
			}
		}
		return bitrix.Category{}, fmt.Errorf("воронка с ID %d не найдена (список — в выводе discover)", flagValue.id)
	}
	want := requests.NormalizeTitle(a.cfg.Requests.CategoryName)
	for _, c := range cats {
		if requests.NormalizeTitle(c.Name) == want {
			return c, nil
		}
	}
	return bitrix.Category{}, fmt.Errorf("воронка с названием %q не найдена; укажите --category <id>", a.cfg.Requests.CategoryName)
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "лишние аргументы: %v\n", fs.Args())
		return errUsage
	}
	return nil
}

// categoryFlag — ID воронки; отличает «не задан» от «задан 0» (0 — основная воронка).
type categoryFlag struct {
	id  int64
	set bool
}

func (f *categoryFlag) String() string {
	if f == nil || !f.set {
		return ""
	}
	return strconv.FormatInt(f.id, 10)
}

func (f *categoryFlag) Set(s string) error {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id < 0 {
		return errors.New("ожидается неотрицательное целое")
	}
	f.id, f.set = id, true
	return nil
}

// stringsFlag — повторяемый строковый флаг.
type stringsFlag []string

func (f *stringsFlag) String() string { return strings.Join(*f, ", ") }

func (f *stringsFlag) Set(s string) error {
	*f = append(*f, s)
	return nil
}
