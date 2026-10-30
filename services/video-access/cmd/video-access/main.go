// Команда video-access — рабочий цикл выдачи жильцам доступа к видеонаблюдению
// IPEYE по заявкам из Битрикс24: портал, ЛК IPEYE и распознавание — через
// bitrix-gateway, ipeye-gateway и documents. Диагностика — video-access-tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"bitrix-auto/services/video-access/internal/app"
	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 1 && args[0] == "healthcheck" {
		return app.Healthcheck(ctx, stderr)
	}
	err := app.Run(ctx, args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, app.ErrUsage):
		return 2
	}
	fmt.Fprintln(stderr, "ошибка:", err)
	var be *bitrix.Error
	if errors.As(err, &be) && be.Hint() != "" {
		fmt.Fprintln(stderr, "подсказка:", be.Hint())
	}
	return 1
}
