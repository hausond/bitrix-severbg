package main

import (
	"context"
	"log/slog"

	"ipeye-access/internal/actions"
	"ipeye-access/internal/bitrix"
	"ipeye-access/internal/bitrixgw"
	"ipeye-access/internal/config"
	"ipeye-access/internal/service"
)

// Источник данных Битрикс24 рабочего цикла run (шаг 10.2): прямой клиент с
// вебхуком или сервис bitrix-gateway. Автомат получает одни и те же интерфейсы;
// старый адаптер остаётся за флагом до шага 10.5 (A/B-проверка).

// bitrixCatalog — справочники портала, которые run читает при старте.
type bitrixCatalog interface {
	ListStages(ctx context.Context, categoryID int64) ([]bitrix.Stage, error)
	DealFields(ctx context.Context) ([]bitrix.FieldMeta, error)
}

type bitrixSource struct {
	mode    string
	portal  service.Portal
	catalog bitrixCatalog
	// writer — запись в сделки живого режима; reg — тестовые сделки и контакты
	// video-access (прямой клиент проверяет их сам; шлюз — по своей политике и реестру).
	writer func(reg *bitrix.TestRegistry) actions.DealWriter
}

func newBitrixSource(cfg config.Config, logger *slog.Logger) (bitrixSource, error) {
	if cfg.Bitrix.Mode == config.BitrixGateway {
		gw, err := bitrixgw.New(bitrixgw.Options{
			BaseURL:         cfg.GatewayURL,
			Token:           cfg.GatewayToken,
			Timeout:         cfg.Bitrix.GatewayTimeout,
			DownloadTimeout: cfg.Bitrix.DownloadTimeout,
			Logger:          logger,
		})
		if err != nil {
			return bitrixSource{}, err
		}
		return bitrixSource{mode: config.BitrixGateway, portal: gw, catalog: gw,
			writer: func(*bitrix.TestRegistry) actions.DealWriter { return gw }}, nil
	}
	a, err := newApp(cfg, logger)
	if err != nil {
		return bitrixSource{}, err
	}
	return bitrixSource{mode: config.BitrixDirect, portal: a.client, catalog: a.client,
		writer: func(reg *bitrix.TestRegistry) actions.DealWriter { return a.client.DealWriter(reg) }}, nil
}
