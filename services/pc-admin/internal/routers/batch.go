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

// Виды пачек.
const (
	BatchCheck   = "check"
	BatchCollect = "collect"
)

// BatchStatus — состояние последней пачки своего вида.
type BatchStatus struct {
	// Kind — вид пачки: BatchCheck или BatchCollect (пусто — таких пачек с запуска сервиса не было).
	Kind          string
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

// BatchAccepted — итог приёма пачки: сколько роутеров будет опрошено и сколько пропущено сразу.
type BatchAccepted struct {
	Accepted          int
	SkippedPaused     int
	SkippedNoPassword int
	SkippedTooSoon    int
}

// BatchStatus возвращает состояние последней пачки проверок (с запуска сервиса пачек не было — нули).
func (s *Service) BatchStatus() BatchStatus { return s.batchStatus(BatchCheck) }

// CollectBatchStatus возвращает состояние последней пачки сбора.
func (s *Service) CollectBatchStatus() BatchStatus { return s.batchStatus(BatchCollect) }

func (s *Service) batchStatus(kind string) BatchStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.batches[kind]
	if st.Kind == "" {
		st.Kind = kind
	}
	return st
}

// StartBatch принимает пачку проверок и запускает её в фоне: роутеры проверяются по одному, по порядку. Роутеры в
// паузе, без пароля и опрошенные слишком недавно пропускаются сразу. Пока идёт любая пачка — ErrBatchRunning.
// Неизвестный id — store.ErrRouterNotFound (пачка не запускается). ids уже проверены вызывающим (до 50, без повторов).
func (s *Service) StartBatch(ctx context.Context, who Who, ids []string) (BatchAccepted, error) {
	return s.startBatch(ctx, who, BatchCheck, ids)
}

// StartCollectBatch — то же для сбора устройств: роутеры опрашиваются по одному, на каждый — один сеанс. Остановка
// после двух ошибок входа подряд. Без исполнителя сбора — ErrCollectDisabled.
func (s *Service) StartCollectBatch(ctx context.Context, who Who, ids []string) (BatchAccepted, error) {
	if s.o.Collector == nil {
		return BatchAccepted{}, ErrCollectDisabled
	}
	return s.startBatch(ctx, who, BatchCollect, ids)
}

func (s *Service) startBatch(ctx context.Context, who Who, kind string, ids []string) (BatchAccepted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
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
	if s.batches == nil {
		s.batches = map[string]BatchStatus{}
	}
	s.batches[kind] = BatchStatus{Kind: kind, Running: true, Total: len(queued), StartedAt: &started}
	s.running = true
	s.wg.Add(1)
	go s.runBatch(who, kind, queued)
	return acc, nil
}

// stepResult — итог одного роутера в пачке.
type stepResult struct {
	failed     bool
	authFailed bool
}

// step опрашивает один роутер своим способом пачки. err — отказ до подключения или сбой записи.
func (s *Service) step(kind string, who Who, id string) (stepResult, error) {
	if kind == BatchCollect {
		res, err := s.Collect(s.ctx, who, id)
		var timeout *TimeoutError
		if err != nil && !errors.As(err, &timeout) {
			return stepResult{}, err
		}
		return stepResult{failed: res.Run.Result != domain.CollectOK, authFailed: res.Outcome.ErrorCode == domain.RouterErrAuthFailed}, nil
	}
	res, err := s.Check(s.ctx, who, id)
	var timeout *TimeoutError
	if err != nil && !errors.As(err, &timeout) {
		return stepResult{}, err
	}
	return stepResult{failed: !res.Outcome.OK, authFailed: res.Outcome.ErrorCode == domain.RouterErrAuthFailed}, nil
}

func (s *Service) runBatch(who Who, kind string, ids []string) {
	defer s.wg.Done()
	authFailed := 0
	stopped := ""
	for i, id := range ids {
		if s.ctx.Err() != nil {
			s.update(kind, func(b *BatchStatus) { b.Skipped += len(ids) - i })
			break
		}
		res, err := s.step(kind, who, id)
		var secrets *SecretsError
		switch {
		case err == nil:
			s.update(kind, func(b *BatchStatus) {
				b.Checked++
				if res.failed {
					b.Failed++
				} else {
					b.OK++
				}
			})
			if res.authFailed {
				authFailed++
			} else {
				authFailed = 0
			}
		case errors.As(err, &secrets):
			s.update(kind, func(b *BatchStatus) { b.Failed++ })
		default:
			// Отказ до подключения (пауза, нет пароля, слишком рано, занят, удалён): ничего не отправлялось.
			s.update(kind, func(b *BatchStatus) { b.Skipped++ })
			if !errors.Is(err, ErrPaused) && !errors.Is(err, ErrNoPassword) && !errors.Is(err, ErrCheckInProgress) &&
				!errors.Is(err, ErrCollectInProgress) && !errors.Is(err, store.ErrRouterNotFound) {
				var soon *TooSoonError
				if !errors.As(err, &soon) {
					s.o.Logger.Warn("опрос роутера в пачке не выполнен", "router_id", id, "kind", kind, "err", err.Error())
				}
			}
		}
		if authFailed >= authFailedLimit {
			stopped = StopAuthFailedTwice
			rest := len(ids) - i - 1
			s.update(kind, func(b *BatchStatus) { b.Skipped += rest })
			break
		}
	}
	end := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.batches[kind]
	b.Running, b.StoppedReason, b.FinishedAt = false, stopped, &end
	s.batches[kind] = b
	s.running = false
}

func (s *Service) update(kind string, f func(*BatchStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.batches[kind]
	f(&b)
	s.batches[kind] = b
}
