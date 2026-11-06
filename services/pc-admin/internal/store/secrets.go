package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/secretbox"
)

// ErrSecretsDisabled — хранение паролей отключено: не задан ключ шифрования. Пароль
// машине задать нельзя; вход по паролю окружения и по ключу не затронут.
var ErrSecretsDisabled = errors.New("хранение паролей отключено: не задан PC_ADMIN_SECRET_KEY")

// Пароль машины в базе (machines.ssh_password) — шифрованное значение «v1:…». Machine,
// прочитанная из базы, несёт в SSHPassword именно значение из столбца (шифртекст или,
// у старых записей без ключа, открытый текст); открытый пароль получает только
// RevealPassword — в момент SSH-входа. Machine, переданная на запись, несёт открытый
// пароль: store шифрует его сам.

// sealPassword — значение столбца для открытого пароля: пустой пароль — пустая
// строка (в SQL NULL); без ключа шифрования — ErrSecretsDisabled.
func (s *Store) sealPassword(p domain.Secret) (string, error) {
	if p == "" {
		return "", nil
	}
	if s.box == nil {
		return "", ErrSecretsDisabled
	}
	return s.box.Seal(p.Reveal())
}

// RevealPassword возвращает открытый пароль по значению из Machine.SSHPassword.
// Пусто — пароль не задан. Значение без префикса — старая запись открытым текстом.
// Шифрованное значение без ключа — ErrSecretsDisabled, с повреждением или другим
// ключом — secretbox.ErrInvalid.
func (s *Store) RevealPassword(stored domain.Secret) (string, error) {
	v := stored.Reveal()
	switch {
	case v == "":
		return "", nil
	case !secretbox.IsSealed(v):
		return v, nil
	case s.box == nil:
		return "", ErrSecretsDisabled
	}
	return s.box.Open(v)
}

// SecretsEnabled — ключ шифрования задан.
func (s *Store) SecretsEnabled() bool { return s.box != nil }

// legacyPasswords возвращает id машин, пароль которых лежит открытым текстом.
func legacyPasswords(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, ssh_password FROM machines WHERE ssh_password IS NOT NULL")
	if err != nil {
		return nil, fmt.Errorf("пароли машин: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, pw string
		if err := rows.Scan(&id, &pw); err != nil {
			return nil, fmt.Errorf("пароли машин: %w", err)
		}
		if !secretbox.IsSealed(pw) {
			out[id] = pw
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("пароли машин: %w", err)
	}
	return out, nil
}

// CountLegacyPasswords — сколько машин хранят пароль открытым текстом (без значений).
func (s *Store) CountLegacyPasswords(ctx context.Context) (int, error) {
	m, err := legacyPasswords(ctx, s.db)
	return len(m), err
}

// EncryptLegacyPasswords один раз шифрует старые пароли открытым текстом одной
// транзакцией; возвращает число зашифрованных. Без ключа шифрования ничего не делает.
func (s *Store) EncryptLegacyPasswords(ctx context.Context) (int, error) {
	if s.box == nil {
		return 0, nil
	}
	n := 0
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		legacy, err := legacyPasswords(ctx, tx)
		if err != nil {
			return err
		}
		for id, pw := range legacy {
			sealed, err := s.box.Seal(pw)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE machines SET ssh_password = ? WHERE id = ?", sealed, id); err != nil {
				return fmt.Errorf("шифрование пароля машины: %w", err)
			}
		}
		n = len(legacy)
		return nil
	})
	return n, err
}
