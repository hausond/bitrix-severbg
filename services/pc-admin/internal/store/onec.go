package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Контроль версий 1С (шаг 10.16a): эталон с обменки и выборки для статусов машин. Статус машины в базе не хранится.

// GetOneCReference возвращает текущую запись эталона; ok == false — проверок ещё не было.
func (s *Store) GetOneCReference(ctx context.Context) (domain.OneCReference, bool, error) {
	ref, err := scanOneC(s.db.QueryRowContext(ctx, `SELECT version, source_rel_path, source_kind, size, mtime, detected_at,
		previous_version, checked_at, error_code, stale, auth_fingerprint FROM onec_reference WHERE id = 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.OneCReference{}, false, nil
	}
	if err != nil {
		return domain.OneCReference{}, false, fmt.Errorf("эталон 1С: %w", err)
	}
	return ref, true, nil
}

func scanOneC(r rowScanner) (domain.OneCReference, error) {
	var (
		ref                                                 domain.OneCReference
		version, path, kind, mtime, detected, prev, checked sql.NullString
		code, fp                                            sql.NullString
		size                                                sql.NullInt64
		stale                                               int
	)
	if err := r.Scan(&version, &path, &kind, &size, &mtime, &detected, &prev, &checked, &code, &stale, &fp); err != nil {
		return domain.OneCReference{}, err
	}
	ref.Version, ref.SourceRelPath, ref.SourceKind = version.String, path.String, kind.String
	ref.Size, ref.PreviousVersion, ref.ErrorCode = size.Int64, prev.String, code.String
	ref.Stale, ref.AuthFingerprint = stale == 1, fp.String
	var err error
	for _, p := range []struct {
		src sql.NullString
		dst **time.Time
	}{{mtime, &ref.MTime}, {detected, &ref.DetectedAt}, {checked, &ref.CheckedAt}} {
		if !p.src.Valid {
			continue
		}
		t, perr := time.Parse(time.RFC3339Nano, p.src.String)
		if perr != nil {
			err = perr
			break
		}
		*p.dst = &t
	}
	return ref, err
}

// OneCSaved — итог SaveOneCCheck.
type OneCSaved struct {
	Reference domain.OneCReference
	// Changed — эталон сменился (или определён впервые); Previous — прежний ("" — не было).
	Changed  bool
	Previous string
}

// SaveOneCCheck записывает итог проверки обменки одной транзакцией.
//   - Удалась: эталон обновляется; если версия сменилась (или определена впервые), пишется история и ровно одна
//     запись аудита changeAudit (Detail заполняет сам метод); без смены аудит не пишется.
//   - Не удалась: прежний эталон остаётся и помечается stale; пишутся время, код причины и (для отказа учётной
//     записи) подпись настроек authFP.
func (s *Store) SaveOneCCheck(ctx context.Context, res domain.OneCCheckResult, at time.Time, authFP string,
	changeAudit domain.AuditRecord) (OneCSaved, error) {
	var out OneCSaved
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		out = OneCSaved{}
		old, err := scanOneC(tx.QueryRowContext(ctx, `SELECT version, source_rel_path, source_kind, size, mtime, detected_at,
			previous_version, checked_at, error_code, stale, auth_fingerprint FROM onec_reference WHERE id = 1`))
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("эталон 1С: чтение: %w", err)
		}
		now := formatTime(at)
		if res.ErrorCode != "" {
			stale := 0
			if old.Version != "" {
				stale = 1
			}
			fp := sql.NullString{}
			if res.ErrorCode == domain.OneCErrAuthFailed && authFP != "" {
				fp = sql.NullString{String: authFP, Valid: true}
			}
			if exists {
				_, err = tx.ExecContext(ctx, `UPDATE onec_reference SET checked_at = ?, error_code = ?, stale = ?, auth_fingerprint = ?
					WHERE id = 1`, now, res.ErrorCode, stale, fp)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO onec_reference (id, checked_at, error_code, stale, auth_fingerprint)
					VALUES (1, ?, ?, 0, ?)`, now, res.ErrorCode, fp)
			}
			if err != nil {
				return fmt.Errorf("эталон 1С: запись ошибки: %w", err)
			}
			return nil
		}

		version := res.Version.String()
		out.Changed = !exists || old.Version != version
		out.Previous = old.Version
		detected, prev := formatOptTimePtr(old.DetectedAt), nullString(old.PreviousVersion)
		if out.Changed {
			detected, prev = now, nullString(old.Version)
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO onec_reference_history (version, first_seen_at) VALUES (?, ?)",
				version, now); err != nil {
				return fmt.Errorf("эталон 1С: история версий: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO onec_reference (id, version, source_rel_path, source_kind, size, mtime,
			detected_at, previous_version, checked_at, error_code, stale, auth_fingerprint)
			VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, NULL, 0, NULL)
			ON CONFLICT (id) DO UPDATE SET version = excluded.version, source_rel_path = excluded.source_rel_path,
				source_kind = excluded.source_kind, size = excluded.size, mtime = excluded.mtime,
				detected_at = excluded.detected_at, previous_version = excluded.previous_version,
				checked_at = excluded.checked_at, error_code = NULL, stale = 0, auth_fingerprint = NULL`,
			version, res.SourceRelPath, res.SourceKind, res.Size, formatTime(res.MTime), detected, prev, now); err != nil {
			return fmt.Errorf("эталон 1С: запись: %w", err)
		}
		if out.Changed {
			rec := changeAudit
			if old.Version == "" {
				rec.Detail = "эталон 1С определён: " + version
			} else {
				rec.Detail = "эталон 1С: " + old.Version + " → " + version
			}
			if err := appendAudit(ctx, tx, rec, "", at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return OneCSaved{}, err
	}
	ref, _, gerr := s.GetOneCReference(ctx)
	out.Reference = ref
	return out, gerr
}

func formatOptTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

// OneCSalt возвращает соль подписи настроек учётной записи; при первом обращении создаёт её.
func (s *Store) OneCSalt(ctx context.Context) ([]byte, error) {
	var salt []byte
	err := s.db.QueryRowContext(ctx, "SELECT salt FROM onec_secret_salt WHERE id = 1").Scan(&salt)
	if err == nil {
		return salt, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("соль подписи: %w", err)
	}
	salt = make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("соль подписи: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO onec_secret_salt (id, salt) VALUES (1, ?)", salt); err != nil {
		return nil, fmt.Errorf("соль подписи: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT salt FROM onec_secret_salt WHERE id = 1").Scan(&salt); err != nil {
		return nil, fmt.Errorf("соль подписи: %w", err)
	}
	return salt, nil
}

// ListSoftwareStates возвращает состояния сохранённых списков ПО всех машин (одним запросом): когда собран список и
// код ошибки последнего опроса. Машины без записи в карте — списка ПО нет и опросов не было.
func (s *Store) ListSoftwareStates(ctx context.Context) (map[string]domain.SoftwareState, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT machine_id, collected_at, count, truncated, error_code FROM machine_software_meta")
	if err != nil {
		return nil, fmt.Errorf("состояния списков ПО: %w", err)
	}
	defer rows.Close()
	out := map[string]domain.SoftwareState{}
	for rows.Next() {
		var (
			st        domain.SoftwareState
			at, code  sql.NullString
			truncated int
		)
		if err := rows.Scan(&st.MachineID, &at, &st.Count, &truncated, &code); err != nil {
			return nil, fmt.Errorf("состояния списков ПО: %w", err)
		}
		st.Truncated, st.ErrorCode = truncated == 1, code.String
		if at.Valid {
			t, err := time.Parse(time.RFC3339Nano, at.String)
			if err != nil {
				return nil, fmt.Errorf("состояния списков ПО: collected_at: %w", err)
			}
			st.CollectedAt = &t
		}
		out[st.MachineID] = st
	}
	return out, rows.Err()
}

// ListOneCSoftware возвращает записи ПО, в названии которых есть «1» (кандидаты в платформу 1С), по машинам.
// Окончательный отбор — domain.OneCInstalls: регистр кириллицы SQLite не сворачивает, поэтому здесь только грубый
// фильтр по цифре.
func (s *Store) ListOneCSoftware(ctx context.Context) (map[string][]domain.SoftwareItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT machine_id, name, version, publisher, arch FROM machine_software
		WHERE instr(name, '1') > 0`)
	if err != nil {
		return nil, fmt.Errorf("ПО 1С по машинам: %w", err)
	}
	defer rows.Close()
	out := map[string][]domain.SoftwareItem{}
	for rows.Next() {
		var (
			id string
			it domain.SoftwareItem
		)
		if err := rows.Scan(&id, &it.Name, &it.Version, &it.Publisher, &it.Arch); err != nil {
			return nil, fmt.Errorf("ПО 1С по машинам: %w", err)
		}
		if strings.TrimSpace(it.Name) != "" {
			out[id] = append(out[id], it)
		}
	}
	return out, rows.Err()
}
