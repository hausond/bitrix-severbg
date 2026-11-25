package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

const UISSnapshotSource = "Личный кабинет UIS"

var (
	errSnapshotUnavailable = errors.New("uis_snapshot_unavailable")
	errSnapshotInvalid     = errors.New("uis_snapshot_invalid")
)

// UISSnapshot reads the latest successful observation from the local collector.
type UISSnapshot struct {
	Dir       string
	AccountID string
}

func (c UISSnapshot) FetchBalance(ctx context.Context) (domain.Balance, error) {
	if err := ctx.Err(); err != nil {
		return domain.Balance{}, err
	}
	path := filepath.Join(c.Dir, "uis-balance.json")
	info, err := os.Lstat(path)
	if err != nil {
		return domain.Balance{}, errSnapshotUnavailable
	}
	if !info.Mode().IsRegular() {
		return domain.Balance{}, errSnapshotInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return domain.Balance{}, errSnapshotUnavailable
	}
	defer file.Close()
	const maxSize = 4096
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return domain.Balance{}, errSnapshotUnavailable
	}
	if len(data) > maxSize {
		return domain.Balance{}, errSnapshotInvalid
	}
	return decodeUISSnapshot(data, c.AccountID, time.Now())
}

func decodeUISSnapshot(data []byte, expectedID string, now time.Time) (domain.Balance, error) {
	var snapshot struct {
		AppID        uint64    `json:"app_id"`
		BalanceMinor *int64    `json:"balance_minor"`
		Currency     string    `json:"currency"`
		ObservedAt   time.Time `json:"observed_at"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return domain.Balance{}, errSnapshotInvalid
	}
	var extra json.RawMessage
	_, offset := snapshot.ObservedAt.Zone()
	if decoder.Decode(&extra) != io.EOF ||
		snapshot.AppID == 0 || strconv.FormatUint(snapshot.AppID, 10) != expectedID ||
		snapshot.BalanceMinor == nil || snapshot.Currency != "RUB" ||
		snapshot.ObservedAt.IsZero() || offset != 0 || snapshot.ObservedAt.After(now) {
		return domain.Balance{}, errSnapshotInvalid
	}
	return domain.Balance{
		Money:       &domain.Money{Minor: *snapshot.BalanceMinor, Currency: "RUB"},
		Observation: domain.Observation{Source: UISSnapshotSource, ObservedAt: snapshot.ObservedAt.UTC()},
	}, nil
}
