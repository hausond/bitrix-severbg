package onec

import (
	"context"
	"errors"
	"math/rand"
	"sort"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Outcome — итог проверки обменки.
type Outcome struct {
	// ErrorCode пуст — проверка удалась.
	ErrorCode string
	Reference domain.OneCReference
}

// Check — ручная проверка обменки сейчас (только чтение). requestID попадает в аудит смены эталона. Ошибка
// ErrNotConfigured — настройки не заданы; обрыв по ctx — ctx.Err() (итог не записывается). Неудачная проверка не
// ошибка: код причины в Outcome, прежний эталон остаётся и помечается stale. Ручная проверка снимает остановку
// автопроверок после отказа учётной записи.
func (s *Service) Check(ctx context.Context, requestID string) (Outcome, error) {
	if !s.Configured() {
		return Outcome{}, ErrNotConfigured
	}
	return s.runCheck(ctx, requestID)
}

func (s *Service) runCheck(ctx context.Context, requestID string) (Outcome, error) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()

	res := s.readShare(ctx)
	if ctx.Err() != nil {
		return Outcome{}, ctx.Err()
	}
	fp := ""
	if res.ErrorCode == domain.OneCErrAuthFailed {
		var err error
		if fp, err = s.Fingerprint(ctx); err != nil {
			return Outcome{}, err
		}
	}
	now := s.o.Clock.Now()
	saved, err := s.o.Store.SaveOneCCheck(ctx, res, now, fp, domain.AuditRecord{
		Actor: domain.ActorSystem, Action: domain.ActionOneCReference, Result: domain.ResultOK, RequestID: requestID,
	})
	if err != nil {
		return Outcome{}, err
	}
	s.afterCheck(ctx, res.ErrorCode, now, requestID)
	switch {
	case res.ErrorCode != "":
		s.o.Logger.Warn("проверка обменки 1С не удалась", "code", res.ErrorCode)
	case saved.Changed && saved.Previous != "":
		s.o.Logger.Info("эталонная версия 1С изменилась", "from", saved.Previous, "to", saved.Reference.Version)
	case saved.Changed:
		s.o.Logger.Info("эталонная версия 1С определена", "version", saved.Reference.Version)
	}
	return Outcome{ErrorCode: res.ErrorCode, Reference: saved.Reference}, nil
}

// afterCheck обновляет состояние автопроверок: время попытки, счёт недоступности и остановку при отказе учётной записи.
func (s *Service) afterCheck(ctx context.Context, code string, now time.Time, requestID string) {
	result := "ok"
	if code != "" {
		result = code
	}
	s.o.Metrics.Inc(metricChecks, result)

	s.mu.Lock()
	s.lastAttempt = now
	switch code {
	case domain.OneCErrUnreachable:
		s.failures++
	default:
		s.failures = 0
	}
	wasPaused := s.paused
	if code == domain.OneCErrAuthFailed {
		s.paused = code
	} else {
		s.paused = ""
	}
	nowPaused := s.paused
	s.mu.Unlock()

	if nowPaused != "" {
		s.o.Metrics.Set(metricPaused, 1)
	} else {
		s.o.Metrics.Set(metricPaused, 0)
	}
	// Вход в паузу — переход, он пишется в аудит (актор system); повтор отказа при уже остановленных автопроверках — нет.
	if nowPaused != "" && wasPaused == "" && s.Interval() > 0 {
		rec := domain.AuditRecord{Actor: domain.ActorSystem, Action: domain.ActionOneCAutoPaused, Result: domain.ResultError,
			Detail: "автопроверки обменки 1С остановлены: " + code, RequestID: requestID}
		if err := s.o.Store.AppendAudit(ctx, rec, now); err != nil {
			s.o.Logger.Error("остановка автопроверок 1С не записана в аудит", "err", err.Error())
		}
	}
}

// readShare читает каталог обменки и выбирает эталон. Ошибки сводятся к кодам domain.OneCErr*; обрыв по ctx
// проверяет вызывающий.
func (s *Service) readShare(ctx context.Context) domain.OneCCheckResult {
	c := s.o.Config
	rd, err := s.o.Dial(ctx, smbshare.Params{Host: c.ShareHost, Share: c.ShareName, User: c.User, Password: c.Password,
		Domain: c.Domain, Timeout: c.Timeout})
	if err != nil {
		return domain.OneCCheckResult{ErrorCode: shareErrorCode(err)}
	}
	defer rd.Close()
	entries, err := rd.List(ctx, c.SharePath)
	if err != nil {
		return domain.OneCCheckResult{ErrorCode: shareErrorCode(err)}
	}
	return PickReference(entries)
}

// shareErrorCode сводит ошибку чтения обменки к коду причины. Отказ учётной записи и «не найдено» опознаются явно;
// всё остальное — недоступность (повтор с паузой безопасен).
func shareErrorCode(err error) string {
	switch {
	case errors.Is(err, smbshare.ErrAuth):
		return domain.OneCErrAuthFailed
	case errors.Is(err, smbshare.ErrNotFound):
		return domain.OneCErrPathNotFound
	}
	return domain.OneCErrUnreachable
}

