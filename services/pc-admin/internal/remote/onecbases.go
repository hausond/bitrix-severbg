package remote

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"bitrix-auto/services/pc-admin/internal/catalog"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

// ErrOneCBasesBulkRunning — сбор баз 1С со всех машин уже идёт.
var ErrOneCBasesBulkRunning = errors.New("сбор баз 1С со всех машин уже идёт")

// CollectOneCBases собирает списки баз 1С одной машины по SSH (команда onec_bases_collect, чтение) и заменяет
// сохранённый снимок. Недоступная машина — не ошибка: прежний снимок остаётся, причина записывается в состояние.
// Ошибка — когда сбор невозможен (ErrNotConfigured), отменён или не сохранилось состояние. Режимом записи и
// read_only сбор не ограничен. Вывод скрипта, названия баз, серверы и их число в журнал, аудит и метрики не попадают.
func (s *Service) CollectOneCBases(ctx context.Context, who Who, m domain.Machine) (domain.OneCBasesState, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.OneCBasesState{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.OneCBasesState{}, err
	}
	defer unlock()
	res, err := s.pollOneCBases(ctx, who, m, auth, pw)
	if err != nil {
		return domain.OneCBasesState{}, err
	}
	if res.canceled {
		return domain.OneCBasesState{}, context.Cause(ctx)
	}
	return s.o.Store.GetOneCBasesState(ctx, m.ID)
}

// pollOneCBases выполняет onec_bases_collect и сохраняет результат: удачный ответ заменяет снимок целиком,
// неудачный оставляет прежний и записывает код причины. Текст ошибки скрипта не сохраняется и в аудит не идёт.
func (s *Service) pollOneCBases(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, pw string) (snapshotPoll, error) {
	start := s.o.Now()
	res, code, _ := s.runRead(ctx, m, auth, pw, catalog.OnecBasesCollect)
	var col domain.OneCBasesCollected
	if code == "" {
		var perr error
		if col, perr = domain.ParseOneCBases(res.Stdout); perr != nil {
			code = domain.StatusErrBadOutput
		}
	}
	if code == string(sshx.CodeCanceled) {
		return snapshotPoll{canceled: true}, nil
	}
	var saveErr error
	if code != "" {
		saveErr = s.o.Store.MarkOneCBasesError(context.WithoutCancel(ctx), m.ID, start.UTC(), code)
	} else {
		saveErr = s.o.Store.ReplaceOneCBases(context.WithoutCancel(ctx), m.ID, start.UTC(), col)
	}
	return s.finishSnapshot(ctx, who, m, snapshotDone{cmd: catalog.OnecBasesCollect, action: domain.ActionOneCBasesCollect,
		detail: "сбор баз 1С", start: start, code: code, saveErr: saveErr})
}

// OneCBasesRunning — идёт сбор баз 1С со всех машин.
func (s *Service) OneCBasesRunning() bool { return s.basesRunning.Load() }

