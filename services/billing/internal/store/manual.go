package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
)

func writeManual[T any](ctx context.Context, s *Store, key *domain.ManualKey, action string,
	accountID int64, input T, mutate func(*sql.Tx, domain.Observation) (domain.ManualResult[T], error),
) (domain.ManualResult[T], error) {
	var result domain.ManualResult[T]
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	if err := checkDataMode(ctx, tx, false); err != nil {
		if errors.Is(err, errDataMode) {
			return result, domain.ErrManualForbidden
		}
		return result, err
	}
	var keyHash, requestHash [sha256.Size]byte
	if key != nil {
		keyHash = sha256.Sum256([]byte(key.Key))
		data, err := json.Marshal(struct {
			Action    string
			AccountID int64
			Input     T
		}{action, accountID, input})
		if err != nil {
			return result, err
		}
		requestHash = sha256.Sum256(data)
		data, err = findManualResult(ctx, tx, key.Caller, keyHash, requestHash)
		if err != nil {
			return result, err
		}
		if data != nil {
			if err := json.Unmarshal(data, &result); err != nil {
				return result, err
			}
			result.Replayed = true
			return result, nil
		}
	}

	obs := domain.Observation{Source: domain.ManualSource, ObservedAt: time.Now().UTC()}
	result, err = mutate(tx, obs)
	if err != nil {
		return result, err
	}
	if key != nil {
		data, err := json.Marshal(result)
		if err != nil {
			return result, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO manual_creates
			(caller, key_hash, request_hash, result_json) VALUES (?, ?, ?, ?)`,
			key.Caller, keyHash[:], requestHash[:], string(data)); err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}

func findManualResult(ctx context.Context, tx *sql.Tx, caller string,
	keyHash, requestHash [sha256.Size]byte,
) ([]byte, error) {
	var savedHash, data []byte
	err := tx.QueryRowContext(ctx, `SELECT request_hash, result_json FROM manual_creates
		WHERE caller=? AND key_hash=?`, caller, keyHash[:]).Scan(&savedHash, &data)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case string(savedHash) != string(requestHash[:]):
		return nil, domain.ErrManualKeyConflict
	default:
		return data, nil
	}
}

func accountForManual(ctx context.Context, tx *sql.Tx, id int64) (provider, source string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT provider, source FROM accounts WHERE id=?`, id).Scan(&provider, &source)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ManualNotFound("account")
	}
	return
}

func manualRecordAccount(ctx context.Context, tx *sql.Tx, query string, id int64, entity string) (int64, error) {
	var accountID int64
	var source string
	err := tx.QueryRowContext(ctx, query, id).Scan(&accountID, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, domain.ManualNotFound(entity)
	}
	if err != nil {
		return 0, err
	}
	if source != domain.ManualSource {
		return 0, domain.ErrManualForbidden
	}
	return accountID, nil
}

func manualExternalID() (string, error) {
	id := reqid.New()
	if id == "" {
		return "", errors.New("не удалось создать идентификатор ручной записи")
	}
	return "manual:" + id, nil
}

func invalidManual(err error) error {
	return fmt.Errorf("%w: %s", domain.ErrManualValidation, err)
}

func recordTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}
