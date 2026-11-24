package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

// ListAccounts читает аккаунты в порядке локального идентификатора.
func (s *Store) ListAccounts(ctx context.Context, after int64, limit int) ([]domain.Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.provider, a.external_id, a.name, a.source, a.observed_at,
		b.amount_minor, b.currency, b.source, b.observed_at, b.effective_at,
		t.paid_through_date, t.next_charge_date, t.source, t.observed_at
		FROM accounts a LEFT JOIN balances b ON b.account_id = a.id LEFT JOIN terms t ON t.account_id = a.id
		WHERE a.id > ? ORDER BY a.id LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("чтение аккаунтов: %w", err)
	}
	return scanRows(rows, scanAccount)
}

// ListInvoices читает счета в порядке локального идентификатора.
func (s *Store) ListInvoices(ctx context.Context, after int64, limit int) ([]domain.Invoice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, external_id, amount_minor, currency, issued_on, due_on, source, observed_at, number, status
		FROM invoices WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("чтение счетов: %w", err)
	}
	return scanRows(rows, scanInvoice)
}

// ListOperations читает денежные операции в порядке локального идентификатора.
func (s *Store) ListOperations(ctx context.Context, after int64, limit int) ([]domain.Operation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, external_id, amount_minor, currency, occurred_at, source, observed_at, kind, invoice_id
		FROM operations WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("чтение операций: %w", err)
	}
	return scanRows(rows, scanOperation)
}

func scanRows[T any](rows *sql.Rows, scan func(*sql.Rows) (T, error)) ([]T, error) {
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanAccount(row *sql.Rows) (domain.Account, error) {
	var a domain.Account
	var observedAt storedTime
	var balance domain.Balance
	var terms domain.Terms
	var bAt, effectiveAt, tAt *storedTime
	var bSource, tSource sql.NullString
	var money storedMoney
	err := row.Scan(&a.ID, &a.Provider, &a.ExternalID, &a.Name, &a.Observation.Source, &observedAt,
		&money.minor, &money.currency, &bSource, &bAt, &effectiveAt,
		&terms.PaidThroughDate, &terms.NextChargeDate, &tSource, &tAt)
	if err != nil {
		return a, err
	}
	a.Observation.ObservedAt = time.Time(observedAt)
	if bAt != nil {
		balance.Observation = domain.Observation{Source: bSource.String, ObservedAt: time.Time(*bAt)}
		balance.Money = money.value()
		balance.EffectiveAt = (*time.Time)(effectiveAt)
		a.Balance = &balance
	}
	if tAt != nil {
		terms.Observation = domain.Observation{Source: tSource.String, ObservedAt: time.Time(*tAt)}
		a.Terms = &terms
	}
	return a, nil
}

func scanInvoice(row *sql.Rows) (domain.Invoice, error) {
	var i domain.Invoice
	var observedAt storedTime
	var money storedMoney
	err := row.Scan(&i.ID, &i.AccountID, &i.ExternalID, &money.minor, &money.currency,
		&i.IssuedOn, &i.DueOn, &i.Observation.Source, &observedAt, &i.Number, &i.Status)
	i.Money = money.value()
	i.Observation.ObservedAt = time.Time(observedAt)
	return i, err
}

func scanOperation(row *sql.Rows) (domain.Operation, error) {
	var o domain.Operation
	var observedAt storedTime
	var occurredAt *storedTime
	var money storedMoney
	err := row.Scan(&o.ID, &o.AccountID, &o.ExternalID, &money.minor, &money.currency,
		&occurredAt, &o.Observation.Source, &observedAt, &o.Kind, &o.InvoiceID)
	o.Money = money.value()
	o.OccurredAt = (*time.Time)(occurredAt)
	o.Observation.ObservedAt = time.Time(observedAt)
	return o, err
}

type storedMoney struct {
	minor    sql.NullInt64
	currency sql.NullString
}

func (m storedMoney) value() *domain.Money {
	if !m.minor.Valid {
		return nil
	}
	return &domain.Money{Minor: m.minor.Int64, Currency: m.currency.String}
}

type storedTime time.Time

// Scan разбирает время, записанное функцией formatTime.
func (t *storedTime) Scan(src any) error {
	value, ok := src.(string)
	if !ok {
		return fmt.Errorf("ожидалось время SQLite в виде текста, получено %T", src)
	}
	parsed, err := time.Parse(timestamp, value)
	if err != nil {
		return err
	}
	*t = storedTime(parsed)
	return nil
}
