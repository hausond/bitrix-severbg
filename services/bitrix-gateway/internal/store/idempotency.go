package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Исход начала операции с ключом идемпотентности.
type BeginState int

// Состояния ключа при начале операции.
const (
	// BeginNew — ключ новый (или прежний истёк): операцию нужно выполнить.
	BeginNew BeginState = iota + 1
	// BeginReplay — операция уже выполнена: вернуть сохранённый ответ.
	BeginReplay
	// BeginConflict — ключ занят другим телом или первая попытка ещё выполняется.
	BeginConflict
)

// Begin — результат Store.Begin.
type Begin struct {
	State BeginState
	// Conflict — причина для BeginConflict (без ПДн).
	Conflict string
	// Response — сохранённый ответ для BeginReplay.
	Response Response
}

// Response — сохранённый ответ операции.
type Response struct {
	Status int
	Body   []byte
}

// Begin занимает ключ caller/key для запроса с отпечатком hash на срок ttl.
// Истёкшие ключи удаляются здесь же.
func (s *Store) Begin(ctx context.Context, caller, key, hash string, ttl time.Duration) (Begin, error) {
	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Begin{}, fmt.Errorf("ключ идемпотентности: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM idempotency_keys WHERE expires_at < ?", formatTime(now)); err != nil {
		return Begin{}, fmt.Errorf("ключ идемпотентности: очистка: %w", err)
	}
	var (
		storedHash, status string
		respStatus         int
		respBody           []byte
	)
	err = tx.QueryRowContext(ctx,
		"SELECT request_hash, status, response_status, response_body FROM idempotency_keys WHERE caller = ? AND idem_key = ?",
		caller, key).Scan(&storedHash, &status, &respStatus, &respBody)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
			(caller, idem_key, request_hash, status, created_at, updated_at, expires_at)
			VALUES (?, ?, ?, 'in_progress', ?, ?, ?)`,
			caller, key, hash, formatTime(now), formatTime(now), formatTime(now.Add(ttl)))
		if err != nil {
			return Begin{}, fmt.Errorf("ключ идемпотентности: запись: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return Begin{}, fmt.Errorf("ключ идемпотентности: %w", err)
		}
		return Begin{State: BeginNew}, nil
	case err != nil:
		return Begin{}, fmt.Errorf("ключ идемпотентности: чтение: %w", err)
	}
	switch {
	case storedHash != hash:
		return Begin{State: BeginConflict, Conflict: "ключ идемпотентности использован с другим телом запроса"}, nil
	case status == "in_progress":
		return Begin{State: BeginConflict, Conflict: "первая попытка с этим ключом ещё выполняется или прервалась"}, nil
	}
	return Begin{State: BeginReplay, Response: Response{Status: respStatus, Body: respBody}}, nil
}

// Finish сохраняет ответ операции под ключом; срок хранения отсчитывается заново.
func (s *Store) Finish(ctx context.Context, caller, key string, r Response, ttl time.Duration) error {
	now := s.now().UTC()
	res, err := s.db.ExecContext(ctx, `UPDATE idempotency_keys
		SET status = 'done', response_status = ?, response_body = ?, updated_at = ?, expires_at = ?
		WHERE caller = ? AND idem_key = ? AND status = 'in_progress'`,
		r.Status, r.Body, formatTime(now), formatTime(now.Add(ttl)), caller, key)
	if err != nil {
		return fmt.Errorf("ключ идемпотентности: сохранение ответа: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("ключ идемпотентности: ключ не занят этой операцией")
	}
	return nil
}

// Release освобождает ключ: операция точно не выполнена, повтор с тем же
// ключом выполнит её заново.
func (s *Store) Release(ctx context.Context, caller, key string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM idempotency_keys WHERE caller = ? AND idem_key = ? AND status = 'in_progress'", caller, key)
	if err != nil {
		return fmt.Errorf("ключ идемпотентности: освобождение: %w", err)
	}
	return nil
}
