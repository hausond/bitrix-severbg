package main

import (
	"log/slog"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/config"
	"ipeye-access/internal/ipeyegw"
	"ipeye-access/internal/service"
)

// Источник ЛК IPEYE рабочего цикла run (шаг 10.3): прямые клиенты API и веб-ЛК
// или сервис ipeye-gateway. Автомат получает одни и те же интерфейсы; старый
// адаптер остаётся за флагом до шага 10.5 (A/B-проверка).

type ipeyeSource struct {
	mode   string
	reader service.IPEYEReader
	users  actions.UserAdmin
	// lk — создание и права через веб-ЛК (только живой режим тестовых сделок):
	// прямой клиент веб-ЛК создаётся по требованию, шлюз — тот же клиент.
	lk func() (actions.LKAdmin, error)
}

func newIPEYESource(cfg config.Config, logger *slog.Logger) (ipeyeSource, error) {
	if cfg.IPEYE.Mode == config.IPEYEGateway {
		gw, err := ipeyegw.New(ipeyegw.Options{
			BaseURL: cfg.IPEYEGatewayURL,
			Token:   cfg.IPEYEGatewayToken,
			Timeout: cfg.IPEYE.GatewayTimeout,
			Logger:  logger,
		})
		if err != nil {
			return ipeyeSource{}, err
		}
		return ipeyeSource{mode: config.IPEYEGateway, reader: gw, users: gw,
			lk: func() (actions.LKAdmin, error) { return gw, nil }}, nil
	}
	// Изменения — только для ipeye.test_logins (Live=false), и в --live-test тоже.
	ipc, err := newIPEYE(cfg, logger, false)
	if err != nil {
		return ipeyeSource{}, err
	}
	return ipeyeSource{mode: config.IPEYEDirect, reader: ipc, users: ipc,
		lk: func() (actions.LKAdmin, error) { return newLK(cfg, logger, false) }}, nil
}
