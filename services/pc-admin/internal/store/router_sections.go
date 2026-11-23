package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// ErrSectionNotFound — у роутера нет такого раздела (ещё не собирался).
var ErrSectionNotFound = errors.New("раздел роутера не найден")

// ErrConfigNotFound — версии конфигурации с таким номером у роутера нет.
var ErrConfigNotFound = errors.New("версия конфигурации не найдена")

// replaceSections записывает разделы в транзакции вызывающего: удачный раздел заменяет данные целиком; упавший
// меняет только состояние и код ошибки — прежние данные остаются (в ответах — stale).
func replaceSections(ctx context.Context, tx *sql.Tx, id string, secs []domain.RouterSectionSave, now time.Time) error {
	at := formatTime(now)
	for _, s := range secs {
		var err error
		if s.OK {
			_, err = tx.ExecContext(ctx, `INSERT INTO router_sections (router_id, section, collected_at, state, error_code, data_at, data_json)
				VALUES (?, ?, ?, 'ok', NULL, ?, ?)
				ON CONFLICT (router_id, section) DO UPDATE SET collected_at = excluded.collected_at, state = 'ok', error_code = NULL,
				 data_at = excluded.data_at, data_json = excluded.data_json`, id, s.Section, at, at, string(s.Data))
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO router_sections (router_id, section, collected_at, state, error_code)
				VALUES (?, ?, ?, 'failed', ?)
				ON CONFLICT (router_id, section) DO UPDATE SET collected_at = excluded.collected_at, state = 'failed',
				 error_code = excluded.error_code`, id, s.Section, at, nullString(s.ErrorCode))
		}
		if err != nil {
			return fmt.Errorf("раздел роутера: %w", err)
		}
	}
	return nil
}

// ListRouterSections возвращает разделы роутера в порядке domain.SectionOrder (без данных — только состояние).
// Роутера нет — ErrRouterNotFound.
func (s *Store) ListRouterSections(ctx context.Context, id string) ([]domain.RouterSection, error) {
	return s.sections(ctx, id, "", false)
}

// GetRouterSection возвращает раздел с данными. Нет раздела — ErrSectionNotFound.
func (s *Store) GetRouterSection(ctx context.Context, id, section string) (domain.RouterSection, error) {
	out, err := s.sections(ctx, id, section, true)
	if err != nil {
		return domain.RouterSection{}, err
	}
	if len(out) == 0 {
		return domain.RouterSection{}, ErrSectionNotFound
	}
	return out[0], nil
}

func (s *Store) sections(ctx context.Context, id, only string, withData bool) ([]domain.RouterSection, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return nil, err
	}
	q := "SELECT section, collected_at, state, error_code, data_at, " + map[bool]string{true: "data_json", false: "NULL"}[withData] +
		" FROM router_sections WHERE router_id = ?"
	args := []any{id}
	if only != "" {
		q += " AND section = ?"
		args = append(args, only)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("разделы роутера: %w", err)
	}
	defer rows.Close()
	byName := map[string]domain.RouterSection{}
	for rows.Next() {
		var (
			sec                       domain.RouterSection
			collected, state          string
			errCode, dataAt, dataJSON sql.NullString
		)
		if err := rows.Scan(&sec.Section, &collected, &state, &errCode, &dataAt, &dataJSON); err != nil {
			return nil, fmt.Errorf("разделы роутера: %w", err)
		}
		if sec.CollectedAt, err = time.Parse(time.RFC3339Nano, collected); err != nil {
			return nil, fmt.Errorf("разделы роутера: время: %w", err)
		}
		if dataAt.Valid {
			t, err := time.Parse(time.RFC3339Nano, dataAt.String)
			if err != nil {
				return nil, fmt.Errorf("разделы роутера: время: %w", err)
			}
			sec.DataAt = &t
		}
		sec.ErrorCode = errCode.String
		switch {
		case state == "ok":
			sec.State = domain.SectionOK
		case sec.DataAt != nil:
			sec.State = domain.SectionStale
		default:
			sec.State = domain.SectionFailed
		}
		if dataJSON.Valid {
			sec.Data = []byte(dataJSON.String)
		}
		byName[sec.Section] = sec
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("разделы роутера: %w", err)
	}
	var out []domain.RouterSection
	for _, name := range domain.SectionOrder {
		if sec, ok := byName[name]; ok {
			out = append(out, sec)
		}
	}
	return out, nil
}

// SaveRouterConfig записывает итог сеанса снятия конфигурации одной транзакцией: состояние роутера (как при проверке
// связи), аудит и — если конфигурация получена — версию. Тот же хеш нормализованного текста, что у последней версии, —
// не новая версия: обновляется только last_checked_at (возвращается прежняя версия, PreviousSameHit). Хранятся
// последние cfg.Keep версий. Без ключа шифрования — ErrSecretsDisabled до любых изменений.
func (s *Store) SaveRouterConfig(ctx context.Context, id string, o domain.RouterCheckOutcome, cfg *domain.ConfigSave, now time.Time,
	a domain.AuditRecord) (domain.Router, *domain.ConfigSnapshot, error) {
	var enc string
	if cfg != nil {
		if s.box == nil {
			return domain.Router{}, nil, ErrSecretsDisabled
		}
		var err error
		if enc, err = s.box.Seal(cfg.Content); err != nil {
			return domain.Router{}, nil, err
		}
	}
	var (
		out  domain.Router
		snap *domain.ConfigSnapshot
	)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		pc, err := s.newPollCtx(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if err := saveRouterOutcome(ctx, tx, id, o, now, a); err != nil {
			return err
		}
		if err := outcomeEvents(ctx, tx, pc, o); err != nil {
			return err
		}
		if cfg != nil {
			var info putInfo
			if snap, info, err = putConfig(ctx, tx, id, *cfg, enc, now); err != nil {
				return err
			}
			if err := configEvent(ctx, tx, pc, cfg.Reason, info.created, info.hadPrev); err != nil {
				return err
			}
		}
		out, err = getRouter(ctx, tx, id)
		return err
	})
	return out, snap, err
}

// ConfigHash — хеш нормализованного текста конфигурации.
func ConfigHash(content string) string {
	sum := sha256.Sum256([]byte(domain.NormalizeConfig(content)))
	return hex.EncodeToString(sum[:])
}

// putInfo — что сделал putConfig: created — записана новая версия (а не обновлена проверка прежней); hadPrev — у роутера
// уже была версия до этой.
type putInfo struct{ created, hadPrev bool }

func putConfig(ctx context.Context, tx *sql.Tx, id string, cfg domain.ConfigSave, enc string, now time.Time) (*domain.ConfigSnapshot, putInfo, error) {
	hash := ConfigHash(cfg.Content)
	var (
		lastID   int64
		lastHash string
	)
	err := tx.QueryRowContext(ctx, "SELECT id, sha256_normalized FROM router_config_snapshots WHERE router_id = ? ORDER BY id DESC LIMIT 1", id).
		Scan(&lastID, &lastHash)
	switch {
	case err == nil && lastHash == hash:
		if _, err := tx.ExecContext(ctx, "UPDATE router_config_snapshots SET last_checked_at = ? WHERE id = ?", formatTime(now), lastID); err != nil {
			return nil, putInfo{}, fmt.Errorf("версия конфигурации: %w", err)
		}
		snap, err := getConfigMeta(ctx, tx, id, lastID)
		if err != nil {
			return nil, putInfo{}, err
		}
		snap.PreviousSameHit = true
		return &snap, putInfo{hadPrev: true}, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return nil, putInfo{}, fmt.Errorf("версия конфигурации: %w", err)
	}
	hadPrev := err == nil
	res, err := tx.ExecContext(ctx, `INSERT INTO router_config_snapshots
		(router_id, taken_at, last_checked_at, reason, sha256_normalized, size, ros_version, content_enc) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, formatTime(now), formatTime(now), cfg.Reason, hash, len(cfg.Content), nullString(cfg.ROSVersion), enc)
	if err != nil {
		return nil, putInfo{}, fmt.Errorf("версия конфигурации: %w", err)
	}
	newID, _ := res.LastInsertId()
	keep := cfg.Keep
	if keep < 1 {
		keep = domain.DefaultConfigKeep
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM router_config_snapshots WHERE router_id = ? AND id NOT IN
		(SELECT id FROM router_config_snapshots WHERE router_id = ? ORDER BY id DESC LIMIT ?)`, id, id, keep); err != nil {
		return nil, putInfo{}, fmt.Errorf("версия конфигурации: %w", err)
	}
	snap, err := getConfigMeta(ctx, tx, id, newID)
	if err != nil {
		return nil, putInfo{}, err
	}
	return &snap, putInfo{created: true, hadPrev: hadPrev}, nil
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getConfigMeta(ctx context.Context, q queryer, routerID string, sid int64) (domain.ConfigSnapshot, error) {
	row, _, err := scanConfig(q.QueryRowContext(ctx, `SELECT id, router_id, taken_at, last_checked_at, reason, sha256_normalized, size,
		ros_version, content_enc FROM router_config_snapshots WHERE router_id = ? AND id = ?`, routerID, sid))
	return row, err
}

func scanConfig(r *sql.Row) (domain.ConfigSnapshot, string, error) {
	var (
		c                   domain.ConfigSnapshot
		taken, checked, enc string
		ver                 sql.NullString
	)
	err := r.Scan(&c.ID, &c.RouterID, &taken, &checked, &c.Reason, &c.SHA256, &c.Size, &ver, &enc)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ConfigSnapshot{}, "", ErrConfigNotFound
	case err != nil:
		return domain.ConfigSnapshot{}, "", fmt.Errorf("версия конфигурации: %w", err)
	}
	c.ROSVersion = ver.String
	if c.TakenAt, err = time.Parse(time.RFC3339Nano, taken); err != nil {
		return domain.ConfigSnapshot{}, "", fmt.Errorf("версия конфигурации: время: %w", err)
	}
	if c.LastCheckedAt, err = time.Parse(time.RFC3339Nano, checked); err != nil {
		return domain.ConfigSnapshot{}, "", fmt.Errorf("версия конфигурации: время: %w", err)
	}
	return c, enc, nil
}

// ListConfigSnapshots возвращает версии конфигурации роутера от новых к старым, без содержимого. Роутера нет —
// ErrRouterNotFound.
func (s *Store) ListConfigSnapshots(ctx context.Context, id string) ([]domain.ConfigSnapshot, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM router_config_snapshots WHERE router_id = ? ORDER BY id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("версии конфигурации: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var sid int64
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return nil, fmt.Errorf("версии конфигурации: %w", err)
		}
		ids = append(ids, sid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("версии конфигурации: %w", err)
	}
	out := make([]domain.ConfigSnapshot, 0, len(ids))
	for _, sid := range ids {
		c, err := getConfigMeta(ctx, s.db, id, sid)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// GetConfigSnapshot возвращает версию с расшифрованным содержимым. Нет версии — ErrConfigNotFound; шифрованное
// содержимое без ключа — ErrSecretsDisabled.
func (s *Store) GetConfigSnapshot(ctx context.Context, id string, sid int64) (domain.ConfigSnapshot, error) {
	if _, err := getRouter(ctx, s.db, id); err != nil {
		return domain.ConfigSnapshot{}, err
	}
	c, enc, err := scanConfig(s.db.QueryRowContext(ctx, `SELECT id, router_id, taken_at, last_checked_at, reason, sha256_normalized,
		size, ros_version, content_enc FROM router_config_snapshots WHERE router_id = ? AND id = ?`, id, sid))
	if err != nil {
		return domain.ConfigSnapshot{}, err
	}
	if s.box == nil {
		return domain.ConfigSnapshot{}, ErrSecretsDisabled
	}
	if c.Content, err = s.box.Open(enc); err != nil {
		return domain.ConfigSnapshot{}, err
	}
	return c, nil
}

// SaveRouterSnapshot записывает только версию конфигурации (без итога проверки и аудита): снимок «до» перед записью
// на роутер. Тот же хеш, что у последней версии, — новая версия не создаётся. Без ключа шифрования — ErrSecretsDisabled.
func (s *Store) SaveRouterSnapshot(ctx context.Context, id string, cfg domain.ConfigSave, now time.Time) (*domain.ConfigSnapshot, error) {
	if s.box == nil {
		return nil, ErrSecretsDisabled
	}
	enc, err := s.box.Seal(cfg.Content)
	if err != nil {
		return nil, err
	}
	var snap *domain.ConfigSnapshot
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		pc, err := s.newPollCtx(ctx, tx, id, now)
		if err != nil {
			return err
		}
		var info putInfo
		if snap, info, err = putConfig(ctx, tx, id, cfg, enc, now); err != nil {
			return err
		}
		return configEvent(ctx, tx, pc, cfg.Reason, info.created, info.hadPrev)
	})
	return snap, err
}
