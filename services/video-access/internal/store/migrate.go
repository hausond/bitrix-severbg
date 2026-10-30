package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// migrationFiles — нумерованные миграции NNNN_<описание>.sql; уже применённую
// миграцию менять нельзя — только новая.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// ErrSchemaMismatch — база без учёта миграций, и её схема не совпадает с 0001:
// сервис не стартует, текст ошибки перечисляет отличия.
var ErrSchemaMismatch = errors.New("схема базы не совпадает с миграцией 0001")

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, n := range names {
		base := path.Base(n)
		num, _, ok := strings.Cut(base, "_")
		v, err := strconv.Atoi(num)
		if !ok || len(num) != 4 || err != nil || v <= 0 {
			return nil, fmt.Errorf("миграция %s: имя не по шаблону NNNN_<описание>.sql", base)
		}
		data, err := migrationFiles.ReadFile(n)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: strings.TrimSuffix(base, ".sql"), sql: string(data)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("миграции: после %d ожидалась %04d, найдена %s", i, i+1, m.name)
		}
	}
	return out, nil
}

const migrationsTable = `CREATE TABLE schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT    NOT NULL,
	applied_at TEXT    NOT NULL
)`

// migrate применяет недостающие миграции. База без таблицы schema_migrations:
// пустая — применяется всё с 0001; с таблицами (создана до миграций) — её схема
// сверяется с 0001: совпала — 0001 отмечается применённой, нет — ErrSchemaMismatch.
func migrate(db *sql.DB) error {
	ctx := context.Background()
	ms, err := loadMigrations()
	if err != nil {
		return err
	}
	tables, err := userTables(ctx, db)
	if err != nil {
		return err
	}
	applied := map[int]bool{}
	switch {
	case contains(tables, "schema_migrations"):
		if applied, err = appliedVersions(ctx, db); err != nil {
			return err
		}
	case len(tables) > 0:
		if err := adoptExisting(ctx, db, ms[0]); err != nil {
			return err
		}
		applied[ms[0].version] = true
	default:
		if _, err := db.ExecContext(ctx, migrationsTable); err != nil {
			return err
		}
	}
	for _, m := range ms {
		if applied[m.version] {
			continue
		}
		if err := apply(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func apply(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("миграция %s: %w", m.name, err)
	}
	if err := record(ctx, tx, m); err != nil {
		return err
	}
	return tx.Commit()
}

func record(ctx context.Context, tx *sql.Tx, m migration) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
		m.version, m.name, time.Now().UTC().Format(time.RFC3339))
	return err
}

// adoptExisting — база создана до миграций: схема должна совпасть с первой миграцией.
func adoptExisting(ctx context.Context, db *sql.DB, first migration) error {
	want, err := schemaOf(ctx, first.sql)
	if err != nil {
		return err
	}
	have, err := readSchema(ctx, db)
	if err != nil {
		return err
	}
	if diff := diffSchemas(want, have); len(diff) > 0 {
		return fmt.Errorf("%w (%s): %s", ErrSchemaMismatch, first.name, strings.Join(diff, "; "))
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, migrationsTable); err != nil {
		return err
	}
	if err := record(ctx, tx, first); err != nil {
		return err
	}
	return tx.Commit()
}

func appliedVersions(ctx context.Context, db *sql.DB) (map[int]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func userTables(ctx context.Context, db *sql.DB) ([]string, error) {
	return queryStrings(ctx, db, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
}

func queryStrings(ctx context.Context, db *sql.DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// dbSchema — таблица → описание колонок и индексов (для сверки, без порядка).
type dbSchema map[string]map[string]string

// schemaOf — схема, которую создаёт sql, на базе в памяти.
func schemaOf(ctx context.Context, ddl string) (dbSchema, error) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return nil, err
	}
	return readSchema(ctx, db)
}

// readSchema описывает таблицы (кроме schema_migrations): колонки — тип, NOT
// NULL, значение по умолчанию, место в первичном ключе; индексы — колонки и уникальность.
func readSchema(ctx context.Context, db *sql.DB) (dbSchema, error) {
	tables, err := userTables(ctx, db)
	if err != nil {
		return nil, err
	}
	out := dbSchema{}
	for _, t := range tables {
		if t == "schema_migrations" {
			continue
		}
		items := map[string]string{}
		rows, err := db.QueryContext(ctx, "SELECT name, upper(type), \"notnull\", coalesce(dflt_value, ''), pk FROM pragma_table_info(?)", t)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name, typ, dflt string
			var notNull, pk int
			if err := rows.Scan(&name, &typ, &notNull, &dflt, &pk); err != nil {
				rows.Close()
				return nil, err
			}
			items["колонка "+name] = fmt.Sprintf("%s notnull=%d default=%s pk=%d", typ, notNull, dflt, pk)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		idx, err := queryStrings(ctx, db, "SELECT name FROM pragma_index_list(?) WHERE origin = 'c'", t)
		if err != nil {
			return nil, err
		}
		for _, i := range idx {
			cols, err := queryStrings(ctx, db, "SELECT coalesce(name, '') FROM pragma_index_info(?) ORDER BY seqno", i)
			if err != nil {
				return nil, err
			}
			items["индекс "+i] = strings.Join(cols, ",")
		}
		out[t] = items
	}
	return out, nil
}

// diffSchemas — отличия have от want, по таблицам; пусто — совпали.
func diffSchemas(want, have dbSchema) []string {
	var diff []string
	for _, t := range sortedKeys(want) {
		h, ok := have[t]
		if !ok {
			diff = append(diff, "нет таблицы "+t)
			continue
		}
		w := want[t]
		for _, k := range sortedKeys(w) {
			switch hv, ok := h[k]; {
			case !ok:
				diff = append(diff, t+": нет "+k)
			case hv != w[k]:
				diff = append(diff, fmt.Sprintf("%s: %s — %s, ожидалось %s", t, k, hv, w[k]))
			}
		}
		for _, k := range sortedKeys(h) {
			if _, ok := w[k]; !ok {
				diff = append(diff, t+": лишняя "+k)
			}
		}
	}
	for _, t := range sortedKeys(have) {
		if _, ok := want[t]; !ok {
			diff = append(diff, "лишняя таблица "+t)
		}
	}
	return diff
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
