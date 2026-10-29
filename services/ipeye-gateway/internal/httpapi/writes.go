package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
	"bitrix-auto/services/ipeye-gateway/internal/store"
)

// storedProblem — тело сохранённого неуспешного ответа (только код и detail, без ПДн).
type storedProblem struct {
	Code   problem.Code `json:"code"`
	Detail string       `json:"detail,omitempty"`
}

// idempotent выполняет изменение run под ключом идемпотентности key:
//   - новый ключ — run, ответ (2xx или 504) сохраняется, иначе ключ освобождается;
//   - повтор с тем же ключом и телом — сохранённый ответ без обращения к IPEYE;
//   - тот же ключ с другим телом или пока первая попытка выполняется — 409.
//
// Изменение доводится до конца, даже если вызывающий отключился: контекст run не
// отменяется вместе с запросом (иначе исход стал бы неизвестным). После
// изменения кэш снимка сбрасывается.
func (s *Server) idempotent(ctx context.Context, op domain.Operation, key, login string, body any,
	run func(ctx context.Context) (jsonResponse, error)) (jsonResponse, error) {
	if !domain.ValidIdempotencyKey(key) {
		return jsonResponse{}, &domain.FieldError{Field: "Idempotency-Key", Reason: "ожидается <caller>:<entity>:<id>:<action>[:<attempt>]"}
	}
	caller, _ := bearer.CallerFromContext(ctx)
	raw, err := json.Marshal(body)
	if err != nil {
		return jsonResponse{}, err
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.WriteTimeout)
	defer cancel()
	b, err := s.o.Store.Begin(wctx, caller, key, domain.RequestFingerprint(s.o.FingerprintSecret, op, login, raw), s.o.IdempotencyTTL)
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
	runErr = settle(runErr)
	s.o.Snapshots.Invalidate()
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
		// Изменение уже выполнено (или исход неизвестен): ответ отдаём, но повтор с
		// этим ключом увидит 409, а не выполнит изменение второй раз.
		s.log.ErrorContext(ctx, "ответ изменения не сохранён под ключом идемпотентности",
			"operation", string(op), "err", err.Error())
	}
	if runErr == nil {
		s.log.InfoContext(ctx, "изменение выполнено", "operation", string(op), "login", s.shownLogin(login), "caller", caller)
	}
	return resp, runErr
}

// shownLogin — логин для журнала: тестовый — полностью, остальные — маской.
func (s *Server) shownLogin(login string) string {
	if s.o.Guard.IsTestLogin(login) {
		return login
	}
	return ipeye.MaskLogin(login)
}

// CreatePseudoUser создаёт псевдопользователя через веб-ЛК: «эфир и архив» на
// камеры devcodes, без специальных прав; логин уже есть — 200 без изменений.
func (s *Server) CreatePseudoUser(ctx context.Context, req gen.CreatePseudoUserRequestObject) (gen.CreatePseudoUserResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	for _, err := range []error{domain.CheckLogin("login", b.Login), domain.CheckPassword(b.Password),
		domain.CheckDevcodes(b.Devcodes), domain.CheckComment(b.Comment), domain.CheckUserGroup(b.UserGroupId)} {
		if err != nil {
			return nil, err
		}
	}
	if err := s.o.Guard.AllowWrite(b.Login); err != nil {
		return nil, err
	}
	nu := ipeye.NewUser{Login: b.Login, Password: *b.Password, Devcodes: b.Devcodes}
	if b.Comment != nil {
		nu.Comment = *b.Comment
	}
	if b.UserGroupId != nil {
		nu.GroupID = *b.UserGroupId
	}
	return s.idempotent(ctx, domain.OpCreatePseudoUser, req.Params.IdempotencyKey, b.Login, b,
		func(ctx context.Context) (jsonResponse, error) {
			release, err := s.o.Gate.Acquire(ctx)
			if err != nil {
				return jsonResponse{}, err
			}
			defer release()
			id, created, err := s.o.LK.Create(ctx, nu)
			if err != nil {
				return jsonResponse{}, err
			}
			status := http.StatusOK
			if created {
				status = http.StatusCreated
			}
			return newJSON(status, gen.PseudoUserCreated{PseudoUserId: id, Login: b.Login, Created: created})
		})
}

