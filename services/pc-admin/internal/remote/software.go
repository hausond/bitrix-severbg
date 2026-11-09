package remote

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

// ErrSoftwareBulkRunning — опрос ПО всех машин уже идёт.
var ErrSoftwareBulkRunning = errors.New("опрос ПО всех машин уже идёт")

// codeSaveFailed — в аудите и метриках: ответ машины получен, но сохранить список не удалось.
const codeSaveFailed = "save_failed"

// snapshotPoll — итог опроса ПО одной машины.
type snapshotPoll struct {
	// canceled — опрос прерван отменой контекста: список и состояние не менялись, аудита нет.
	canceled bool
	// code — причина неудачи; пусто — список заменён.
	code string
}

// RefreshSoftware опрашивает ПО одной машины по SSH (команда software_inventory, чтение) и
// заменяет сохранённый список. Недоступная машина — не ошибка: прежний список остаётся, причина
// записывается в состояние списка. Ошибка — когда опрос невозможен (ErrNotConfigured), отменён
// или не сохранилось состояние. Режимом записи и read_only опрос не ограничен.
func (s *Service) RefreshSoftware(ctx context.Context, who Who, m domain.Machine) (domain.SoftwareState, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.SoftwareState{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.SoftwareState{}, err
	}
	defer unlock()
	res, err := s.pollSoftware(ctx, who, m, auth, pw)
	if err != nil {
		return domain.SoftwareState{}, err
	}
	if res.canceled {
		return domain.SoftwareState{}, context.Cause(ctx)
	}
	return s.o.Store.GetSoftwareState(ctx, m.ID)
}

// pollSoftware выполняет software_inventory и сохраняет результат: удачный ответ заменяет
// список целиком, неудачный оставляет прежний и записывает код причины. Вывод скрипта,
// названия программ и их число в журнал, аудит и метрики не попадают.
func (s *Service) pollSoftware(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, password string) (snapshotPoll, error) {
	start := s.o.Now()
	res, runErr := s.o.Transport.Run(ctx, target(m, auth, password, m.SSHHostKeySHA256), catalog.SoftwareInventory.Script, nil)
	s.pinHostKey(ctx, m, res)
	var (
		code string
		inv  domain.SoftwareInventory
	)
	if runErr != nil {
		code = codeOf(runErr)
	} else {
		var perr error
		if inv, perr = domain.ParseSoftwareInventory(res.Stdout); perr != nil {
			code = domain.StatusErrBadOutput
		}
	}
	if code == string(sshx.CodeCanceled) {
		return snapshotPoll{canceled: true}, nil
	}
	saveErr := s.saveSoftware(context.WithoutCancel(ctx), m.ID, start, code, inv)
	s.recordPoll(ctx, m.ID, domain.PollSoftware, start, code)
	if saveErr != nil && !errors.Is(saveErr, store.ErrNotFound) {
		s.o.Logger.ErrorContext(ctx, "список ПО машины не сохранён", "machine_id", m.ID, "request_id", who.RequestID)
		s.observe(catalog.SoftwareInventory.Name, codeSaveFailed, start)
		s.audit(ctx, who, m.ID, domain.ActionSoftwareRefresh, false, codeSaveFailed, "")
		return snapshotPoll{code: codeSaveFailed}, saveErr
	}
	s.observe(catalog.SoftwareInventory.Name, code, start)
	s.audit(ctx, who, m.ID, domain.ActionSoftwareRefresh, code == "", code, "опрос установленного ПО")
	s.logPoll(ctx, who, code == "", "опрос ПО машины", "machine_id", m.ID, "ok", code == "", "error_code", code,
		"request_id", who.RequestID)
	return snapshotPoll{code: code}, saveErr
}

// saveSoftware заменяет список (code пуст) или записывает причину неудачи, не трогая список.
func (s *Service) saveSoftware(ctx context.Context, machineID string, at time.Time, code string, inv domain.SoftwareInventory) error {
	if code != "" {
		return s.o.Store.MarkSoftwareError(ctx, machineID, code)
	}
	return s.o.Store.ReplaceSoftware(ctx, machineID, at.UTC(), inv)
}

// RefreshAllSoftware запускает опрос ПО всех машин реестра в фоне и возвращает, сколько машин
// будет опрошено. Пока предыдущий опрос ПО идёт — ErrSoftwareBulkRunning. Машины без способа
// войти пропускаются с причиной domain.SoftwareErrNotConfigured в состоянии списка; если
// опрашивать некого — ErrNotConfigured. Машины read_only опрашиваются: команда только читает.
func (s *Service) RefreshAllSoftware(who Who) (int, error) {
	machines, err := s.allMachines(s.bg)
	if err != nil {
		return 0, err
	}
	pollable := make([]domain.Machine, 0, len(machines))
	var skipped []domain.Machine
	for _, m := range machines {
		if _, _, ok := s.authFor(m); ok {
			pollable = append(pollable, m)
		} else {
			skipped = append(skipped, m)
		}
	}
	if len(pollable) == 0 {
		return 0, ErrNotConfigured
	}
	if !s.swRunning.CompareAndSwap(false, true) {
		return 0, ErrSoftwareBulkRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.swRunning.Store(false)
		s.markSkipped(who, skipped)
		s.pollAllSoftware(who, pollable, len(skipped))
	}()
	return len(pollable), nil
}

// markSkipped записывает причину в состояние списка машин, которые опрос пропустил.
func (s *Service) markSkipped(who Who, skipped []domain.Machine) {
	for _, m := range skipped {
		err := s.o.Store.MarkSoftwareError(s.bg, m.ID, domain.SoftwareErrNotConfigured)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.o.Logger.ErrorContext(s.bg, "причина пропуска ПО не записана", "machine_id", m.ID, "request_id", who.RequestID)
		}
	}
}

// pollAllSoftware опрашивает ПО машин параллельно; одновременных сессий не больше, чем
// разрешает SSH-клиент (PC_ADMIN_SSH_CONCURRENCY).
func (s *Service) pollAllSoftware(who Who, machines []domain.Machine, skipped int) {
	started := s.o.Now()
	var (
		wg     sync.WaitGroup
		ok     atomic.Int64
		failed atomic.Int64
	)
	for _, m := range machines {
		auth, pw, can := s.authFor(m)
		if !can {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, lerr := s.locks.lock(s.bg, m.ID)
			if lerr != nil {
				return
			}
			defer unlock()
			res, err := s.pollSoftware(s.bg, who, m, auth, pw)
			switch {
			case res.canceled:
			case err != nil || res.code != "":
				failed.Add(1)
			default:
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	s.o.Logger.InfoContext(s.bg, "опрос ПО всех машин завершён", "machines", len(machines), "ok", ok.Load(),
		"failed", failed.Load(), "skipped", skipped, "duration_ms", s.o.Now().Sub(started).Milliseconds(),
		"request_id", who.RequestID)
}
