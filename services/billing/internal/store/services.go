package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

func saveServices(ctx context.Context, tx *sql.Tx, id int64, account domain.Account, services []domain.Service) error {
	if account.Provider != "regru" {
		return errors.New("список услуг поддерживается только для Рег.ру")
	}
	at := formatTime(account.Observation.ObservedAt)
	update, err := tx.ExecContext(ctx, `INSERT INTO service_snapshots (account_id, observed_at) VALUES (?, ?)
		ON CONFLICT(account_id) DO UPDATE SET observed_at=excluded.observed_at
		WHERE excluded.observed_at > service_snapshots.observed_at`, id, at)
	if err != nil {
		return err
	}
	changed, err := update.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}

	seen := make(map[string]struct{}, len(services))
	for _, service := range services {
		service.Observation = account.Observation
		if err := service.Validate(); err != nil {
			return err
		}
		if _, duplicate := seen[service.ServiceID]; duplicate {
			return errors.New("повторяющийся идентификатор услуги")
		}
		seen[service.ServiceID] = struct{}{}
		_, err := tx.ExecContext(ctx, `INSERT INTO services
			(account_id, service_id, service_type, domain_name, expiration_date, source, observed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, service_id) DO UPDATE SET service_type=excluded.service_type,
			domain_name=excluded.domain_name, expiration_date=excluded.expiration_date,
			source=excluded.source, observed_at=excluded.observed_at`,
			id, service.ServiceID, service.Type, service.DomainName, service.ExpirationDate,
			account.Observation.Source, at)
		if err != nil {
			return err
		}
	}
	return nil
}

// ListServices читает услуги из последних успешных списков Рег.ру.
func (s *Store) ListServices(ctx context.Context, after int64, limit int) ([]domain.Service, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.account_id, s.service_id, s.service_type,
		s.domain_name, s.expiration_date, s.source, s.observed_at
		FROM services s JOIN service_snapshots snapshot
		ON snapshot.account_id = s.account_id AND snapshot.observed_at = s.observed_at
		WHERE s.id > ? ORDER BY s.id LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("чтение услуг: %w", err)
	}
	return scanRows(rows, scanService)
}

func scanService(row *sql.Rows) (domain.Service, error) {
	var s domain.Service
	var observedAt storedTime
	err := row.Scan(&s.ID, &s.AccountID, &s.ServiceID, &s.Type,
		&s.DomainName, &s.ExpirationDate, &s.Observation.Source, &observedAt)
	s.Observation.ObservedAt = time.Time(observedAt)
	return s, err
}
