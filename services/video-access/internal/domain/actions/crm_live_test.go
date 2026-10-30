package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

type fakeDealWriter struct {
	err    error
	emails []bitrix.EmailSpec
}

func (f *fakeDealWriter) MoveStage(context.Context, int64, string) error { return f.err }
func (f *fakeDealWriter) AddTimelineComment(context.Context, int64, string) (int64, error) {
	return 1, f.err
}
func (f *fakeDealWriter) CreateTodo(context.Context, bitrix.TodoSpec) (int64, error) { return 1, f.err }
func (f *fakeDealWriter) SendEmail(_ context.Context, m bitrix.EmailSpec) (int64, error) {
	f.emails = append(f.emails, m)
	return 1, f.err
}

func TestLiveCRM_Errors(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := Email{DealID: 7, ContactID: 8, ResponsibleID: 1, To: "t@example.test", Subject: "s", Body: "b"}

	// Отказ защиты шлюза — запрос не уходил: повтор безопасен.
	c := LiveCRM{W: &fakeDealWriter{err: fmt.Errorf("x: %w", bitrix.ErrMethodNotAllowed)}, From: "Ящик <a@example.test>", Log: log}
	if err := c.SendEmail(context.Background(), m); !errors.Is(err, ErrNotApplied) {
		t.Errorf("отказ защиты: %v", err)
	}
	// Неизвестный исход — не ErrNotApplied.
	c.W = &fakeDealWriter{err: fmt.Errorf("%w: таймаут", bitrix.ErrOutcomeUnknown)}
	if err := c.MoveStage(context.Background(), 7, "C5:NEW"); errors.Is(err, ErrNotApplied) || !errors.Is(err, bitrix.ErrOutcomeUnknown) {
		t.Errorf("неизвестный исход: %v", err)
	}
	// Без отправителя письмо не уходит.
	w := &fakeDealWriter{}
	c = LiveCRM{W: w, Log: log}
	if err := c.SendEmail(context.Background(), m); !errors.Is(err, ErrNotApplied) || len(w.emails) != 0 {
		t.Errorf("без отправителя: %v, писем %d", err, len(w.emails))
	}
	if err := c.CompleteTodo(context.Background(), 7, 1); !errors.Is(err, ErrNotApplied) {
		t.Errorf("закрытие дела на шаге 8 не включено: %v", err)
	}
}

func TestLiveCRM_EmailHTML(t *testing.T) {
	w := &fakeDealWriter{}
	c := LiveCRM{W: w, From: "Ящик <a@example.test>", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := "Добрый день.\n\n  Логин:  x<y>\nООО УК \"Тест\""
	if err := c.SendEmail(context.Background(), Email{DealID: 7, ContactID: 8, ResponsibleID: 1, To: "t@example.test", Body: body}); err != nil {
		t.Fatal(err)
	}
	got := w.emails[0].HTML
	for _, want := range []string{"Добрый день.<br>", "<br>\n<br>", "&nbsp;&nbsp;Логин:  x&lt;y&gt;", "&#34;Тест&#34;"} {
		if !strings.Contains(got, want) {
			t.Errorf("HTML %q: нет %q", got, want)
		}
	}
	if w.emails[0].From != "Ящик <a@example.test>" {
		t.Errorf("отправитель: %q", w.emails[0].From)
	}
}

func TestLiveCRM_MailResponsible(t *testing.T) {
	w := &fakeDealWriter{}
	c := LiveCRM{W: w, From: "Ящик <a@example.test>", ResponsibleID: 89, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.SendEmail(context.Background(), Email{DealID: 7, ContactID: 8, ResponsibleID: 1, To: "t@example.test"}); err != nil {
		t.Fatal(err)
	}
	c.ResponsibleID = 0
	if err := c.SendEmail(context.Background(), Email{DealID: 7, ContactID: 8, ResponsibleID: 1, To: "t@example.test"}); err != nil {
		t.Fatal(err)
	}
	if w.emails[0].ResponsibleID != 89 || w.emails[1].ResponsibleID != 1 {
		t.Fatalf("ответственный: %d, %d", w.emails[0].ResponsibleID, w.emails[1].ResponsibleID)
	}
}
