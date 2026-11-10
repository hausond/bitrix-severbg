package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Ошибки каталога баз 1С.
var (
	// ErrBaseNotFound — записи каталога с таким id нет.
	ErrBaseNotFound = errors.New("запись каталога баз не найдена")
	// ErrBaseKeyTaken — в каталоге уже есть база с таким сервером и именем на сервере.
	ErrBaseKeyTaken = errors.New("в каталоге уже есть база с таким сервером и именем на сервере")
	// ErrBaseNameTaken — в каталоге уже есть база с таким названием.
	ErrBaseNameTaken = errors.New("в каталоге уже есть база с таким названием")
	// ErrBaseCatalogFull — каталог достиг предела записей.
	ErrBaseCatalogFull = errors.New("каталог баз заполнен")
)

// ReplaceOneCBases атомарно заменяет снимок баз машины и записывает его состояние. Прежний снимок удаляется только в
// той же транзакции, что и запись нового. Машины нет (удалена во время сбора) — ErrNotFound.
func (s *Store) ReplaceOneCBases(ctx context.Context, machineID string, at time.Time, col domain.OneCBasesCollected) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO machine_onec_bases_meta
			(machine_id, collected_at, attempted_at, count, user_profiles_with_list, common_lists_found,
			 unsupported_common_paths, dropped_sensitive_keys, truncated, error_code)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
			ON CONFLICT (machine_id) DO UPDATE SET collected_at = excluded.collected_at, attempted_at = excluded.attempted_at,
				count = excluded.count, user_profiles_with_list = excluded.user_profiles_with_list,
				common_lists_found = excluded.common_lists_found, unsupported_common_paths = excluded.unsupported_common_paths,
				dropped_sensitive_keys = excluded.dropped_sensitive_keys, truncated = excluded.truncated, error_code = NULL`,
			machineID, formatTime(at), formatTime(at), len(col.Bases), col.UserProfilesWithList, col.CommonListsFound,
			col.UnsupportedCommonPaths, col.DroppedSensitiveKeys, boolInt(col.Truncated)); err != nil {
			return mapBasesError(err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM machine_onec_bases WHERE machine_id = ?", machineID); err != nil {
			return fmt.Errorf("замена снимка баз 1С: удаление старого: %w", err)
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO machine_onec_bases
			(machine_id, base_key, source, name, kind, srvr, ref, file_path, ws_url, folder, guid, order_in_list, app, version_hint, profiles)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("замена снимка баз 1С: %w", err)
		}
		defer stmt.Close()
		for _, b := range col.Bases {
			if _, err := stmt.ExecContext(ctx, machineID, b.Key(), b.Source, b.Name, b.Kind, b.Srvr, b.Ref, b.FilePath, b.WSURL,
				b.Folder, b.GUID, b.OrderInList, b.App, b.VersionHint, max(b.Profiles, 1)); err != nil {
				return fmt.Errorf("замена снимка баз 1С: запись: %w", err)
			}
		}
		return nil
	})
}

// MarkOneCBasesError записывает причину неудачи сбора, не трогая снимок и его счётчики. Сборов ещё не было — создаёт
// состояние с пустым временем сбора. Машины нет — ErrNotFound.
func (s *Store) MarkOneCBasesError(ctx context.Context, machineID string, at time.Time, code string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO machine_onec_bases_meta (machine_id, collected_at, attempted_at, error_code)
		VALUES (?, NULL, ?, ?)
		ON CONFLICT (machine_id) DO UPDATE SET attempted_at = excluded.attempted_at, error_code = excluded.error_code`,
		machineID, formatTime(at), code)
	if err != nil {
		return mapBasesError(err)
	}
	return nil
}

func mapBasesError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintForeignKey {
		return ErrNotFound
	}
	return fmt.Errorf("состояние снимка баз 1С: %w", err)
}

