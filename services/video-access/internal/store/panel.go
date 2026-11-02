package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"bitrix-auto/services/video-access/internal/domain/requests"
)

// Чтение для API панели: страницы заявок и журнала с курсором, ключи
// идемпотентности POST /v1/cycles. ПДн в этих таблицах нет.

// PageKey — позиция страницы: время записи (мс Unix) и её id. Следующая страница
// начинается сразу после этой записи (порядок — новые сначала).
type PageKey struct {
	At int64
	ID int64
}

// RequestFilter — отбор заявок.
type RequestFilter struct {
	Statuses []requests.Status // пусто — любые
	Verdict  string            // PASS | REVIEW; пусто — любой
	Route    string            // auto | resident | staff; пусто — любой
	After    *PageKey          // nil — первая страница
	Limit    int
}

// ListRequests — страница заявок, новые (по updated_at) сначала; next — ключ
// следующей страницы (nil — это последняя).
func (s *Store) ListRequests(ctx context.Context, f RequestFilter) (items []requests.State, next *PageKey, err error) {
	var (
		where []string
		args  []any
	)
	if len(f.Statuses) > 0 {
		where = append(where, "status IN ("+placeholders(len(f.Statuses))+")")
		for _, st := range f.Statuses {
			args = append(args, string(st))
		}
	}
	if f.Verdict != "" {
		where = append(where, "verdict = ?")
		args = append(args, f.Verdict)
	}
	switch f.Route {
	case "":
	case requests.RouteAuto:
		where = append(where, "route = '' AND verdict = ?")
		args = append(args, requests.VerdictPass)
	default:
		where = append(where, "route = ?")
		args = append(args, f.Route)
	}
	if f.After != nil {
		where = append(where, "(updated_at < ? OR (updated_at = ? AND deal_id < ?))")
		args = append(args, f.After.At, f.After.At, f.After.ID)
	}
	q := "SELECT " + requestCols + " FROM requests"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY updated_at DESC, deal_id DESC LIMIT ?"
	args = append(args, f.Limit+1)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	items, err = collect(rows)
	if err != nil {
		return nil, nil, err
	}
	if len(items) > f.Limit {
		items = items[:f.Limit]
		last := items[len(items)-1]
		next = &PageKey{At: ms(last.UpdatedAt), ID: last.DealID}
	}
	return items, next, nil
}

// ActionFilter — отбор записей журнала действий.
type ActionFilter struct {
	DealID int64    // 0 — все сделки
	After  *PageKey // nil — первая страница
	Limit  int
}

// ListActions — страница журнала действий, новые (по started_at) сначала.
func (s *Store) ListActions(ctx context.Context, f ActionFilter) (items []requests.Action, next *PageKey, err error) {
	var (
		where []string
		args  []any
	)
	if f.DealID != 0 {
		where = append(where, "deal_id = ?")
		args = append(args, f.DealID)
	}
	if f.After != nil {
		where = append(where, "(started_at < ? OR (started_at = ? AND rowid < ?))")
		args = append(args, f.After.At, f.After.At, f.After.ID)
	}
	q := "SELECT rowid, deal_id, step, state, result, mode, started_at, finished_at FROM actions"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY started_at DESC, rowid DESC LIMIT ?"
	args = append(args, f.Limit+1)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var (
			a                 requests.Action
			rowID             int64
			started, finished int64
		)
		if err := rows.Scan(&rowID, &a.DealID, &a.Step, &a.State, &a.Result, &a.Mode, &started, &finished); err != nil {
			return nil, nil, err
		}
		a.StartedAt, a.FinishedAt = fromMS(started), fromMS(finished)
		items = append(items, a)
		ids = append(ids, rowID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(items) > f.Limit {
		items = items[:f.Limit]
		next = &PageKey{At: ms(items[f.Limit-1].StartedAt), ID: ids[f.Limit-1]}
	}
	return items, next, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// IdempotentResponse — сохранённый ответ операции с ключом идемпотентности.
type IdempotentResponse struct {
	Status int
	Body   []byte
}

// FindIdempotent возвращает сохранённый ответ caller/key; ok=false — ключа нет
// или он истёк. Истёкшие ключи удаляются здесь же.
func (s *Store) FindIdempotent(ctx context.Context, caller, key string) (resp IdempotentResponse, ok bool, err error) {
	now := s.now().UTC().Format(keyTimeLayout)
	if _, err := s.db.ExecContext(ctx, "DELETE FROM idempotency_keys WHERE expires_at < ?", now); err != nil {
		return IdempotentResponse{}, false, err
	}
	err = s.db.QueryRowContext(ctx,
		"SELECT response_status, response_body FROM idempotency_keys WHERE caller = ? AND idem_key = ?",
		caller, key).Scan(&resp.Status, &resp.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return IdempotentResponse{}, false, nil
	}
	if err != nil {
		return IdempotentResponse{}, false, err
	}
	return resp, true, nil
}

// SaveIdempotent сохраняет ответ caller/key на срок ttl.
func (s *Store) SaveIdempotent(ctx context.Context, caller, key string, r IdempotentResponse, ttl time.Duration) error {
	now := s.now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO idempotency_keys
		(caller, idem_key, response_status, response_body, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(caller, idem_key) DO NOTHING`,
		caller, key, r.Status, r.Body, now.Format(keyTimeLayout), now.Add(ttl).Format(keyTimeLayout))
	return err
}

// keyTimeLayout — время в idempotency_keys: RFC 3339 UTC с фиксированной длиной
// (строки сравниваются в SQL как текст).
const keyTimeLayout = "2006-01-02T15:04:05.000Z"
