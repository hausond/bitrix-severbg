package app

import (
	"context"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// Источники рабочего цикла run: Битрикс24 — bitrix-gateway, ЛК IPEYE —
// ipeye-gateway, распознавание — сервис documents (run_ocr.go).

// bitrixCatalog — справочники портала, которые run читает при старте.
type bitrixCatalog interface {
	ListStages(ctx context.Context, categoryID int64) ([]bitrix.Stage, error)
	DealFields(ctx context.Context) ([]bitrix.FieldMeta, error)
}
