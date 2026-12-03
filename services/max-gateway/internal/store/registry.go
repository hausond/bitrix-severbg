package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
)

// Источники записи реестра: найденные автоматически и заведённые вручную.
const (
	RegistryAuto   = "auto"
	RegistryManual = "manual"
)

// RegistryEntry — запись реестра камер.
type RegistryEntry struct {
	ID        string
	Kind      domain.Kind
	Label     string
	Host      string
	Devcode   string
	Site      string
	Entrance  string
	Source    string
	Enabled   bool
	SeenAt    time.Time
	ChangedAt time.Time
	CreatedAt time.Time
}

// Device переводит запись реестра в доменное устройство.
func (e RegistryEntry) Device() domain.Device {
	return domain.Device{
		ID: e.ID, Kind: e.Kind, Label: e.Label, Host: e.Host, Devcode: e.Devcode,
		Site: e.Site, Entrance: e.Entrance,
	}
}

// RegistryEntries возвращает записи реестра, отсортированные по виду и метке.
func (s *Store) RegistryEntries(ctx context.Context) ([]RegistryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, label, host, devcode, site, entrance,
		source, enabled, seen_at, changed_at, created_at FROM camera_registry`)
	if err != nil {
		return nil, fmt.Errorf("реестр камер: %w", err)
	}
	defer rows.Close()
	var out []RegistryEntry
	for rows.Next() {
		var (
			e                      RegistryEntry
			kind, source           string
			enabled                int
			seen, changed, created string
		)
		if err := rows.Scan(&e.ID, &kind, &e.Label, &e.Host, &e.Devcode, &e.Site, &e.Entrance,
			&source, &enabled, &seen, &changed, &created); err != nil {
			return nil, fmt.Errorf("реестр камер: %w", err)
		}
		e.Kind = domain.Kind(kind)
		e.Source = source
		e.Enabled = enabled != 0
		e.SeenAt = parseTime(seen)
		e.ChangedAt = parseTime(changed)
		e.CreatedAt = parseTime(created)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("реестр камер: %w", err)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// EnabledDevices возвращает устройства реестра, включённые в мониторинг.
func (s *Store) EnabledDevices(ctx context.Context) ([]domain.Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, label, host, devcode, site, entrance
		FROM camera_registry WHERE enabled = 1`)
	if err != nil {
		return nil, fmt.Errorf("включённые камеры: %w", err)
	}
	defer rows.Close()
	var out []domain.Device
	for rows.Next() {
		var (
			d    domain.Device
			kind string
		)
		if err := rows.Scan(&d.ID, &kind, &d.Label, &d.Host, &d.Devcode, &d.Site, &d.Entrance); err != nil {
			return nil, fmt.Errorf("включённые камеры: %w", err)
		}
		d.Kind = domain.Kind(kind)
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpsertDiscovered вносит найденные автоисточником камеры в реестр. Новые записи
// добавляются выключенными (enabled=0) — их подтверждает админ. У существующих
// авто-записей обновляются описательные поля и время появления; подтверждение
// (enabled), источник и ручные записи не трогаются.
func (s *Store) UpsertDiscovered(ctx context.Context, devices []domain.Device, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("реестр камер: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ts := formatTime(now)
	for _, d := range devices {
		if d.ID == "" {
			continue
		}
		// Новые записи выключены; у авто-записей обновляем описательные поля,
		// не задевая подтверждение (enabled) и ручные записи (source='manual').
		if _, err := tx.ExecContext(ctx, `INSERT INTO camera_registry
			(id, kind, label, host, devcode, site, entrance, source, enabled, seen_at, changed_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '', ?)
			ON CONFLICT(id) DO UPDATE SET
				kind=excluded.kind, label=excluded.label, host=excluded.host, devcode=excluded.devcode,
				site=excluded.site, entrance=excluded.entrance, seen_at=excluded.seen_at
			WHERE camera_registry.source = 'auto'`,
			d.ID, string(d.Kind), d.Label, d.Host, d.Devcode, d.Site, d.Entrance, RegistryAuto, ts, ts); err != nil {
			return fmt.Errorf("реестр камер %s: %w", d.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("реестр камер: %w", err)
	}
	return nil
}

// SetRegistryEnabled включает/выключает запись реестра (подтверждение админом).
func (s *Store) SetRegistryEnabled(ctx context.Context, id string, enabled bool, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE camera_registry SET enabled = ?, changed_at = ? WHERE id = ?",
		boolInt(enabled), formatTime(now), id)
	if err != nil {
		return false, fmt.Errorf("реестр камер %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("реестр камер %s: %w", id, err)
	}
	return n > 0, nil
}

// UpsertManual создаёт/обновляет ручную запись реестра (админ задаёт вручную).
func (s *Store) UpsertManual(ctx context.Context, e RegistryEntry, now time.Time) error {
	ts := formatTime(now)
	_, err := s.db.ExecContext(ctx, `INSERT INTO camera_registry
		(id, kind, label, host, devcode, site, entrance, source, enabled, seen_at, changed_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			kind=excluded.kind, label=excluded.label, host=excluded.host, devcode=excluded.devcode,
			site=excluded.site, entrance=excluded.entrance, source=excluded.source,
			enabled=excluded.enabled, changed_at=excluded.changed_at`,
		e.ID, string(e.Kind), e.Label, e.Host, e.Devcode, e.Site, e.Entrance, RegistryManual,
		boolInt(e.Enabled), ts, ts, ts)
	if err != nil {
		return fmt.Errorf("реестр камер %s: %w", e.ID, err)
	}
	return nil
}

// DeleteRegistry удаляет запись реестра (если она есть).
func (s *Store) DeleteRegistry(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM camera_registry WHERE id = ?", id)
	if err != nil {
		return false, fmt.Errorf("реестр камер %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("реестр камер %s: %w", id, err)
	}
	return n > 0, nil
}

// RegistryEntryByID возвращает запись реестра по id; ok=false — нет записи.
func (s *Store) RegistryEntryByID(ctx context.Context, id string) (RegistryEntry, bool, error) {
	var (
		e                      RegistryEntry
		kind, source           string
		enabled                int
		seen, changed, created string
	)
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, label, host, devcode, site, entrance,
		source, enabled, seen_at, changed_at, created_at FROM camera_registry WHERE id = ?`, id).
		Scan(&e.ID, &kind, &e.Label, &e.Host, &e.Devcode, &e.Site, &e.Entrance,
			&source, &enabled, &seen, &changed, &created)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RegistryEntry{}, false, nil
		}
		return RegistryEntry{}, false, fmt.Errorf("реестр камер %s: %w", id, err)
	}
	e.Kind = domain.Kind(kind)
	e.Source = source
	e.Enabled = enabled != 0
	e.SeenAt = parseTime(seen)
	e.ChangedAt = parseTime(changed)
	e.CreatedAt = parseTime(created)
	return e, true, nil
}
