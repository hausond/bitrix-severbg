package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
)

// secretSize — длина секрета отпечатков, байт.
const secretSize = 32

// FingerprintSecret возвращает секрет HMAC-отпечатков запросов; при первом
// вызове создаёт случайный и сохраняет. Ключи идемпотентности переживают
// перезапуск, поэтому секрет хранится в той же базе.
func (s *Store) FingerprintSecret(ctx context.Context) ([]byte, error) {
	var secret []byte
	err := s.db.QueryRowContext(ctx, "SELECT secret FROM fingerprint_secrets WHERE id = 1").Scan(&secret)
	switch {
	case err == nil && len(secret) == secretSize:
		return secret, nil
	case err == nil:
		return nil, errors.New("секрет отпечатков: неверная длина")
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("секрет отпечатков: %w", err)
	}
	secret = make([]byte, secretSize)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("секрет отпечатков: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		"INSERT OR IGNORE INTO fingerprint_secrets (id, secret, created_at) VALUES (1, ?, ?)",
		secret, formatTime(s.now())); err != nil {
		return nil, fmt.Errorf("секрет отпечатков: запись: %w", err)
	}
	// Перечитываем: при гонке двух процессов на одной базе выигрывает первая запись.
	if err := s.db.QueryRowContext(ctx, "SELECT secret FROM fingerprint_secrets WHERE id = 1").Scan(&secret); err != nil {
		return nil, fmt.Errorf("секрет отпечатков: %w", err)
	}
	return secret, nil
}
