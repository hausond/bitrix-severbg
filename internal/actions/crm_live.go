package actions

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strings"

	"ipeye-access/internal/bitrix"
)

// DealWriter — запись в сделки (реализация — bitrix.DealWriter: только тестовые
// сделки из реестра, проверка ещё и в HTTP-транспорте).
type DealWriter interface {
	MoveStage(ctx context.Context, dealID int64, stageID string) error
	AddTimelineComment(ctx context.Context, dealID int64, text string) (int64, error)
	CreateTodo(ctx context.Context, t bitrix.TodoSpec) (int64, error)
	SendEmail(ctx context.Context, m bitrix.EmailSpec) (int64, error)
}

// LiveCRM — CRMWriter живого режима (шаг 8): стадия, письмо, комментарий и дело
// пишутся в портал. Закрытие дел (crm.activity.update) на шаге 8 не включено.
//
// Ошибки: отказ защиты (до запроса) — ErrNotApplied; ErrOutcomeUnknown (сеть, 5xx
// после отправки) — как есть, автомат такую запись не повторяет.
type LiveCRM struct {
	W DealWriter
	// From — отправитель писем в формате писем сотрудников («Имя <адрес>»).
	From string
	// ResponsibleID — ответственный за письма (service.mail_responsible_id); 0 —
	// ответственный по сделке (Email.ResponsibleID).
	ResponsibleID int64
	Log           *slog.Logger
}

// notApplied помечает отказ защиты шлюза: запрос в портал не уходил.
func notApplied(err error) error {
	if errors.Is(err, bitrix.ErrMethodNotAllowed) || errors.Is(err, bitrix.ErrNotTestObject) {
		return fmt.Errorf("%w: %w", ErrNotApplied, err)
	}
	return err
}

// MoveStage переводит сделку на стадию.
func (c LiveCRM) MoveStage(ctx context.Context, dealID int64, stageID string) error {
	if err := c.W.MoveStage(ctx, dealID, stageID); err != nil {
		return notApplied(err)
	}
	c.Log.Info("CRM: стадия сделки изменена", "deal", dealID, "stage", stageID)
	return nil
}

// AddTimelineComment пишет комментарий в таймлайн сделки.
func (c LiveCRM) AddTimelineComment(ctx context.Context, dealID int64, text string) error {
	id, err := c.W.AddTimelineComment(ctx, dealID, text)
	if err != nil {
		return notApplied(err)
	}
	c.Log.Info("CRM: комментарий в таймлайн записан", "deal", dealID, "comment", id)
	return nil
}

// SendEmail отправляет письмо жильцу с ящика From; текст — HTML из текста
// шаблона (переводы строк сохраняются). Адрес и текст не логируются.
func (c LiveCRM) SendEmail(ctx context.Context, m Email) error {
	if strings.TrimSpace(c.From) == "" {
		return fmt.Errorf("%w: не задан отправитель писем (service.mail_sender)", ErrNotApplied)
	}
	responsible := m.ResponsibleID
	if c.ResponsibleID > 0 {
		responsible = c.ResponsibleID
	}
	id, err := c.W.SendEmail(ctx, bitrix.EmailSpec{
		DealID: m.DealID, ContactID: m.ContactID, ResponsibleID: responsible,
		To: m.To, From: c.From, Subject: m.Subject, HTML: TextToHTML(m.Body),
	})
	if err != nil {
		return notApplied(err)
	}
	c.Log.Info("CRM: письмо жильцу отправлено", "deal", m.DealID, "contact", m.ContactID, "activity", id,
		"to", MaskEmail(m.To), "responsible", responsible)
	return nil
}

// CreateTodo ставит дело ответственному.
func (c LiveCRM) CreateTodo(ctx context.Context, t Todo) (int64, error) {
	id, err := c.W.CreateTodo(ctx, bitrix.TodoSpec{
		DealID: t.DealID, ResponsibleID: t.ResponsibleID, Title: t.Title, Description: t.Description, Deadline: t.Deadline,
	})
	if err != nil {
		return 0, notApplied(err)
	}
	c.Log.Info("CRM: дело поставлено", "deal", t.DealID, "todo", id, "responsible", t.ResponsibleID)
	return id, nil
}

// CompleteTodo на шаге 8 не включён (crm.activity.update нет в списке записи).
func (c LiveCRM) CompleteTodo(_ context.Context, dealID, todoID int64) error {
	return fmt.Errorf("%w: закрытие дела %d в сделке %d (crm.activity.update) на шаге 8 не включено — закройте вручную",
		ErrNotApplied, todoID, dealID)
}

// TextToHTML — текст письма в HTML: спецсимволы экранируются, переводы строк —
// <br>, отступы в начале строк сохраняются.
func TextToHTML(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, l := range lines {
		trimmed := strings.TrimLeft(l, " ")
		lines[i] = strings.Repeat("&nbsp;", len(l)-len(trimmed)) + html.EscapeString(trimmed)
	}
	return strings.Join(lines, "<br>\n")
}
