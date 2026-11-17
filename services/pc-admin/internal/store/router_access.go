package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// SaveRouterAccess записывает установленный доступ по ключу и аудит в одной транзакции. erasePassword — стереть
// сохранённый пароль администратора (только после проверенного входа по ключу): состояние роутера не меняется.
func (s *Store) SaveRouterAccess(ctx context.Context, id string, acc domain.RouterAccess, erasePassword bool, now time.Time,
	a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := getRouter(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO router_access (router_id, username, key_type, fingerprint, installed_at, restrict_state)
			VALUES (?, ?, ?, ?, ?, 'none')
			ON CONFLICT(router_id) DO UPDATE SET username = excluded.username, key_type = excluded.key_type,
			fingerprint = excluded.fingerprint, installed_at = excluded.installed_at, restrict_state = 'none', restrict_until = NULL`,
			id, acc.Username, acc.KeyType, acc.Fingerprint, formatTime(acc.InstalledAt)); err != nil {
			return fmt.Errorf("доступ роутера: %w", err)
		}
		if erasePassword {
			if _, err := tx.ExecContext(ctx, "UPDATE routers SET password_enc = NULL, updated_at = ? WHERE id = ?", formatTime(now), id); err != nil {
				return fmt.Errorf("доступ роутера: стирание пароля: %w", err)
			}
		}
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
		var err error
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}

// SetRouterClientName задаёт название устройства (hostname) в сохранённом списке роутера; пустое — убирает его до
// следующего сбора. Устройства в списке нет — ничего не меняется.
func (s *Store) SetRouterClientName(ctx context.Context, routerID, mac, name string) error {
	var host, lc any
	if name != "" {
		host, lc = name, strings.ToLower(name)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE router_clients SET hostname = ?, hostname_lc = ?, lease_comment = ? WHERE router_id = ? AND mac = ?",
		host, lc, host, routerID, mac); err != nil {
		return fmt.Errorf("название устройства роутера: %w", err)
	}
	return nil
}

// SetRouterRestrict записывает состояние ограничения SSH (none, pending, confirmed) и срок отката. Доступа по ключу
// нет — ErrRouterNotFound не возвращается, а возвращается ErrNoRouterAccess.
func (s *Store) SetRouterRestrict(ctx context.Context, id, state string, until *time.Time, now time.Time, a domain.AuditRecord) (domain.Router, error) {
	var out domain.Router
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var untilArg any
		if until != nil {
			untilArg = formatTime(*until)
		}
		res, err := tx.ExecContext(ctx, "UPDATE router_access SET restrict_state = ?, restrict_until = ? WHERE router_id = ?", state, untilArg, id)
		if err != nil {
			return fmt.Errorf("ограничение SSH роутера: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			if _, gerr := getRouter(ctx, tx, id); gerr != nil {
				return gerr
			}
			return ErrNoRouterAccess
		}
		if err := appendAudit(ctx, tx, a, id, now); err != nil {
			return err
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, err
}
