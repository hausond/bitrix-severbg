package httpapi

import (
	"context"
	"errors"

	"bitrix-auto/libs/go/problem"
	"bitrix-auto/services/max-gateway/internal/alerts"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/store"
)

// RunCheck — внеочередной цикл проверки. Цикл синхронный: вызывающий получает
// итог. Второй одновременный запуск отклоняется (409 conflict), чтобы панели не
// опрашивались дважды и не мешали друг другу.
func (s *Server) RunCheck(ctx context.Context, _ gen.RunCheckRequestObject) (gen.RunCheckResponseObject, error) {
	rec, err := s.o.Engine.Run(ctx)
	switch {
	case errors.Is(err, alerts.ErrBusy):
		p := problemBody(ctx, 409, problem.CodeConflict, "Конфликт состояния", "цикл проверки уже выполняется")
		return gen.RunCheck409ApplicationProblemPlusJSONResponse{
			ConflictApplicationProblemPlusJSONResponse: gen.ConflictApplicationProblemPlusJSONResponse(p),
		}, nil
	case err != nil:
		// Итог цикла с ошибкой сохранён движком; наружу — по общему правилу
		// классификации ошибок.
		return nil, err
	}
	return ok(toCycleResult(rec, false))
}

// GetLastCheck — итог последнего цикла. Циклов ещё не было (ok=false) — пустой
// объект, а не 404: отсутствие данных это нормальное стартовое состояние.
func (s *Server) GetLastCheck(ctx context.Context, _ gen.GetLastCheckRequestObject) (gen.GetLastCheckResponseObject, error) {
	rec, found, running := s.o.Engine.Last(ctx)
	if !found {
		// Важно не терять признак «цикл идёт»: панель управления показывает ход
		// первого цикла ещё до его завершения.
		return ok(gen.CycleResult{Running: &running})
	}
	return ok(toCycleResult(rec, running))
}

// toCycleResult переводит итог цикла в тип контракта.
func toCycleResult(rec store.RunRecord, running bool) gen.CycleResult {
	out := gen.CycleResult{
		Total:   &rec.Total,
		Up:      &rec.Up,
		Down:    &rec.Down,
		Events:  &rec.Events,
		Sent:    &rec.Sent,
		Running: &running,
	}
	if !rec.StartedAt.IsZero() {
		out.StartedAt = &rec.StartedAt
	}
	if !rec.FinishedAt.IsZero() {
		out.FinishedAt = &rec.FinishedAt
	}
	if rec.Error != "" {
		out.Error = &rec.Error
	}
	return out
}
