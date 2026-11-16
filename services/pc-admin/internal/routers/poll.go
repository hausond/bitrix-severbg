package routers

import (
	"errors"
	"sync"
	"time"

	"bitrix-auto/libs/go/reqid"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Автоопрос роутеров по расписанию (шаг 10.18c). Отдельный выключатель (по умолчанию выключен): пока
// PC_ADMIN_ROUTER_POLL_ENABLED не включён, сервис сам ничего не опрашивает. Сам опрос — обычный Check: он соблюдает
// минимальный интервал на роутер, один сеанс, паузу и остановку после двух отказов пароля, пишет аудит с актором system.

// pollable — автоопрос не трогает роутер на паузе (в том числе после отказов пароля), без учётных данных и без пароля.
func pollable(r domain.Router) bool {
	if r.State == domain.RouterPaused || r.State == domain.RouterNoPass || r.PausedReason != "" {
		return false
	}
	return r.PasswordSet || r.Access != nil
}

// pollBackoff — пауза перед следующей проверкой: после неудачи — PollBackoffMax, иначе — PollInterval.
func (s *Service) pollBackoff(r domain.Router) time.Duration {
	if r.LastErrorCode != "" && s.o.PollBackoffMax > 0 {
		return s.o.PollBackoffMax
	}
	return s.o.PollInterval
}

// pollDue — кому пора проверяться: не на паузе, с учётными данными и с истёкшей паузой после прошлой попытки.
func (s *Service) pollDue(now time.Time, routers []domain.Router) []domain.Router {
	var out []domain.Router
	for _, r := range routers {
		if !pollable(r) {
			continue
		}
		if r.LastAttemptAt != nil && now.Sub(*r.LastAttemptAt) < s.pollBackoff(r) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// pollTick — как часто планировщик смотрит список: пятая часть интервала, не больше минуты и не меньше 10 секунд.
func (s *Service) pollTick() time.Duration {
	t := s.o.PollInterval / 5
	if t > time.Minute {
		t = time.Minute
	}
	if t < 10*time.Second {
		t = 10 * time.Second
	}
	return t
}

// StartPolling запускает фоновый автоопрос, если он включён. Останавливается вместе с сервисом (Close).
func (s *Service) StartPolling() {
	if !s.o.PollEnabled || s.o.PollInterval <= 0 {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(s.pollTick())
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case now := <-t.C:
				s.pollOnce(now)
			}
		}
	}()
	s.o.Logger.InfoContext(s.ctx, "автоопрос роутеров включён",
		"interval", s.o.PollInterval.String(), "backoff_max", s.o.PollBackoffMax.String())
}

// pollOnce — один проход планировщика: выбрать должников и проверить их (не больше Concurrency одновременно).
// Отказы «слишком рано», «уже идёт», пауза и «нет пароля» — штатные пропуски, не ошибки.
func (s *Service) pollOnce(now time.Time) {
	routers, err := s.o.Store.ListRoutersForPoll(s.ctx)
	if err != nil {
		s.o.Logger.WarnContext(s.ctx, "автоопрос роутеров: список не получен", "err", err.Error())
		return
	}
	due := s.pollDue(now, routers)
	if len(due) == 0 {
		s.o.Metrics.Inc(metricPollTicks, "none")
		return
	}
	s.o.Metrics.Inc(metricPollTicks, "due")
	s.o.Logger.DebugContext(s.ctx, "автоопрос роутеров: пора проверять", "routers", len(due))

	sem := make(chan struct{}, s.o.Concurrency)
	var wg sync.WaitGroup
	for _, r := range due {
		if s.ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			who := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, RequestID: reqid.New(), Quiet: true}
			if _, err := s.Check(s.ctx, who, id); err != nil {
				var tooSoon *TooSoonError
				switch {
				case errors.As(err, &tooSoon), errors.Is(err, ErrCheckInProgress),
					errors.Is(err, ErrPaused), errors.Is(err, ErrNoPassword):
					// штатные пропуски: роутер занят, на паузе или без пароля
				default:
					s.o.Logger.WarnContext(s.ctx, "автоопрос роутеров: проверка не запущена",
						"router_id", id, "err", err.Error())
				}
			}
		}(r.ID)
	}
	wg.Wait()
}