// GetOneCBasesState возвращает состояние снимка баз машины; сборов не было — пустое состояние.
func (s *Store) GetOneCBasesState(ctx context.Context, machineID string) (domain.OneCBasesState, error) {
	st := domain.OneCBasesState{MachineID: machineID}
	var (
		collected, attempted, code sql.NullString
		truncated                  int
	)
	err := s.db.QueryRowContext(ctx, `SELECT collected_at, attempted_at, count, user_profiles_with_list, common_lists_found,
		unsupported_common_paths, dropped_sensitive_keys, truncated, error_code FROM machine_onec_bases_meta WHERE machine_id = ?`,
		machineID).Scan(&collected, &attempted, &st.Count, &st.UserProfilesWithList, &st.CommonListsFound,
		&st.UnsupportedCommonPaths, &st.DroppedSensitiveKeys, &truncated, &code)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return st, nil
	case err != nil:
		return domain.OneCBasesState{}, fmt.Errorf("чтение состояния снимка баз 1С: %w", err)
	}
	st.Truncated, st.ErrorCode = truncated == 1, code.String
	var perr error
	if st.CollectedAt, perr = parseOptTime(collected); perr != nil {
		return domain.OneCBasesState{}, perr
	}
	if st.AttemptedAt, perr = parseOptTime(attempted); perr != nil {
		return domain.OneCBasesState{}, perr
	}
	return st, nil
}

func parseOptTime(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v.String)
	if err != nil {
		return nil, fmt.Errorf("чтение состояния снимка баз 1С: время: %w", err)
	}
	return &t, nil
}

const basesColumns = `source, name, kind, srvr, ref, file_path, ws_url, folder, guid, order_in_list, app, version_hint, profiles`

func scanBase(rows *sql.Rows) (domain.OneCBase, error) {
	var b domain.OneCBase
	err := rows.Scan(&b.Source, &b.Name, &b.Kind, &b.Srvr, &b.Ref, &b.FilePath, &b.WSURL, &b.Folder, &b.GUID, &b.OrderInList,
		&b.App, &b.VersionHint, &b.Profiles)
	return b, err
}