// GrantPseudoUserWatch добавляет права «эфир и архив» на камеры через веб-ЛК и
// возвращает права после изменения.
func (s *Server) GrantPseudoUserWatch(ctx context.Context, req gen.GrantPseudoUserWatchRequestObject) (gen.GrantPseudoUserWatchResponseObject, error) {
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if err := domain.CheckLogin("login", req.Login); err != nil {
		return nil, err
	}
	if err := domain.CheckDevcodes(req.Body.Devcodes); err != nil {
		return nil, err
	}
	if err := s.o.Guard.AllowWrite(req.Login); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpGrantPseudoUserWatch, req.Params.IdempotencyKey, req.Login, req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			if err := s.grant(ctx, req.Login, req.Body.Devcodes); err != nil {
				return jsonResponse{}, err
			}
			a, err := s.access(ctx, req.Login)
			if err != nil {
				// Права выданы, а прочитать результат не удалось: вызывающий сверит сам.
				return jsonResponse{}, &outcomeError{err: err,
					detail: "права выданы, но прочитать их после изменения не удалось: сверьте GET /v1/pseudo-users/{login}"}
			}
			return ok(a)
		})
}

func (s *Server) grant(ctx context.Context, login string, devcodes []string) error {
	release, err := s.o.Gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return s.o.LK.GrantWatch(ctx, login, devcodes)
}

// SetPseudoUserPassword меняет пароль через API (пользователя со специальными
// правами не меняет).
func (s *Server) SetPseudoUserPassword(ctx context.Context, req gen.SetPseudoUserPasswordRequestObject) (gen.SetPseudoUserPasswordResponseObject, error) {
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if err := domain.CheckLogin("login", req.Login); err != nil {
		return nil, err
	}
	if err := domain.CheckPassword(req.Body.Password); err != nil {
		return nil, err
	}
	if err := s.o.Guard.AllowWrite(req.Login); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpSetPseudoUserPassword, req.Params.IdempotencyKey, req.Login, req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			if err := s.checkNotSpecial(ctx, req.Login); err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.API.ChangePassword(ctx, req.Login, *req.Body.Password); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusNoContent, nil)
		})
}

// DeletePseudoUser удаляет псевдопользователя через API (пользователя со
// специальными правами не удаляет).
func (s *Server) DeletePseudoUser(ctx context.Context, req gen.DeletePseudoUserRequestObject) (gen.DeletePseudoUserResponseObject, error) {
	if err := domain.CheckLogin("login", req.Login); err != nil {
		return nil, err
	}
	if err := s.o.Guard.AllowWrite(req.Login); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpDeletePseudoUser, req.Params.IdempotencyKey, req.Login, struct{}{},
		func(ctx context.Context) (jsonResponse, error) {
			if err := s.checkNotSpecial(ctx, req.Login); err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.API.DeletePseudoUser(ctx, req.Login); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusNoContent, nil)
		})
}

// checkNotSpecial — перед изменением через API: у пользователя (по списку
// веб-ЛК) нет специальных прав. Нет в списке — 404.
func (s *Server) checkNotSpecial(ctx context.Context, login string) error {
	release, err := s.o.Gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	u, found, err := s.o.LK.FindUser(ctx, login)
	switch {
	case err != nil:
		return markNotApplied(err)
	case !found:
		return &notFoundError{detail: "псевдопользователя с таким логином нет в ЛК"}
	case u.Special.Any():
		return &domain.GuardError{Reason: "у псевдопользователя специальные права — шлюз его не меняет"}
	}
	return nil
}

// markNotApplied — ошибка чтения до изменения: изменение точно не выполнено.
func markNotApplied(err error) error {
	var e *ipeye.Error
	if errors.As(err, &e) {
		c := *e
		c.NotApplied = true
		return &c
	}
	return err
}
