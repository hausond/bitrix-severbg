package httpapi

import (
	"context"
	"errors"

	"bitrix-auto/services/ipeye-gateway/internal/domain"
	"bitrix-auto/services/ipeye-gateway/internal/httpapi/gen"
	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

// GetAccountBalance возвращает баланс учётной записи шлюза.
func (s *Server) GetAccountBalance(ctx context.Context, _ gen.GetAccountBalanceRequestObject) (gen.GetAccountBalanceResponseObject, error) {
	balance, err := s.o.API.GetAccountBalance(ctx)
	if err != nil {
		return nil, err
	}
	return ok(gen.AccountBalance{Amount: balance.Amount, ObservedAt: balance.ObservedAt})
}

// GetSnapshot — снимок ЛК из кэша или из API IPEYE (refresh=true — заново).
func (s *Server) GetSnapshot(ctx context.Context, req gen.GetSnapshotRequestObject) (gen.GetSnapshotResponseObject, error) {
	refresh := req.Params.Refresh != nil && *req.Params.Refresh
	snap, hit, err := s.o.Snapshots.Get(ctx, refresh)
	if err != nil {
		return nil, err
	}
	result := "miss"
	if hit {
		result = "hit"
	}
	s.o.Metrics.Inc(metricSnapshot, result)
	return ok(toSnapshot(snap))
}

// GetPseudoUser — права псевдопользователя по камерам (API), группа и
// специальные права (веб-ЛК).
func (s *Server) GetPseudoUser(ctx context.Context, req gen.GetPseudoUserRequestObject) (gen.GetPseudoUserResponseObject, error) {
	if err := domain.CheckLogin("login", req.Login); err != nil {
		return nil, err
	}
	a, err := s.access(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	return ok(a)
}

// access читает права псевдопользователя: камеры — по API, группу и
// специальные права — по списку веб-ЛК (под очередью).
func (s *Server) access(ctx context.Context, login string) (gen.PseudoUserAccess, error) {
	a, err := s.o.API.GetPseudoUserAccess(ctx, login)
	if err != nil {
		return gen.PseudoUserAccess{}, err
	}
	u, err := s.findLK(ctx, a.User.Login)
	if err != nil {
		return gen.PseudoUserAccess{}, err
	}
	return toAccess(a, u), nil
}

// errLKMissing — псевдопользователь есть в API, но не в списке веб-ЛК.
func errLKMissing() error {
	return &ipeye.Error{Op: "список псевдопользователей веб-ЛК", Kind: ipeye.KindUnexpectedResponse,
		Err: errors.New("псевдопользователь есть в API, но не в списке веб-ЛК")}
}

// findLK — псевдопользователь по списку веб-ЛК (под очередью к веб-ЛК).
func (s *Server) findLK(ctx context.Context, login string) (ipeye.LKUser, error) {
	release, err := s.o.Gate.Acquire(ctx)
	if err != nil {
		return ipeye.LKUser{}, err
	}
	defer release()
	u, found, err := s.o.LK.FindUser(ctx, login)
	switch {
	case err != nil:
		return ipeye.LKUser{}, err
	case !found:
		return ipeye.LKUser{}, errLKMissing()
	}
	return u, nil
}
