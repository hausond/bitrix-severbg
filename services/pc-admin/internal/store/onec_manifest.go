package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Манифест целостности эталонной версии 1С (шаг 10.16b).

// GetManifest возвращает заголовок манифеста версии; ok == false — манифеста нет. Файлы — LoadManifestFiles.
func (s *Store) GetManifest(ctx context.Context, version string) (domain.Manifest, bool, error) {
	var (
		m                    domain.Manifest
		code, built, srcTime sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT version, state, error_code, files, bytes, built_at, source_mtime
		FROM onec_manifest_state WHERE version = ?`, version).Scan(&m.Version, &m.State, &code, &m.Files, &m.Bytes, &built, &srcTime)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Manifest{}, false, nil
	}
	if err != nil {
		return domain.Manifest{}, false, fmt.Errorf("манифест 1С: %w", err)
	}
	m.ErrorCode = code.String
	for _, p := range []struct {
		src sql.NullString
		dst **time.Time
	}{{built, &m.BuiltAt}, {srcTime, &m.SourceMTime}} {
		if !p.src.Valid {
			continue
		}
		t, perr := time.Parse(time.RFC3339Nano, p.src.String)
		if perr != nil {
			return domain.Manifest{}, false, fmt.Errorf("манифест 1С: время: %w", perr)
		}
		*p.dst = &t
	}
	return m, true, nil
}

// LoadManifestFiles возвращает файлы манифеста версии (по пути).
func (s *Store) LoadManifestFiles(ctx context.Context, version string) ([]domain.ManifestFile, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT rel_path, size, sha256 FROM onec_manifest WHERE version = ? ORDER BY rel_path", version)
	if err != nil {
		return nil, fmt.Errorf("файлы манифеста 1С: %w", err)
	}
	defer rows.Close()
	var out []domain.ManifestFile
	for rows.Next() {
		var f domain.ManifestFile
		if err := rows.Scan(&f.RelPath, &f.Size, &f.SHA256); err != nil {
			return nil, fmt.Errorf("файлы манифеста 1С: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// BeginManifest помечает манифест версии как считающийся и стирает прежние файлы.
func (s *Store) BeginManifest(ctx context.Context, version string, sourceMTime *time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM onec_manifest WHERE version = ?", version); err != nil {
			return fmt.Errorf("манифест 1С: очистка: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO onec_manifest_state (version, state, error_code, files, bytes, built_at, source_mtime)
			VALUES (?, 'pending', NULL, 0, 0, NULL, ?)
			ON CONFLICT (version) DO UPDATE SET state = 'pending', error_code = NULL, files = 0, bytes = 0, built_at = NULL,
				source_mtime = excluded.source_mtime`, version, formatOptTimePtr(sourceMTime)); err != nil {
			return fmt.Errorf("манифест 1С: начало: %w", err)
		}
		return nil
	})
}

// SaveManifestReady записывает готовый манифест версии одной транзакцией.
func (s *Store) SaveManifestReady(ctx context.Context, version string, files []domain.ManifestFile, at time.Time) error {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM onec_manifest WHERE version = ?", version); err != nil {
			return fmt.Errorf("манифест 1С: очистка: %w", err)
		}
		for _, f := range files {
			if _, err := tx.ExecContext(ctx, "INSERT INTO onec_manifest (version, rel_path, size, sha256) VALUES (?, ?, ?, ?)",
				version, f.RelPath, f.Size, f.SHA256); err != nil {
				return fmt.Errorf("манифест 1С: файл: %w", err)
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE onec_manifest_state SET state = 'ready', error_code = NULL, files = ?, bytes = ?, built_at = ?
			WHERE version = ?`, len(files), total, formatTime(at), version)
		if err != nil {
			return fmt.Errorf("манифест 1С: готов: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("манифест 1С: нет записи состояния версии")
		}
		return nil
	})
}

// SaveManifestFailed записывает неудачу построения манифеста: код причины, файлов нет.
func (s *Store) SaveManifestFailed(ctx context.Context, version, code string, sourceMTime *time.Time, at time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM onec_manifest WHERE version = ?", version); err != nil {
			return fmt.Errorf("манифест 1С: очистка: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO onec_manifest_state (version, state, error_code, files, bytes, built_at, source_mtime)
			VALUES (?, 'failed', ?, 0, 0, ?, ?)
			ON CONFLICT (version) DO UPDATE SET state = 'failed', error_code = excluded.error_code, files = 0, bytes = 0,
				built_at = excluded.built_at, source_mtime = excluded.source_mtime`,
			version, code, formatTime(at), formatOptTimePtr(sourceMTime)); err != nil {
			return fmt.Errorf("манифест 1С: неудача: %w", err)
		}
		return nil
	})
}
