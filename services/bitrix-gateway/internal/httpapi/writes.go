package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

// storedProblem — тело сохранённого неуспешного ответа (только код и detail, без ПДн).
type storedProblem struct {
	Code   problem.Code `json:"code"`
	Detail string       `json:"detail,omitempty"`
}

// idempotent выполняет запись run под ключом идемпотентности key:
//   - новый ключ — run, ответ (2xx или 504) сохраняется, иначе ключ освобождается;
//   - повтор с тем же ключом и телом — сохранённый ответ без обращения к порталу;
//   - тот же ключ с другим телом или пока первая попытка выполняется — 409.
//
// Запись доводится до конца, даже если вызывающий отключился: контекст run не
// отменяется вместе с запросом (иначе исход стал бы неизвестным).
func (s *Server) idempotent(ctx context.Context, op domain.Operation, key, target string, body any,
	run func(ctx context.Context) (jsonResponse, error)) (jsonResponse, error) {
	if !domain.ValidIdempotencyKey(key) {
		return jsonResponse{}, invalid("Idempotency-Key: ожидается <caller>:<entity>:<id>:<action>[:<attempt>]")
	}
	caller, _ := bearer.CallerFromContext(ctx)
	raw, err := json.Marshal(body)
	if err != nil {
		return jsonResponse{}, err
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.WriteTimeout)
	defer cancel()
	b, err := s.o.Store.Begin(wctx, caller, key, domain.RequestHash(op, target, raw), s.o.IdempotencyTTL)
	if err != nil {
		return jsonResponse{}, err
	}
	switch b.State {
	case store.BeginConflict:
		return jsonResponse{}, &conflictError{detail: b.Conflict}
	case store.BeginReplay:
		s.o.Metrics.Inc(metricReplays, string(op))
		if b.Response.Status >= 400 {
			var p storedProblem
			_ = json.Unmarshal(b.Response.Body, &p)
			return jsonResponse{}, &replayedError{status: b.Response.Status, code: p.Code, detail: p.Detail}
		}
		return jsonResponse{status: b.Response.Status, body: b.Response.Body}, nil
	}

	resp, runErr := run(wctx)
	result := store.Response{Status: resp.status, Body: resp.body}
	if runErr != nil {
		sp := classify(runErr)
		result.Status = sp.status
		result.Body, _ = json.Marshal(storedProblem{Code: sp.code, Detail: sp.detail})
	}
	if !domain.IsStorableResult(result.Status) {
		if err := s.o.Store.Release(wctx, caller, key); err != nil {
			s.log.ErrorContext(ctx, "ключ идемпотентности не освобождён", "operation", string(op), "err", err.Error())
		}
		return jsonResponse{}, runErr
	}
	if err := s.o.Store.Finish(wctx, caller, key, result, s.o.IdempotencyTTL); err != nil {
		// Запись в портале уже выполнена (или исход неизвестен): ответ отдаём, но
		// повтор с этим ключом увидит 409, а не выполнит запись второй раз.
		s.log.ErrorContext(ctx, "ответ записи не сохранён под ключом идемпотентности",
			"operation", string(op), "err", err.Error())
	}
	if runErr == nil {
		s.log.InfoContext(ctx, "запись выполнена", "operation", string(op), "target", target, "caller", caller)
	}
	return resp, runErr
}

// writeDeal читает сделку и проверяет запись в неё: воронка, режим записи,
// реестр тестовых объектов (сделка и, для письма, получатель).
func (s *Server) writeDeal(ctx context.Context, dealID, contactID int64) (bitrix.Deal, error) {
	if err := policy(ctx).AllowDeal(dealID); err != nil {
		return bitrix.Deal{}, err
	}
	d, err := s.dealFor(ctx, dealID)
	if err != nil {
		return bitrix.Deal{}, err
	}
	t := domain.WriteTarget{DealID: dealID, CategoryID: d.CategoryID, ContactID: contactID}
	if t.IsTestDeal, err = s.o.Store.IsTestObject(ctx, store.KindDeal, dealID); err != nil {
		return bitrix.Deal{}, err
	}
	if contactID > 0 {
		if t.IsTestContact, err = s.o.Store.IsTestObject(ctx, store.KindContact, contactID); err != nil {
			return bitrix.Deal{}, err
		}
	}
	return d, policy(ctx).AllowWrite(t)
}

func checkText(name string, s string, minLen, maxLen int) error {
	n := utf8.RuneCountInString(s)
	if n < minLen || n > maxLen {
		return invalid(fmt.Sprintf("%s: ожидается от %d до %d символов", name, minLen, maxLen))
	}
	return nil
}

func dealTarget(id int64) string { return "deal:" + itoa(id) }

