package store

import (
	"context"
	"errors"

	"bitrix-auto/services/billing/internal/domain"
)

// SaveIPEYEBalance обновляет только настроенный автоматический аккаунт IPEYE.
func (s *Store) SaveIPEYEBalance(ctx context.Context, account domain.Account) error {
	if account.Provider != "ipeye" || account.Observation.Source != ProviderSource ||
		account.Balance == nil || account.Balance.Money == nil ||
		account.Balance.Observation.Source != ProviderSource {
		return errors.New("ожидается наблюдение баланса IPEYE из API")
	}

	// BEGIN IMMEDIATE не позволяет другому писателю поменять список аккаунтов
	// между проверкой и созданием записи.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var occupied bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM accounts WHERE provider = ? AND (external_id <> ? OR source <> ?)
	)`, account.Provider, account.ExternalID, ProviderSource).Scan(&occupied)
	if err != nil {
		return err
	}
	if occupied {
		return errors.New("в биллинге уже есть другая запись IPEYE")
	}
	if err := saveAccountData(ctx, tx, AccountData{Account: account}); err != nil {
		return err
	}
	return tx.Commit()
}
