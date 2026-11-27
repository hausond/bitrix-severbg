package store

import (
	"context"
	"fmt"
	"strconv"
)

// AlertSettings — настройки оповещений, правимые из панели (хранятся в settings).
type AlertSettings struct {
	Enabled bool
	// DownAfterSeconds — сколько панель должна молчать (секунд), чтобы это
	// считалось падением. Время, а не число проверок: порог не зависит от
	// интервала опроса.
	DownAfterSeconds int
	// ConfirmOK — сколько удачных проверок подряд подтверждают возврат.
	ConfirmOK int
}

// Ключи настроек в таблице settings.
const (
	keyAlertsEnabled = "alerts_enabled"
	keyDownAfterSec  = "down_after_seconds"
	keyConfirmOK     = "confirm_ok"
)

// LoadAlertSettings читает настройки оповещений; отсутствующие значения берутся
// из defaults (обычно из конфигурации).
func (s *Store) LoadAlertSettings(ctx context.Context, defaults AlertSettings) (AlertSettings, error) {
	out := defaults
	rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM settings WHERE key IN (?, ?, ?)",
		keyAlertsEnabled, keyDownAfterSec, keyConfirmOK)
	if err != nil {
		return AlertSettings{}, fmt.Errorf("настройки оповещений: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return AlertSettings{}, fmt.Errorf("настройки оповещений: %w", err)
		}
		switch k {
		case keyAlertsEnabled:
			out.Enabled = v == "1" || v == "true"
		case keyDownAfterSec:
			if n, err := strconv.Atoi(v); err == nil {
				out.DownAfterSeconds = n
			}
		case keyConfirmOK:
			if n, err := strconv.Atoi(v); err == nil {
				out.ConfirmOK = n
			}
		}
	}
	return out, rows.Err()
}

// SaveAlertSettings сохраняет настройки оповещений.
func (s *Store) SaveAlertSettings(ctx context.Context, a AlertSettings) error {
	pairs := map[string]string{
		keyAlertsEnabled: boolStr(a.Enabled),
		keyDownAfterSec:  strconv.Itoa(a.DownAfterSeconds),
		keyConfirmOK:     strconv.Itoa(a.ConfirmOK),
	}
	for k, v := range pairs {
		if _, err := s.db.ExecContext(ctx,
			"INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
			k, v); err != nil {
			return fmt.Errorf("настройки оповещений: %w", err)
		}
	}
	return nil
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
