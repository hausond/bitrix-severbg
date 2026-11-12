package routers

import (
	"context"
	"errors"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/store"
)

// authFailedLimit — после стольких ошибок входа подряд пачка останавливается: остальным роутерам ничего не
// отправляется (одинаковый неверный пароль на нескольких роутерах — признак общей ошибки).
const authFailedLimit = 2

// StopAuthFailedTwice — причина остановки пачки.
const StopAuthFailedTwice = "auth_failed_twice"

// BatchStatus — состояние последней пачки.
type BatchStatus struct {
	Running       bool
	Total         int
	Checked       int
	OK            int
	Failed        int
	Skipped       int
	StoppedReason string
	StartedAt     *time.Time
	FinishedAt    *time.Time
}

// BatchAccepted — итог приёма пачки: сколько роутеров будет проверено и сколько пропущено сразу.
type BatchAccepted struct {
	Accepted          int
	SkippedPaused     int
	SkippedNoPassword int
	SkippedTooSoon    int
}

// BatchStatus возвращает состояние последней пачки (с запуска сервиса пачек не было — нули).
func (s *Service) BatchStatus() BatchStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.batch
}

// StartBatch принимает пачку проверок и запускает её в фоне: роутеры проверяются по одному, по порядку. Роутеры в
// паузе, без пароля и опрошенные слишком недавно пропускаются сразу. Пока пачка идёт — ErrBatchRunning. Неизвестный id —
// store.ErrRouterNotFound (пачка не запускается). ids уже проверены вызывающим (до 50, без повторов).
func (s *Service) StartBatch(ctx context.Context, who Who, ids []string) (BatchAccepted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.batch.Running {
		return BatchAccepted{}, ErrBatchRunning
	}
	now := s.o.Now()
	var (
		acc    BatchAccepted
		queued []string
	)
	for _, id := range ids {
		r, err := s.o.Store.GetRouter(ctx, id)
		if err != nil {
			return BatchAccepted{}, err
		}
		switch {
		case r.State == domain.RouterNoPass || !r.PasswordSet:
			acc.SkippedNoPassword++
		case r.State == domain.RouterPaused:
			acc.SkippedPaused++
		case r.LastAttemptAt != nil && now.Sub(*r.LastAttemptAt) < s.o.MinInterval:
			acc.SkippedTooSoon++
		default:
			queued = append(queued, id)
		}
	}
	acc.Accepted = len(queued)
	started := now
	s.batch = BatchStatus{Running: true, Total: len(queued), StartedAt: &started}
	s.wg.Add(1)
	go s.runBatch(who, queued)
	return acc, nil
}

func (s *Service) runBatch(who Who, ids []string) {
	defer s.wg.Done()
	authFailed := 0
	stopped := ""
	for i, id := range ids {
		if s.ctx.Err() != nil {
			s.update(func(b *BatchStatus) { b.Skipped += len(ids) - i })
			break
		}
		res, err := s.Check(s.ctx, who, id)
		var timeout *TimeoutError
		var secrets *SecretsError
		switch {
		case err == nil, errors.As(err, &timeout):
			failed := !res.Outcome.OK
			s.update(func(b *BatchStatus) {
				b.Checked++
				if failed {
					b.Failed++
				} else {
					b.OK++
				}
			})
			if res.Outcome.ErrorCode == domain.RouterErrAuthFailed {
				authFailed++
			} else {
				authFailed = 0
			}
		case errors.As(err, &secrets):
			s.update(func(b *BatchStatus) { b.Failed++ })
		default:
			// Отказ до подключения (пауза, нет пароля, слишком рано, занят, удалён): ничего не отправлялось.
			s.update(func(b *BatchStatus) { b.Skipped++ })
			if !errors.Is(err, ErrPaused) && !errors.Is(err, ErrNoPassword) && !errors.Is(err, ErrCheckInProgress) &&
				!errors.Is(err, store.ErrRouterNotFound) {
				var soon *TooSoonError
				if !errors.As(err, &soon) {
					s.o.Logger.Warn("проверка роутера в пачке не выполнена", "router_id", id, "err", err.Error())
				}
			}
		}
		if authFailed >= authFailedLimit {
			stopped = StopAuthFailedTwice
			rest := len(ids) - i - 1
			s.update(func(b *BatchStatus) { b.Skipped += rest })
			break
		}
	}
	end := s.o.Now()
	s.update(func(b *BatchStatus) {
		b.Running, b.StoppedReason, b.FinishedAt = false, stopped, &end
	})
}

func (s *Service) update(f func(*BatchStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.batch)
}
