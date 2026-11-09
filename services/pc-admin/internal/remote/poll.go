package remote

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Автоопрос (шаг 10.15): опрос одного вида на одной машине по расписанию. Планировщик — пакет poller; здесь то, что
// должно жить рядом с остальными опросами: общая блокировка машины, запись итога и паузы, переходы для аудита.

// machineLocks — не больше одного сеанса на машину. Ручные действия и автоопрос занимают машину по очереди:
// ручное действие ждёт, пока закончится идущий автоопрос, автоопрос занятую машину пропускает.
type machineLocks struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

func (l *machineLocks) slot(id string) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]chan struct{}{}
	}
	ch, ok := l.m[id]
	if !ok {
		ch = make(chan struct{}, 1)
		l.m[id] = ch
	}
	return ch
}

// lock ждёт машину; ctx отменён — возвращает причину отмены.
func (l *machineLocks) lock(ctx context.Context, id string) (unlock func(), err error) {
	ch := l.slot(id)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// tryLock занимает машину, только если она свободна.
func (l *machineLocks) tryLock(id string) (unlock func(), ok bool) {
	ch := l.slot(id)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	default:
		return nil, false
	}
}

// AutoStatus — чем закончилась попытка автоопроса.
type AutoStatus string

// Итоги попытки автоопроса.
const (
	// AutoDone — опрос выполнен (удачно или с кодом причины в AutoResult.Code).
	AutoDone AutoStatus = "done"
	// AutoSkippedPaused — машина в паузе (отказ во входе): на неё не заходили.
	AutoSkippedPaused AutoStatus = "skipped_paused"
	// AutoSkippedBusy — на машине идёт ручное действие или другой опрос: на неё не заходили, повтор на следующем тике.
	AutoSkippedBusy AutoStatus = "skipped_busy"
	// AutoSkippedNoAuth — у сервиса нет способа войти на машину: на неё не заходили.
	AutoSkippedNoAuth AutoStatus = "skipped_no_auth"
	// AutoCanceled — опрос прерван остановкой сервиса: ничего не записано.
	AutoCanceled AutoStatus = "canceled"
)

// AutoResult — итог попытки автоопроса.
type AutoResult struct {
	Status AutoStatus
	// Code — причина неудачи опроса (коды SSH и bad_output); пусто — удался. Только для AutoDone.
	Code string
}

// BulkRunning — для вида kind идёт ручной опрос всех машин (планировщик в это время этот вид пропускает).
func (s *Service) BulkRunning(kind domain.PollKind) bool {
	switch kind {
	case domain.PollStatus:
		return s.running.Load()
	case domain.PollPorts:
		return s.portsRunning.Load()
	case domain.PollSoftware:
		return s.swRunning.Load()
	}
	return false
}

// AutoPoll опрашивает машину machineID по виду kind (только чтение) от имени автоопроса. Машину читает из базы заново:
// способ входа и пауза могли измениться после составления расписания. Занимает не больше фоновых слотов SSH-клиента
// (ручные действия имеют приоритет), успешные опросы в аудит не пишет; переходы состояния и паузы — пишет.
// Ошибка — только когда не прочиталась машина или не сохранился результат.
func (s *Service) AutoPoll(ctx context.Context, machineID string, kind domain.PollKind) (AutoResult, error) {
	m, err := s.o.Store.GetMachine(ctx, machineID)
	if err != nil {
		return AutoResult{}, err
	}
	if m.PollPausedReason != nil {
		return AutoResult{Status: AutoSkippedPaused}, nil
	}
	unlock, ok := s.locks.tryLock(m.ID)
	if !ok {
		return AutoResult{Status: AutoSkippedBusy}, nil
	}
	defer unlock()
	auth, pw, ok := s.authFor(m)
	if !ok {
		return AutoResult{Status: AutoSkippedNoAuth}, nil
	}
	ctx = sshx.WithBackground(ctx)
	who := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, RequestID: reqid.New(), Quiet: true}

	switch kind {
	case domain.PollStatus:
		st, ok := s.poll(ctx, who, m, auth, pw)
		if !ok {
			return AutoResult{Status: AutoCanceled}, nil
		}
		if err := s.o.Store.SaveStatus(context.WithoutCancel(ctx), st); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.o.Logger.ErrorContext(ctx, "снимок состояния не сохранён", "machine_id", m.ID, "request_id", who.RequestID)
			return AutoResult{}, err
		}
		return AutoResult{Status: AutoDone, Code: st.ErrorCode}, nil
	case domain.PollPorts:
		return autoDone(s.pollPorts(ctx, who, m, auth, pw))
	case domain.PollSoftware:
		return autoDone(s.pollSoftware(ctx, who, m, auth, pw))
	case domain.PollFirewall:
		return autoDone(s.pollFirewall(ctx, who, m, auth, pw))
	}
	return AutoResult{}, errors.New("remote: неизвестный вид опроса")
}

