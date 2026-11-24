package fixture

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"

	"bitrix-auto/services/billing/internal/store"
)

//go:embed testdata/billing.json
var data []byte

// Load разбирает локальный набор с вымышленными аккаунтами всех поставщиков.
func Load() ([]store.AccountData, error) {
	var batch []store.AccountData
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&batch); err != nil {
		return nil, fmt.Errorf("чтение локальных фикстур: %w", err)
	}
	return batch, nil
}