// ListMachineOneCBases возвращает снимок баз машины: по ключу и источнику.
func (s *Store) ListMachineOneCBases(ctx context.Context, machineID string) ([]domain.OneCBase, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+basesColumns+" FROM machine_onec_bases WHERE machine_id = ? ORDER BY base_key, source", machineID)
	if err != nil {
		return nil, fmt.Errorf("базы 1С машины: %w", err)
	}
	defer rows.Close()
	out := []domain.OneCBase{}
	for rows.Next() {
		b, err := scanBase(rows)
		if err != nil {
			return nil, fmt.Errorf("базы 1С машины: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListAllOneCBases возвращает записи снимков всех машин (для сводки «найденные базы»).
func (s *Store) ListAllOneCBases(ctx context.Context) ([]domain.FoundRow, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT machine_id, "+basesColumns+" FROM machine_onec_bases")
	if err != nil {
		return nil, fmt.Errorf("найденные базы 1С: %w", err)
	}
	defer rows.Close()
	var out []domain.FoundRow
	for rows.Next() {
		var r domain.FoundRow
		b := &r.Base
		if err := rows.Scan(&r.MachineID, &b.Source, &b.Name, &b.Kind, &b.Srvr, &b.Ref, &b.FilePath, &b.WSURL, &b.Folder, &b.GUID,
			&b.OrderInList, &b.App, &b.VersionHint, &b.Profiles); err != nil {
			return nil, fmt.Errorf("найденные базы 1С: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FoundBaseMachines возвращает машины, на которых найдена база с ключом key (по источникам); не больше
// domain.MaxSoftwareMachines. Ответственный в выборку не входит.
func (s *Store) FoundBaseMachines(ctx context.Context, key string) ([]domain.FoundMachine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.name, m.ip, m.group_name, b.source
		FROM machine_onec_bases b JOIN machines m ON m.id = b.machine_id WHERE b.base_key = ?
		ORDER BY m.name, m.ip, b.source`, key)
	if err != nil {
		return nil, fmt.Errorf("машины с базой 1С: %w", err)
	}
	defer rows.Close()
	out := []domain.FoundMachine{}
	for rows.Next() {
		var (
			id, name, ip, source string
			group                sql.NullString
		)
		if err := rows.Scan(&id, &name, &ip, &group, &source); err != nil {
			return nil, fmt.Errorf("машины с базой 1С: %w", err)
		}
		if n := len(out); n > 0 && out[n-1].ID == id {
			out[n-1].Sources = append(out[n-1].Sources, source)
			continue
		}
		if len(out) >= domain.MaxSoftwareMachines {
			break
		}
		fm := domain.FoundMachine{ID: id, Name: name, IP: ip, Sources: []string{source}}
		if group.Valid {
			fm.Group = &group.String
		}
		out = append(out, fm)
	}
	return out, rows.Err()
}

// OneCBasesCollection — итог сбора по реестру: сколько машин всего, с удачным снимком и с ошибкой последнего сбора.
type OneCBasesCollection struct {
	Total, OK, Error int
	LastCollectedAt  *time.Time
}

// OneCBasesCollectionSummary считает итог сбора по реестру.
func (s *Store) OneCBasesCollectionSummary(ctx context.Context) (OneCBasesCollection, error) {
	var (
		c    OneCBasesCollection
		last sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM machines").Scan(&c.Total); err != nil {
		return c, fmt.Errorf("итог сбора баз 1С: %w", err)
	}
	err := s.db.QueryRowContext(ctx, `SELECT
		coalesce(sum(CASE WHEN error_code IS NULL AND collected_at IS NOT NULL THEN 1 ELSE 0 END), 0),
		coalesce(sum(CASE WHEN error_code IS NOT NULL THEN 1 ELSE 0 END), 0), max(collected_at)
		FROM machine_onec_bases_meta`).Scan(&c.OK, &c.Error, &last)
	if err != nil {
		return c, fmt.Errorf("итог сбора баз 1С: %w", err)
	}
	if c.LastCollectedAt, err = parseOptTime(last); err != nil {
		return c, err
	}
	return c, nil
}

// OneCBaseMachineCounts возвращает по ключу базы число различных машин, на которых она найдена.
func (s *Store) OneCBaseMachineCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT base_key, count(DISTINCT machine_id) FROM machine_onec_bases GROUP BY base_key")
	if err != nil {
		return nil, fmt.Errorf("число машин с базой 1С: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			k string
			n int
		)
		if err := rows.Scan(&k, &n); err != nil {
			return nil, fmt.Errorf("число машин с базой 1С: %w", err)
		}
		out[k] = n
	}
	return out, rows.Err()
}

const catalogColumns = `id, name, srvr, ref, folder, order_in_list, guid, enabled, created_at, updated_at, created_by`

func scanCatalog(r rowScanner) (domain.OneCBaseCatalogItem, error) {
	var (
		c                    domain.OneCBaseCatalogItem
		enabled              int
		createdAt, updatedAt string
	)
	if err := r.Scan(&c.ID, &c.Name, &c.Srvr, &c.Ref, &c.Folder, &c.OrderInList, &c.GUID, &enabled, &createdAt, &updatedAt, &c.CreatedBy); err != nil {
		return c, err
	}
	var err error
	c.Enabled = enabled == 1
	if c.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return c, fmt.Errorf("created_at: %w", err)
	}
	if c.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return c, fmt.Errorf("updated_at: %w", err)
	}
	return c, nil
}

// ListOneCBaseCatalog возвращает записи каталога: по порядку в списке, затем по названию.
func (s *Store) ListOneCBaseCatalog(ctx context.Context) ([]domain.OneCBaseCatalogItem, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+catalogColumns+" FROM onec_base_catalog ORDER BY order_in_list, name_key, id")
	if err != nil {
		return nil, fmt.Errorf("каталог баз 1С: %w", err)
	}
	defer rows.Close()
	out := []domain.OneCBaseCatalogItem{}
	for rows.Next() {
		c, err := scanCatalog(rows)
		if err != nil {
			return nil, fmt.Errorf("каталог баз 1С: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetOneCBaseCatalog возвращает запись каталога; нет — ErrBaseNotFound.
func (s *Store) GetOneCBaseCatalog(ctx context.Context, id string) (domain.OneCBaseCatalogItem, error) {
	c, err := scanCatalog(s.db.QueryRowContext(ctx, "SELECT "+catalogColumns+" FROM onec_base_catalog WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrBaseNotFound
	}
	if err != nil {
		return c, fmt.Errorf("каталог баз 1С: %w", err)
	}
	return c, nil
}

// mapCatalogError переводит нарушение уникальности в ErrBaseKeyTaken или ErrBaseNameTaken.
func mapCatalogError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
		if strings.Contains(err.Error(), "name_key") {
			return ErrBaseNameTaken
		}
		return ErrBaseKeyTaken
	}
	return fmt.Errorf("запись каталога баз 1С: %w", err)
}

// CreateOneCBaseCatalog добавляет запись каталога и пишет аудит в одной транзакции. Предел записей —
// ErrBaseCatalogFull; повтор сервера и имени — ErrBaseKeyTaken, повтор названия — ErrBaseNameTaken.
func (s *Store) CreateOneCBaseCatalog(ctx context.Context, c domain.OneCBaseCatalogItem, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM onec_base_catalog").Scan(&n); err != nil {
			return fmt.Errorf("каталог баз 1С: %w", err)
		}
		if n >= domain.MaxOneCBaseCatalog {
			return ErrBaseCatalogFull
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO onec_base_catalog
			(id, name, name_key, kind, srvr, ref, base_key, folder, order_in_list, guid, enabled, created_at, updated_at, created_by)
			VALUES (?, ?, ?, 'server', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Name, strings.ToLower(c.Name), c.Srvr, c.Ref, c.Key(), c.Folder, c.OrderInList, c.GUID, boolInt(c.Enabled),
			formatTime(c.CreatedAt), formatTime(c.UpdatedAt), c.CreatedBy); err != nil {
			return mapCatalogError(err)
		}
		return appendAudit(ctx, tx, a, "", c.CreatedAt)
	})
}

// UpdateOneCBaseCatalog меняет присланные поля записи и пишет аудит в одной транзакции. Сервер или имя на сервере
// изменились — идентификатор базы пересчитывается.
func (s *Store) UpdateOneCBaseCatalog(ctx context.Context, id string, p domain.OneCBasePatch, now time.Time, a domain.AuditRecord) (domain.OneCBaseCatalogItem, error) {
	var out domain.OneCBaseCatalogItem
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		c, err := scanCatalog(tx.QueryRowContext(ctx, "SELECT "+catalogColumns+" FROM onec_base_catalog WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBaseNotFound
		}
		if err != nil {
			return fmt.Errorf("каталог баз 1С: %w", err)
		}
		oldKey := c.Key()
		if p.Name != nil {
			c.Name = *p.Name
		}
		if p.Srvr != nil {
			c.Srvr = *p.Srvr
		}
		if p.Ref != nil {
			c.Ref = *p.Ref
		}
		if p.Folder != nil {
			c.Folder = *p.Folder
		}
		if p.OrderInList != nil {
			c.OrderInList = *p.OrderInList
		}
		if p.Enabled != nil {
			c.Enabled = *p.Enabled
		}
		if c.Key() != oldKey {
			c.GUID = domain.StableBaseGUID(c.Srvr, c.Ref)
		}
		c.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE onec_base_catalog SET name = ?, name_key = ?, srvr = ?, ref = ?, base_key = ?,
			folder = ?, order_in_list = ?, guid = ?, enabled = ?, updated_at = ? WHERE id = ?`,
			c.Name, strings.ToLower(c.Name), c.Srvr, c.Ref, c.Key(), c.Folder, c.OrderInList, c.GUID, boolInt(c.Enabled),
			formatTime(now), id); err != nil {
			return mapCatalogError(err)
		}
		out = c
		return appendAudit(ctx, tx, a, "", now)
	})
	return out, err
}

// DeleteOneCBaseCatalog удаляет запись каталога и пишет аудит в одной транзакции.
func (s *Store) DeleteOneCBaseCatalog(ctx context.Context, id string, now time.Time, a domain.AuditRecord) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var assigned int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM machine_onec_base_assignments WHERE base_id = ?", id).Scan(&assigned); err != nil {
			return fmt.Errorf("каталог баз 1С: %w", err)
		}
		if assigned > 0 {
			return ErrBaseAssigned
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM onec_base_catalog WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("каталог баз 1С: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrBaseNotFound
		}
		return appendAudit(ctx, tx, a, "", now)
	})
}