func autoDone(res snapshotPoll, err error) (AutoResult, error) {
	switch {
	case res.canceled:
		return AutoResult{Status: AutoCanceled}, nil
	case err != nil:
		return AutoResult{}, err
	}
	return AutoResult{Status: AutoDone, Code: res.code}, nil
}

// recordPoll записывает итог попытки опроса и пишет в аудит выход машины из паузы и вход в неё. Отмена опроса итогом
// не является — вызывать только для завершённых попыток.
func (s *Service) recordPoll(ctx context.Context, machineID string, kind domain.PollKind, at time.Time, code string) {
	ch, err := s.o.Store.RecordPoll(context.WithoutCancel(ctx), machineID, kind, at.UTC(), code)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.o.Logger.ErrorContext(ctx, "итог опроса не записан", "machine_id", machineID, "kind", string(kind))
		}
		return
	}
	switch {
	case ch.Paused:
		s.systemAudit(ctx, machineID, domain.ActionPollPause, domain.ResultError,
			"автоопрос остановлен ("+code+"): повторные неверные пароли могут заблокировать учётную запись на машине")
	case ch.Resumed != "":
		s.systemAudit(ctx, machineID, domain.ActionPollResume, domain.ResultOK,
			"пауза автоопроса снята ("+ch.Resumed+"): опрос повторён")
	}
}

// auditOnlineChange пишет в аудит переход машины между онлайн и офлайн (по опросу состояния). Первый опрос перехода
// не даёт: прежнего состояния нет.
func (s *Service) auditOnlineChange(ctx context.Context, before domain.Machine, now domain.MachineStatus) {
	if before.Online == nil || *before.Online == now.Online {
		return
	}
	if now.Online {
		s.systemAudit(ctx, before.ID, domain.ActionPollOnline, domain.ResultOK, "машина снова отвечает")
		return
	}
	s.systemAudit(ctx, before.ID, domain.ActionPollOffline, domain.ResultError, "машина не отвечает: "+now.ErrorCode)
}

// systemAudit пишет запись аудита от имени сервиса (переходы автоопроса).
func (s *Service) systemAudit(ctx context.Context, machineID, action, result, detail string) {
	rec := domain.AuditRecord{Actor: domain.ActorSystem, Caller: domain.CallerSystem, Action: action, MachineID: machineID,
		Result: result, Detail: detail, RequestID: reqid.New()}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, s.o.Now()); err != nil {
		s.o.Logger.ErrorContext(ctx, "запись о переходе автоопроса не попала в аудит", "machine_id", machineID, "action", action)
	}
}

// logPoll пишет итог опроса в журнал: автоопрос (who.Quiet) при успехе — на уровне debug, чтобы не шуметь.
func (s *Service) logPoll(ctx context.Context, who Who, ok bool, msg string, args ...any) {
	level := slog.LevelInfo
	if who.Quiet && ok {
		level = slog.LevelDebug
	}
	s.o.Logger.Log(ctx, level, msg, args...)
}