// PickReference выбирает эталон среди записей первого уровня папки обменки. Кандидат — каталог или файл, в имени
// которого есть версия 8.x.y.z (через «.» или «_», см. domain.OneCVersionFromName); остальное игнорируется. Эталон —
// максимальная версия по числовому сравнению; при равных версиях каталог предпочтительнее файла, дальше — по имени.
// Нет кандидатов — код no_version_found.
func PickReference(entries []smbshare.Entry) domain.OneCCheckResult {
	type cand struct {
		e smbshare.Entry
		v domain.OneCVersion
	}
	var cands []cand
	for _, e := range entries {
		if v, ok := domain.OneCVersionFromName(e.Name); ok {
			cands = append(cands, cand{e, v})
		}
	}
	if len(cands) == 0 {
		return domain.OneCCheckResult{ErrorCode: domain.OneCErrNoVersion}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if c := cands[i].v.Compare(cands[j].v); c != 0 {
			return c > 0
		}
		if cands[i].e.IsDir != cands[j].e.IsDir {
			return cands[i].e.IsDir
		}
		return strings.ToLower(cands[i].e.Name) < strings.ToLower(cands[j].e.Name)
	})
	best := cands[0]
	kind := domain.OneCSourceFile
	if best.e.IsDir {
		kind = domain.OneCSourceDir
	}
	return domain.OneCCheckResult{Version: best.v, SourceRelPath: best.e.Name, SourceKind: kind, Size: best.e.Size,
		MTime: best.e.ModTime}
}

// Run — цикл автопроверки: пока не отменён ctx, проверяет обменку раз в интервал. Выключена (не настроена или интервал
// 0) — сразу возвращается. После отказа учётной записи проверки останавливаются (повторные неверные пароли блокируют
// учётку на файловом сервере): возобновляются ручной проверкой или перезапуском с другими настройками. Недоступную
// обменку проверяет реже: интервал ×2, ×4 … до предела. Первая проверка после запуска сдвинута на случайную паузу.
func (s *Service) Run(ctx context.Context) {
	if !s.Configured() || s.Interval() <= 0 {
		return
	}
	started := s.o.Clock.Now()
	s.restore(ctx)
	startAt := started.Add(s.o.StartJitter(min(s.Interval()/10, maxStartJitter)))
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.o.Clock.After(s.o.TickEvery):
		}
		if ctx.Err() != nil {
			return
		}
		if s.due(s.o.Clock.Now(), startAt) {
			if _, err := s.runCheck(ctx, ""); err != nil && ctx.Err() == nil {
				s.o.Logger.Error("автопроверка обменки 1С не записана", "err", err.Error())
				// Чтобы сбой базы не превратился в залп попыток на каждом тике.
				s.mu.Lock()
				s.lastAttempt = s.o.Clock.Now()
				s.mu.Unlock()
			}
		}
	}
}

// restore поднимает состояние из базы после запуска: время последней проверки и остановку после отказа учётной
// записи, если настройки с тех пор не менялись (подпись совпадает).
func (s *Service) restore(ctx context.Context) {
	ref, ok, err := s.o.Store.GetOneCReference(ctx)
	if err != nil || !ok {
		return
	}
	authStillBad := false
	if ref.ErrorCode == domain.OneCErrAuthFailed && ref.AuthFingerprint != "" {
		fp, ferr := s.Fingerprint(ctx)
		authStillBad = ferr == nil && fp == ref.AuthFingerprint
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref.CheckedAt != nil {
		s.lastAttempt = *ref.CheckedAt
	}
	if ref.ErrorCode == domain.OneCErrUnreachable {
		s.failures = 1
	}
	if authStillBad {
		s.paused = domain.OneCErrAuthFailed
		s.o.Metrics.Set(metricPaused, 1)
		s.o.Logger.Warn("автопроверки обменки 1С остановлены: учётная запись не принята; нужна ручная проверка или новые настройки")
	}
}

// due — пора ли проверять обменку. startAt — не раньше этого момента, если проверок ещё не было.
func (s *Service) due(now, startAt time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paused != "" {
		return false
	}
	if s.lastAttempt.IsZero() {
		return !now.Before(startAt)
	}
	return !now.Before(s.lastAttempt.Add(s.wait()))
}

// wait — пауза после последней попытки: интервал, а после недоступности — ×2, ×4 … до предела (под s.mu).
func (s *Service) wait() time.Duration {
	interval := s.Interval()
	limit := max(interval, min(interval*maxBackoffFactor, maxBackoff))
	w := interval
	for i := 1; i < s.failures && w < limit; i++ {
		w *= 2
	}
	return min(w, limit)
}

// randomJitter — случайный сдвиг в пределах [0, max).
func randomJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(max)))
}