// UpdateDealStage переводит сделку на стадию. После неоднозначного исхода —
// чтение фактической стадии: совпала — успех, нет — 504 outcome_unknown.
func (s *Server) UpdateDealStage(ctx context.Context, req gen.UpdateDealStageRequestObject) (gen.UpdateDealStageResponseObject, error) {
	if req.Body == nil {
		return nil, invalid("нет тела запроса")
	}
	target := req.Body.StageId
	if err := checkStage("stage_id", target); err != nil {
		return nil, err
	}
	if err := policy(ctx).AllowTargetStage(target); err != nil {
		return nil, err
	}
	if err := policy(ctx).AllowDeal(req.DealId); err != nil {
		return nil, err // белый список — до ключа идемпотентности и без обращения к порталу
	}
	return s.idempotent(ctx, domain.OpUpdateDealStage, req.Params.IdempotencyKey, dealTarget(req.DealId), req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			d, err := s.writeDeal(ctx, req.DealId, 0)
			if err != nil {
				return jsonResponse{}, err
			}
			result := gen.StageUpdateResult{DealId: d.ID, StageId: target}
			if d.StageID == target {
				return ok(result)
			}
			err = s.o.Portal.UpdateStage(ctx, d.ID, target)
			if errors.Is(err, bitrix.ErrOutcomeUnknown) {
				if after, rerr := s.o.Portal.GetDeal(ctx, d.ID); rerr == nil && after.StageID == target {
					result.VerifiedAfterError = true
					return ok(result)
				}
			}
			if err != nil {
				return jsonResponse{}, err
			}
			return ok(result)
		})
}

// CreateDealComment пишет комментарий в таймлайн сделки.
func (s *Server) CreateDealComment(ctx context.Context, req gen.CreateDealCommentRequestObject) (gen.CreateDealCommentResponseObject, error) {
	if req.Body == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := checkText("text", req.Body.Text, 1, 20000); err != nil {
		return nil, err
	}
	if err := policy(ctx).AllowDeal(req.DealId); err != nil {
		return nil, err // белый список — до ключа идемпотентности и без обращения к порталу
	}
	return s.idempotent(ctx, domain.OpCreateDealComment, req.Params.IdempotencyKey, dealTarget(req.DealId), req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			d, err := s.writeDeal(ctx, req.DealId, 0)
			if err != nil {
				return jsonResponse{}, err
			}
			id, err := s.o.Portal.AddTimelineComment(ctx, d.ID, req.Body.Text)
			if err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusCreated, gen.TimelineComment{TimelineCommentId: id, DealId: d.ID})
		})
}

// SendDealEmail отправляет письмо контакту сделки. Отправитель и ответственный —
// из политики вызывающего; адрес — один из email этого контакта.
func (s *Server) SendDealEmail(ctx context.Context, req gen.SendDealEmailRequestObject) (gen.SendDealEmailResponseObject, error) {
	m := req.Body
	if m == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := checkID("contact_id", m.ContactId); err != nil {
		return nil, err
	}
	if err := checkText("subject", m.Subject, 1, 255); err != nil {
		return nil, err
	}
	if err := checkText("html", m.Html, 1, 100000); err != nil {
		return nil, err
	}
	to := strings.TrimSpace(string(m.To))
	if strings.Count(to, "@") != 1 || strings.ContainsAny(to, " \t,;<>") {
		return nil, invalid("to: ожидается один адрес")
	}
	if err := policy(ctx).AllowDeal(req.DealId); err != nil {
		return nil, err // белый список — до ключа идемпотентности и без обращения к порталу
	}
	return s.idempotent(ctx, domain.OpSendDealEmail, req.Params.IdempotencyKey, dealTarget(req.DealId), m,
		func(ctx context.Context) (jsonResponse, error) {
			d, err := s.writeDeal(ctx, req.DealId, m.ContactId)
			if err != nil {
				return jsonResponse{}, err
			}
			if err := s.checkRecipient(ctx, d, m.ContactId, to); err != nil {
				return jsonResponse{}, err
			}
			sender := policy(ctx).Email()
			id, err := s.o.Portal.SendEmail(ctx, bitrix.EmailSpec{
				DealID: d.ID, ContactID: m.ContactId, ResponsibleID: sender.ResponsibleID,
				To: to, From: sender.From(), Subject: m.Subject, HTML: m.Html,
			})
			if err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusCreated, gen.EmailSent{ActivityId: id, DealId: d.ID})
		})
}

