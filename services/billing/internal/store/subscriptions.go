package store

import (
	"context"
	"database/sql"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

// ListSubscriptions читает подписки в порядке локального идентификатора.
func (s *Store) ListSubscriptions(ctx context.Context, after int64, limit int) ([]domain.Subscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, name, paid_through_date, next_charge_date, source, observed_at
		FROM subscriptions WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	return scanRows(rows, scanSubscription)
}

func scanSubscription(row *sql.Rows) (domain.Subscription, error) {
	var sub domain.Subscription
	var observedAt storedTime
	err := row.Scan(&sub.ID, &sub.AccountID, &sub.Name, &sub.PaidThroughDate, &sub.NextChargeDate,
		&sub.Observation.Source, &observedAt)
	sub.Observation.ObservedAt = time.Time(observedAt)
	return sub, err
}

// SaveManualSubscription создаёт подписку или исправляет её по локальному ID.
func (s *Store) SaveManualSubscription(ctx context.Context, key *domain.ManualKey, accountID, id int64,
	sub domain.Subscription,
) (domain.ManualResult[domain.Subscription], error) {
	return writeManual(ctx, s, key, "create_subscription", accountID, sub,
		func(tx *sql.Tx, obs domain.Observation) (domain.ManualResult[domain.Subscription], error) {
			if err := sub.Validate(); err != nil {
				return domain.ManualResult[domain.Subscription]{}, invalidManual(err)
			}
			sub.Observation = obs
			if key != nil {
				return createSubscription(ctx, tx, accountID, sub)
			}
			return updateSubscription(ctx, tx, id, sub)
		})
}

func createSubscription(ctx context.Context, tx *sql.Tx, accountID int64,
	sub domain.Subscription,
) (result domain.ManualResult[domain.Subscription], err error) {
	provider, source, err := accountForManual(ctx, tx, accountID)
	if err != nil {
		return result, err
	}
	if provider != "bitrix24" || source != domain.ManualSource {
		return result, domain.ErrManualForbidden
	}
	sub.AccountID = accountID
	err = tx.QueryRowContext(ctx, `INSERT INTO subscriptions
		(account_id, name, paid_through_date, next_charge_date, source, observed_at)
		VALUES (?, ?, ?, ?, ?, ?) RETURNING id`, accountID, sub.Name, sub.PaidThroughDate, sub.NextChargeDate,
		sub.Observation.Source, formatTime(sub.Observation.ObservedAt)).Scan(&sub.ID)
	return domain.ManualResult[domain.Subscription]{ID: sub.ID, AccountID: accountID, Value: sub}, err
}

func updateSubscription(ctx context.Context, tx *sql.Tx, id int64,
	sub domain.Subscription,
) (domain.ManualResult[domain.Subscription], error) {
	accountID, err := manualRecordAccount(ctx, tx, `SELECT account_id, source FROM subscriptions WHERE id=?`, id, "subscription")
	if err != nil {
		return domain.ManualResult[domain.Subscription]{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE subscriptions SET name=?, paid_through_date=?, next_charge_date=?, observed_at=?
		WHERE id=?`, sub.Name, sub.PaidThroughDate, sub.NextChargeDate, formatTime(sub.Observation.ObservedAt), id)
	sub.ID, sub.AccountID = id, accountID
	return domain.ManualResult[domain.Subscription]{ID: id, AccountID: accountID, Value: sub}, err
}
