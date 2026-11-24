package store

import (
	"context"
	"database/sql"
	"errors"

	"bitrix-auto/services/billing/internal/domain"
)

// SaveManualInvoice создаёт счёт или исправляет его по локальному ID.
func (s *Store) SaveManualInvoice(ctx context.Context, key *domain.ManualKey, accountID, id int64,
	invoice domain.Invoice,
) (domain.ManualResult[domain.Invoice], error) {
	return writeManual(ctx, s, key, "create_invoice", accountID, invoice,
		func(tx *sql.Tx, obs domain.Observation) (result domain.ManualResult[domain.Invoice], err error) {
			invoice.Observation = obs
			if key != nil {
				if _, _, err := accountForManual(ctx, tx, accountID); err != nil {
					return result, err
				}
				invoice.ExternalID, err = manualExternalID()
			} else {
				accountID, invoice.ExternalID, err = manualFinancialRecord(ctx, tx,
					`SELECT account_id, external_id, source FROM invoices WHERE id=?`, id, "invoice")
			}
			if err != nil {
				return result, err
			}
			if err := invoice.ValidateManual(); err != nil {
				return result, invalidManual(err)
			}
			amount, currency := moneyValues(invoice.Money)
			at := formatTime(obs.ObservedAt)
			if key != nil {
				err = tx.QueryRowContext(ctx, `INSERT INTO invoices
					(account_id, external_id, amount_minor, currency, issued_on, due_on, source, observed_at, number, status)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
					accountID, invoice.ExternalID, amount, currency, invoice.IssuedOn, invoice.DueOn,
					obs.Source, at, invoice.Number, invoice.Status).Scan(&id)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE invoices SET amount_minor=?, currency=?, issued_on=?, due_on=?,
					observed_at=?, number=?, status=? WHERE id=?`,
					amount, currency, invoice.IssuedOn, invoice.DueOn, at, invoice.Number, invoice.Status, id)
			}
			return domain.ManualResult[domain.Invoice]{ID: id, AccountID: accountID, Value: invoice}, err
		})
}

// SaveManualOperation создаёт операцию или исправляет её по локальному ID.
func (s *Store) SaveManualOperation(ctx context.Context, key *domain.ManualKey, accountID, id int64,
	operation domain.Operation,
) (domain.ManualResult[domain.Operation], error) {
	operation.OccurredAt = recordTime(operation.OccurredAt)
	return writeManual(ctx, s, key, "create_operation", accountID, operation,
		func(tx *sql.Tx, obs domain.Observation) (result domain.ManualResult[domain.Operation], err error) {
			operation.Observation = obs
			if key != nil {
				if _, _, err := accountForManual(ctx, tx, accountID); err != nil {
					return result, err
				}
				operation.ExternalID, err = manualExternalID()
			} else {
				accountID, operation.ExternalID, err = manualFinancialRecord(ctx, tx,
					`SELECT account_id, external_id, source FROM operations WHERE id=?`, id, "operation")
			}
			if err != nil {
				return result, err
			}
			if err := operation.ValidateManual(); err != nil {
				return result, invalidManual(err)
			}
			if operation.InvoiceID != nil {
				if err := checkInvoiceAccount(ctx, tx, *operation.InvoiceID, accountID); err != nil {
					return result, err
				}
			}
			amount, currency := moneyValues(operation.Money)
			at, occurred := formatTime(obs.ObservedAt), timeValue(operation.OccurredAt)
			if key != nil {
				err = tx.QueryRowContext(ctx, `INSERT INTO operations
					(account_id, external_id, amount_minor, currency, occurred_at, source, observed_at, kind, invoice_id)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
					accountID, operation.ExternalID, amount, currency, occurred,
					obs.Source, at, operation.Kind, operation.InvoiceID).Scan(&id)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE operations SET amount_minor=?, currency=?, occurred_at=?,
					observed_at=?, kind=?, invoice_id=? WHERE id=?`,
					amount, currency, occurred, at, operation.Kind, operation.InvoiceID, id)
			}
			return domain.ManualResult[domain.Operation]{ID: id, AccountID: accountID, Value: operation}, err
		})
}

func manualFinancialRecord(ctx context.Context, tx *sql.Tx, query string, id int64, entity string) (int64, string, error) {
	var accountID int64
	var externalID, source string
	err := tx.QueryRowContext(ctx, query, id).Scan(&accountID, &externalID, &source)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, "", domain.ManualNotFound(entity)
	case err != nil:
		return 0, "", err
	case source != domain.ManualSource:
		return 0, "", domain.ErrManualForbidden
	default:
		return accountID, externalID, nil
	}
}

func checkInvoiceAccount(ctx context.Context, tx *sql.Tx, id, accountID int64) error {
	var ownerID int64
	err := tx.QueryRowContext(ctx, `SELECT account_id FROM invoices WHERE id=?`, id).Scan(&ownerID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ManualNotFound("invoice")
	case err != nil:
		return err
	case ownerID != accountID:
		return domain.ErrManualInvoiceAccount
	default:
		return nil
	}
}
