package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/store"
)

// storedProblem — тело сохранённого неуспешного ответа (только код и detail).
type storedProblem struct {
	Code   problem.Code `json:"code"`
	Detail string       `json:"detail,omitempty"`
}

// mutation — описание изменения для idempotent: эндпоинт, объект (id из пути),
// тело (для отпечатка) и шаблон записи аудита.
type mutation struct {
	op     domain.Operation
	key    string
	target string
	body   any
	audit  domain.AuditRecord
	// timeout — свой срок изменения вместо WriteTimeout (0 — общий): остановка службы идёт дольше обычной записи.
	timeout time.Duration
}

// idempotent выполняет изменение run под ключом идемпотентности:
//   - новый ключ — run, успешный ответ сохраняется, при ошибке ключ освобождается;
//   - повтор с тем же ключом и телом — сохранённый ответ, действие не выполняется;
//   - тот же ключ с другим телом или пока первая попытка выполняется — 409.
//
// Изменение доводится до конца, даже если вызывающий отключился: контекст run не
// отменяется вместе с запросом. Успех run пишет в аудит сам (в одной транзакции с
// изменением); отказ после начала операции (нет машины, занятый IP) idempotent
// фиксирует в аудите отдельной записью с результатом error.
func (s *Server) idempotent(ctx context.Context, m mutation,
	run func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error)) (jsonResponse, error) {
	if !domain.ValidIdempotencyKey(m.key) {
		return jsonResponse{}, &domain.FieldError{Field: "Idempotency-Key", Reason: "ожидается <caller>:<entity>:<id>:<action>[:<attempt>]"}
	}
	caller, _ := bearer.CallerFromContext(ctx)
	raw, err := json.Marshal(m.body)
	if err != nil {
		return jsonResponse{}, err
	}
	timeout := s.o.WriteTimeout
	if m.timeout > 0 {
		timeout = m.timeout
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	b, err := s.o.Store.Begin(wctx, caller, m.key, domain.RequestFingerprint(m.op, m.target, raw), s.o.IdempotencyTTL)
	if err != nil {
		return jsonResponse{}, err
	}
	switch b.State {
	case store.BeginConflict:
		return jsonResponse{}, &conflictError{detail: b.Conflict}
	case store.BeginReplay:
		s.o.Metrics.Inc(metricReplays, string(m.op))
		if b.Response.Status >= 400 {
			var p storedProblem
			_ = json.Unmarshal(b.Response.Body, &p)
			return jsonResponse{}, &replayedError{status: b.Response.Status, code: p.Code, detail: p.Detail}
		}
		return jsonResponse{status: b.Response.Status, body: b.Response.Body}, nil
	}

	rec := m.audit
	rec.Caller, rec.RequestID = caller, reqid.FromContext(ctx)
	resp, runErr := run(wctx, rec)
	if runErr != nil {
		s.failed(wctx, caller, m.key, rec, runErr)
		return jsonResponse{}, runErr
	}
	if err := s.o.Store.Finish(wctx, caller, m.key, store.Response{Status: resp.status, Body: resp.body}, s.o.IdempotencyTTL); err != nil {
		// Изменение уже выполнено: ответ отдаём, но повтор с этим ключом увидит 409,
		// а не выполнит изменение второй раз.
		s.log.ErrorContext(ctx, "ответ изменения не сохранён под ключом идемпотентности",
			"operation", string(m.op), "err", err.Error())
	}
	s.log.InfoContext(ctx, "изменение выполнено", "operation", string(m.op), "actor", rec.Actor, "caller", caller)
	return resp, nil
}

// failed обрабатывает отказ изменения. Исход известен — ключ освобождается (повтор
// выполнит изменение заново). Исход неизвестен (команда отправлена на машину, ответа
// нет) — ключ сохраняется вместе с ответом 504: повтор с тем же ключом вернёт тот же
// ответ, а не выполнит запись вслепую (стандарт §4.3).
func (s *Server) failed(ctx context.Context, caller, key string, rec domain.AuditRecord, runErr error) {
	var unknown *remote.OutcomeUnknownError
	if errors.As(runErr, &unknown) {
		sp := classify(runErr)
		body, _ := json.Marshal(storedProblem{Code: sp.code, Detail: sp.detail})
		if err := s.o.Store.Finish(ctx, caller, key, store.Response{Status: sp.status, Body: body}, s.o.IdempotencyTTL); err != nil {
			s.log.ErrorContext(ctx, "ответ outcome_unknown не сохранён под ключом идемпотентности", "err", err.Error())
		}
	} else if err := s.o.Store.Release(ctx, caller, key); err != nil {
		s.log.ErrorContext(ctx, "ключ идемпотентности не освобождён", "err", err.Error())
	}
	var audited *remote.AuditedError
	if errors.As(runErr, &audited) {
		return // сервис записал результат в аудит сам
	}
	sp := classify(runErr)
	if sp.status == 500 {
		return
	}
	rec.Result, rec.Detail = domain.ResultError, string(sp.code)
	if sp.status == http.StatusForbidden {
		rec.Result = domain.ResultDenied
	}
	if err := s.o.Store.AppendAudit(ctx, rec, s.o.Now()); err != nil {
		s.log.ErrorContext(ctx, "отказ не записан в аудит", "err", err.Error())
	}
}
