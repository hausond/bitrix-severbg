// Команда video-access-tools — диагностика video-access: проверка документов на
// архиве, справочник домов, ЛК IPEYE, тестовые сделки, выгрузка и сравнение
// решений. Портал, ЛК IPEYE и распознавание — только через bitrix-gateway,
// ipeye-gateway и documents. Рабочий цикл — команда video-access.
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

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/bitrixgw"
	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

const usage = `video-access-tools — диагностика сервиса video-access

Использование:
  video-access-tools discover [--category <id>] [общие флаги]
  video-access-tools evaluate [--limit N] [--kind all|ipeye|keys] [--engine tesseract|paddle]
                        [--compare-ocr] [--debug-masked] [--out <каталог>] [общие флаги]
  video-access-tools houses-scan [--out <путь>] [общие флаги]
  video-access-tools houses-reasons [--db <путь>] [--houses <путь>] [общие флаги]
  video-access-tools houses-check [--houses <путь>] [--recent 90] [--idle 365] [общие флаги]
  video-access-tools report [--db <путь>] [общие флаги]
  video-access-tools ipeye info|groups|access|audit|passwd|delete|lk-create|lk-grant [--login <логин>] [общие флаги]
  video-access-tools houses-ipeye [--summary <csv>]... [--stages C5:WON,C5:FINAL_INVOICE] [--out <файл>] [общие флаги]
  video-access-tools forms [общие флаги]
  video-access-tools testdeals sources|create|show|check|set-egrn|set-email|send-letter|cleanup|verify-deleted [флаги]
                        (тестовые сделки, запись через тестовые методы bitrix-gateway)
  video-access-tools decisions export --db <база> --out <файл.csv> | diff <A.csv> <B.csv> (шаг 10.0a: эталон решений)

Общие флаги:
  --config <путь>     YAML-конфиг (по умолчанию config.yaml, необязателен)
  --env <путь>        файл с переменными окружения (по умолчанию .env)
  --log-level <ур.>   debug | info | warn | error (перекрывает конфиг)

Подробнее: video-access-tools <команда> -h
Рабочий цикл — отдельная команда video-access (бывшая ipeye-access run).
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
	case "evaluate":
		err = runEvaluate(ctx, args[1:], stdout, stderr)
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
	case errors.Is(err, app.ErrUsage):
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

// commonFlags — флаги, общие для всех подкоманд.
type commonFlags struct {
	app.CommonFlags
	category categoryFlag
}

func (c *commonFlags) register(fs *flag.FlagSet) {
	c.CommonFlags.Register(fs)
	fs.Var(&c.category, "category", "ID воронки сделок (по умолчанию — найденная по названию из конфига)")
}

// cli — всё, что нужно подкоманде для работы: портал — через bitrix-gateway.
type cli struct {
	cfg    config.Config
	log    *slog.Logger
	client *bitrixgw.Client
}

func (c *commonFlags) setup(fs *flag.FlagSet, stderr io.Writer) (*cli, error) {
	cfg, err := c.Load(fs)
	if err != nil {
		return nil, err
	}
	logger, err := app.NewLogger(cfg.Log.Level, stderr)
	if err != nil {
		return nil, err
	}
	return newApp(cfg, logger)
}

func newApp(cfg config.Config, logger *slog.Logger) (*cli, error) {
	client, err := app.NewBitrixGateway(cfg, logger)
	if err != nil {
		return nil, err
	}
	return &cli{cfg: cfg, log: logger, client: client}, nil
}

// resolveCategory выбирает воронку: по --category или по названию из конфига.
func (a *cli) resolveCategory(cats []bitrix.Category, flagValue categoryFlag) (bitrix.Category, error) {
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
