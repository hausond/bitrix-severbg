package store

import (
	"context"
	"database/sql"
	"fmt"

	"bitrix-auto/services/billing/internal/domain"
)

// AccountData — локальная порция данных одного аккаунта с документами и операциями.
type AccountData struct {
	// Services == nil означает отсутствие наблюдения, пустой список — успешный пустой снимок.
	Services   []domain.Service   `json:"-"`
	Account    domain.Account     `json:"account"`
	Invoices   []domain.Invoice   `json:"invoices"`
	Operations []domain.Operation `json:"operations"`
}

// Save записывает порцию наблюдений атомарно. Запись с тем же ключом заменяется
// только более свежим наблюдением. При равном времени сохраняется первый результат.
func (s *Store) Save(ctx context.Context, batch []AccountData) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("начало записи биллинга: %w", err)
	}
	defer tx.Rollback()
	for i, data := range batch {
		if err := saveAccountData(ctx, tx, data); err != nil {
			return fmt.Errorf("аккаунт %d в порции: %w", i+1, err)
		}
	}
	return tx.Commit()
}

func saveAccountData(ctx context.Context, tx *sql.Tx, data AccountData) error {
	account := data.Account
	if err := checkDataMode(ctx, tx, account.Observation.Source == fixtureSource); err != nil {
		return err
	}
	if err := account.Validate(); err != nil {
		return err
	}
	id, err := upsertAccount(ctx, tx, account)
	if err != nil {
		return err
	}
	if data.Services != nil {
		if err := saveServices(ctx, tx, id, account, data.Services); err != nil {
			return fmt.Errorf("запись списка услуг: %w", err)
		}
	}
	for i, invoice := range data.Invoices {
		if err := upsertInvoice(ctx, tx, id, invoice); err != nil {
			return fmt.Errorf("счёт %d: %w", i+1, err)
		}
	}
	for i, operation := range data.Operations {
		if err := upsertOperation(ctx, tx, id, operation); err != nil {
			return fmt.Errorf("операция %d: %w", i+1, err)
		}
	}
	return nil
}

func upsertAccount(ctx context.Context, tx *sql.Tx, a domain.Account) (int64, error) {
	_, err := tx.ExecContext(ctx, `INSERT INTO accounts (provider, external_id, name, source, observed_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider, external_id) DO UPDATE SET name=excluded.name,
		source=excluded.source, observed_at=excluded.observed_at
		WHERE excluded.observed_at > accounts.observed_at AND accounts.source <> 'manual'`,
		a.Provider, a.ExternalID, a.Name, a.Observation.Source, formatTime(a.Observation.ObservedAt))
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE provider=? AND external_id=?`, a.Provider, a.ExternalID).Scan(&id)
	if err != nil {
		return 0, err
	}
	if b := a.Balance; b != nil {
		amount, unit := moneyValues(b.Money)
		_, err := tx.ExecContext(ctx, `INSERT INTO balances (account_id, amount_minor, currency, source, observed_at, effective_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET amount_minor=excluded.amount_minor, currency=excluded.currency,
			source=excluded.source, observed_at=excluded.observed_at, effective_at=excluded.effective_at
			WHERE excluded.observed_at > balances.observed_at AND balances.source <> 'manual'
			AND (balances.effective_at IS NULL OR excluded.effective_at IS NULL
				OR excluded.effective_at >= balances.effective_at)`,
			id, amount, unit, b.Observation.Source, formatTime(b.Observation.ObservedAt), timeValue(b.EffectiveAt))
		if err != nil {
			return 0, fmt.Errorf("запись баланса: %w", err)
		}
	}
	if t := a.Terms; t != nil {
		_, err := tx.ExecContext(ctx, `INSERT INTO terms (account_id, paid_through_date, next_charge_date, source, observed_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET paid_through_date=excluded.paid_through_date,
			next_charge_date=excluded.next_charge_date, source=excluded.source, observed_at=excluded.observed_at
			WHERE excluded.observed_at > terms.observed_at AND terms.source <> 'manual'`,
			id, t.PaidThroughDate, t.NextChargeDate, t.Observation.Source, formatTime(t.Observation.ObservedAt))
		if err != nil {
			return 0, fmt.Errorf("запись сроков: %w", err)
		}
	}
	return id, nil
}

func upsertInvoice(ctx context.Context, tx *sql.Tx, id int64, i domain.Invoice) error {
	if err := i.Validate(); err != nil {
		return err
	}
	amount, unit := moneyValues(i.Money)
	_, err := tx.ExecContext(ctx, `INSERT INTO invoices (account_id, external_id, amount_minor, currency, issued_on, due_on, source, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, external_id) DO UPDATE SET amount_minor=excluded.amount_minor, currency=excluded.currency,
		issued_on=excluded.issued_on, due_on=excluded.due_on, source=excluded.source, observed_at=excluded.observed_at
		WHERE excluded.observed_at > invoices.observed_at AND invoices.source <> 'manual'`,
		id, i.ExternalID, amount, unit, i.IssuedOn, i.DueOn, i.Observation.Source, formatTime(i.Observation.ObservedAt))
	return err
}

func upsertOperation(ctx context.Context, tx *sql.Tx, id int64, o domain.Operation) error {
	if err := o.Validate(); err != nil {
		return err
	}
	amount, unit := moneyValues(o.Money)
	_, err := tx.ExecContext(ctx, `INSERT INTO operations (account_id, external_id, amount_minor, currency, occurred_at, source, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, external_id) DO UPDATE SET amount_minor=excluded.amount_minor, currency=excluded.currency,
		occurred_at=excluded.occurred_at, source=excluded.source, observed_at=excluded.observed_at
		WHERE excluded.observed_at > operations.observed_at AND operations.source <> 'manual'`,
		id, o.ExternalID, amount, unit, timeValue(o.OccurredAt), o.Observation.Source, formatTime(o.Observation.ObservedAt))
	return err
}

func moneyValues(m *domain.Money) (*int64, *string) {
	if m == nil {
		return nil, nil
	}
	return &m.Minor, &m.Currency
}
