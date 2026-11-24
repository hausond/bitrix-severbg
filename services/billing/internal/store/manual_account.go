package store

import (
	"context"
	"database/sql"
	"errors"

	"bitrix-auto/services/billing/internal/domain"
)

// CreateManualAccount добавляет независимый ручной аккаунт с локальным внешним ID.
func (s *Store) CreateManualAccount(ctx context.Context, key domain.ManualKey, account domain.Account) (domain.ManualResult[domain.Account], error) {
	return writeManual(ctx, s, &key, "create_account", 0, account,
		func(tx *sql.Tx, obs domain.Observation) (result domain.ManualResult[domain.Account], err error) {
			if err := domain.ValidateManualAccount(account.Provider, account.Name); err != nil {
				return result, invalidManual(err)
			}
			account.ExternalID, err = manualExternalID()
			if err != nil {
				return result, err
			}
			account.Observation = obs
			err = tx.QueryRowContext(ctx, `INSERT INTO accounts (provider, external_id, name, source, observed_at)
				VALUES (?, ?, ?, ?, ?) RETURNING id`, account.Provider, account.ExternalID, account.Name,
				obs.Source, formatTime(obs.ObservedAt)).Scan(&result.ID)
			result.Value = account
			return result, err
		})
}

// SetManualBalance устанавливает наблюдение для ручного аккаунта IPEYE.
func (s *Store) SetManualBalance(ctx context.Context, id int64, balance domain.Balance) (domain.ManualResult[domain.Balance], error) {
	balance.EffectiveAt = recordTime(balance.EffectiveAt)
	return writeManual(ctx, s, nil, "set_balance", id, balance,
		func(tx *sql.Tx, obs domain.Observation) (result domain.ManualResult[domain.Balance], err error) {
			provider, source, err := accountForManual(ctx, tx, id)
			if err != nil {
				return result, err
			}
			if provider != "ipeye" || source != domain.ManualSource {
				return result, domain.ErrManualForbidden
			}
			balance.Observation = obs
			if err := balance.Validate(); err != nil {
				return result, invalidManual(err)
			}
			amount, currency := moneyValues(balance.Money)
			err = tx.QueryRowContext(ctx, `INSERT INTO balances (account_id, amount_minor, currency, source, observed_at, effective_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (account_id) DO UPDATE SET amount_minor=excluded.amount_minor, currency=excluded.currency,
					observed_at=excluded.observed_at, effective_at=excluded.effective_at
				WHERE balances.source='manual'
				RETURNING account_id`, id, amount, currency, obs.Source,
				formatTime(obs.ObservedAt), timeValue(balance.EffectiveAt)).Scan(&result.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return result, domain.ErrManualForbidden
			}
			result.Value = balance
			return result, err
		})
}