// checkRecipient — получатель письма: контакт этой сделки, адрес — один из его email.
func (s *Server) checkRecipient(ctx context.Context, d bitrix.Deal, contactID int64, to string) error {
	inDeal := false
	for _, id := range d.ContactIDs {
		inDeal = inDeal || id == contactID
	}
	if !inDeal {
		return &domain.GuardError{Reason: fmt.Sprintf("контакт %d не привязан к сделке %d", contactID, d.ID)}
	}
	c, err := s.contact(ctx, contactID)
	if err != nil {
		return err
	}
	for _, e := range c.Emails {
		if strings.EqualFold(strings.TrimSpace(e.Value), to) {
			return nil
		}
	}
	return &domain.GuardError{Reason: fmt.Sprintf("адрес получателя — не email контакта %d", contactID)}
}

// CreateDealTodo ставит дело в сделке.
func (s *Server) CreateDealTodo(ctx context.Context, req gen.CreateDealTodoRequestObject) (gen.CreateDealTodoResponseObject, error) {
	t := req.Body
	if t == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := checkText("title", t.Title, 1, 255); err != nil {
		return nil, err
	}
	description := ""
	if t.Description != nil {
		description = *t.Description
	}
	if err := checkText("description", description, 0, 20000); err != nil {
		return nil, err
	}
	if t.Deadline.IsZero() {
		return nil, invalid("deadline: обязательное поле")
	}
	var assignee int64
	if t.AssigneeId != nil {
		if err := checkID("assignee_id", *t.AssigneeId); err != nil {
			return nil, err
		}
		assignee = *t.AssigneeId
	}
	if err := policy(ctx).AllowDeal(req.DealId); err != nil {
		return nil, err // белый список — до ключа идемпотентности и без обращения к порталу
	}
	return s.idempotent(ctx, domain.OpCreateDealTodo, req.Params.IdempotencyKey, dealTarget(req.DealId), t,
		func(ctx context.Context) (jsonResponse, error) {
			d, err := s.writeDeal(ctx, req.DealId, 0)
			if err != nil {
				return jsonResponse{}, err
			}
			id, err := s.o.Portal.CreateTodo(ctx, bitrix.TodoSpec{
				DealID: d.ID, ResponsibleID: policy(ctx).TodoAssignee(assignee),
				Title: t.Title, Description: description, Deadline: t.Deadline,
			})
			if err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusCreated, gen.Todo{TodoId: id, DealId: d.ID})
		})
}

// CompleteDealTodo закрывает дело сделки. После неоднозначного исхода — чтение
// дела: закрыто — успех, иначе 504 outcome_unknown.
func (s *Server) CompleteDealTodo(ctx context.Context, req gen.CompleteDealTodoRequestObject) (gen.CompleteDealTodoResponseObject, error) {
	if err := checkID("todo_id", req.TodoId); err != nil {
		return nil, err
	}
	target := dealTarget(req.DealId) + ":todo:" + itoa(req.TodoId)
	if err := policy(ctx).AllowDeal(req.DealId); err != nil {
		return nil, err // белый список — до ключа идемпотентности и без обращения к порталу
	}
	return s.idempotent(ctx, domain.OpCompleteDealTodo, req.Params.IdempotencyKey, target, nil,
		func(ctx context.Context) (jsonResponse, error) {
			d, err := s.writeDeal(ctx, req.DealId, 0)
			if err != nil {
				return jsonResponse{}, err
			}
			a, err := s.dealTodo(ctx, d.ID, req.TodoId)
			if err != nil {
				return jsonResponse{}, err
			}
			done := gen.Todo{TodoId: a.ID, DealId: d.ID, Completed: true}
			if a.Completed {
				return ok(done)
			}
			err = s.o.Portal.CompleteActivity(ctx, a.ID)
			if errors.Is(err, bitrix.ErrOutcomeUnknown) {
				if after, rerr := s.o.Portal.GetActivity(ctx, a.ID); rerr == nil && after.Completed {
					return ok(done)
				}
			}
			if err != nil {
				return jsonResponse{}, err
			}
			return ok(done)
		})
}

// dealTodo — дело todoID, принадлежащее сделке dealID.
func (s *Server) dealTodo(ctx context.Context, dealID, todoID int64) (bitrix.Activity, error) {
	missing := notFound("todo", "Дело не найдено", fmt.Sprintf("в сделке %d нет дела %d", dealID, todoID))
	a, err := s.o.Portal.GetActivity(ctx, todoID)
	if errors.Is(err, bitrix.ErrNotFound) {
		return bitrix.Activity{}, missing
	}
	if err != nil {
		return bitrix.Activity{}, err
	}
	if a.OwnerTypeID != bitrix.EntityTypeDeal || a.OwnerID != dealID {
		return bitrix.Activity{}, missing
	}
	return a, nil
}