// basesCandidates отбирает машины для сбора со всех: есть способ войти, машина не помечена недоступной (онлайн
// неизвестен — пробуем) и по сохранённому списку ПО на ней есть платформа 1С.
func (s *Service) basesCandidates(ctx context.Context) ([]domain.Machine, error) {
	machines, err := s.allMachines(ctx)
	if err != nil {
		return nil, err
	}
	states, err := s.o.Store.ListSoftwareStates(ctx)
	if err != nil {
		return nil, err
	}
	items, err := s.o.Store.ListOneCSoftware(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Machine, 0, len(machines))
	for _, m := range machines {
		if m.Online != nil && !*m.Online {
			continue
		}
		if st, ok := states[m.ID]; !ok || st.CollectedAt == nil || len(domain.OneCInstalls(items[m.ID])) == 0 {
			continue
		}
		if _, _, ok := s.authFor(m); !ok {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// CollectAllOneCBases запускает сбор баз 1С со всех подходящих машин в фоне и возвращает, сколько машин будет
// опрошено. Пока предыдущий такой сбор идёт — ErrOneCBasesBulkRunning; подходящих машин нет — ErrNotConfigured.
// Параллельность и «один сеанс на машину» — как у опроса ПО.
func (s *Service) CollectAllOneCBases(who Who) (int, error) {
	machines, err := s.basesCandidates(s.bg)
	if err != nil {
		return 0, err
	}
	if len(machines) == 0 {
		return 0, ErrNotConfigured
	}
	if !s.basesRunning.CompareAndSwap(false, true) {
		return 0, ErrOneCBasesBulkRunning
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.basesRunning.Store(false)
		s.collectAllOneCBases(who, machines)
	}()
	return len(machines), nil
}

func (s *Service) collectAllOneCBases(who Who, machines []domain.Machine) {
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
			res, err := s.pollOneCBases(s.bg, who, m, auth, pw)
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
	s.o.Logger.InfoContext(s.bg, "сбор баз 1С со всех машин завершён", "machines", len(machines), "ok", ok.Load(),
		"failed", failed.Load(), "duration_ms", s.o.Now().Sub(started).Milliseconds(), "request_id", who.RequestID)
}

// VerifyResult — итог проверки общего списка баз на машине: факты (если машина ответила) и код причины.
type VerifyResult struct {
	Facts domain.OneCBasesVerifyFacts
	// Code — код причины, если ответ не получен или не разобран; пусто — получен.
	Code string
}

// CommonListPath — путь нашего файла общего списка баз на машинах.
func (s *Service) CommonListPath() string {
	if s.o.CommonListPath != "" {
		return s.o.CommonListPath
	}
	return domain.DefaultCommonListPath
}

// VerifyOneCBases читает по SSH факты об общем списке баз на машине (команда onec_bases_verify, чтение). Режимом
// записи и read_only не ограничена. Недоступная машина — не ошибка: код причины в результате. Ошибка — когда
// проверка невозможна (ErrNotConfigured) или отменена. В аудит идёт результат без значений.
func (s *Service) VerifyOneCBases(ctx context.Context, who Who, m domain.Machine) (VerifyResult, error) {
	auth, pw, ok := s.authFor(m)
	if !ok {
		return VerifyResult{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return VerifyResult{}, err
	}
	defer unlock()
	return s.verifyOneCBasesLocked(ctx, who, m, auth, pw), nil
}

func (s *Service) verifyOneCBasesLocked(ctx context.Context, who Who, m domain.Machine, auth sshx.Auth, pw string) VerifyResult {
	cmd := catalog.OnecBasesVerify
	start := s.o.Now()
	res, err := s.o.Transport.Run(cmd.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), cmd.Script, map[string]any{"list_path": s.CommonListPath()})
	s.pinHostKey(ctx, m, res)
	var facts domain.OneCBasesVerifyFacts
	code := ""
	if err != nil {
		code = codeOf(err)
	} else if facts, err = domain.ParseOneCBasesVerify(res.Stdout); err != nil {
		code = domain.StatusErrBadOutput
	}
	s.observe(cmd.Name, code, start)
	s.audit(ctx, who, m.ID, domain.ActionOneCBasesVerify, code == "", code, "проверка общего списка баз 1С")
	return VerifyResult{Facts: facts, Code: code}
}

// OnecBasesApply прописывает общий список баз 1С на машине (команда onec_bases_apply, запись). Защита записи и
// «один сеанс на машину» — здесь; условия применения (платформа, ОС, онлайн) проверяет вызывающий пакет. Ошибки:
// *domain.GuardError, ErrNotConfigured, *RunError (команда не отправлена или скрипт отказал), *OutcomeUnknownError
// (обрыв после отправки или непонятный ответ). Ответ скрипта с отказом (status не ok) — не ошибка: он в результате.
func (s *Service) OnecBasesApply(ctx context.Context, m domain.Machine, params map[string]any) (domain.BasesApplyResult, error) {
	return s.runBasesWrite(ctx, m, catalog.OnecBasesApply, params)
}

// OnecBasesRemove убирает с машины наш общий список баз 1С (команда onec_bases_remove, запись).
func (s *Service) OnecBasesRemove(ctx context.Context, m domain.Machine, params map[string]any) (domain.BasesApplyResult, error) {
	return s.runBasesWrite(ctx, m, catalog.OnecBasesRemove, params)
}

func (s *Service) runBasesWrite(ctx context.Context, m domain.Machine, cmd catalog.Command, params map[string]any) (domain.BasesApplyResult, error) {
	if err := s.o.Guard.AllowWrite(m); err != nil {
		return domain.BasesApplyResult{}, err
	}
	auth, pw, ok := s.authFor(m)
	if !ok {
		return domain.BasesApplyResult{}, ErrNotConfigured
	}
	unlock, err := s.locks.lock(ctx, m.ID)
	if err != nil {
		return domain.BasesApplyResult{}, err
	}
	defer unlock()
	start := s.o.Now()
	res, err := s.o.Transport.Run(cmd.Own(ctx), target(m, auth, pw, m.SSHHostKeySHA256), cmd.Script, params)
	s.pinHostKey(ctx, m, res)
	if err != nil {
		code := codeOf(err)
		s.observe(cmd.Name, code, start)
		return domain.BasesApplyResult{}, onecWriteFailure(ctx, err, code, scriptMessage(code, res))
	}
	out, perr := domain.ParseBasesApply(res.Stdout)
	if perr != nil {
		// Скрипт завершился с кодом 0, но ответа нет: действие могло состояться.
		s.observe(cmd.Name, domain.StatusErrBadOutput, start)
		return domain.BasesApplyResult{}, &OutcomeUnknownError{Err: perr}
	}
	s.observe(cmd.Name, "", start)
	return out, nil
}
