package onec

import (
	"context"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Единый предохранитель учётной записи обменки (шаг 10.16b): отказ входа от любого участника — автопроверки, расчёт
// манифеста, копирование на машину — останавливает всех, чтобы повторные неверные пароли не заблокировали учётную
// запись на файловом сервере. Снимается ручной проверкой обменки (Check) или перезапуском с другими настройками.

// ReportAuthFailure сообщает, что обменка не приняла учётную запись (например, при копировании на машине). Задачи
// обновления и автопроверки останавливаются; переход записывается в аудит (актор system), повтор — нет.
func (s *Service) ReportAuthFailure(ctx context.Context, requestID string) {
	now := s.o.Clock.Now()
	s.mu.Lock()
	was := s.paused
	s.paused = domain.OneCErrAuthFailed
	s.mu.Unlock()
	s.o.Metrics.Set(metricPaused, 1)
	if was != "" {
		return
	}
	rec := domain.AuditRecord{Actor: domain.ActorSystem, Action: domain.ActionOneCAutoPaused, Result: domain.ResultError,
		Detail: "работа с обменкой 1С остановлена: " + domain.OneCErrAuthFailed, RequestID: requestID}
	if err := s.o.Store.AppendAudit(context.WithoutCancel(ctx), rec, now); err != nil {
		s.o.Logger.Error("остановка работы с обменкой 1С не записана в аудит", "err", err.Error())
	}
	s.o.Logger.Warn("учётная запись обменки 1С не принята: автопроверки и обновления остановлены")
}

// Config возвращает настройки обменки (секреты — типа domain.Secret, в журнал не попадают).
func (s *Service) Config() config.OneC { return s.o.Config }

// Dialer возвращает функцию подключения к обменке (в тестах подменяется).
func (s *Service) Dialer() smbshare.Dialer { return s.o.Dial }

// ShareParams — параметры подключения к обменке для расчёта манифеста.
func (s *Service) ShareParams() smbshare.Params {
	c := s.o.Config
	return smbshare.Params{Host: c.ShareHost, Share: c.ShareName, User: c.User, Password: c.Password, Domain: c.Domain, Timeout: c.Timeout}
}
