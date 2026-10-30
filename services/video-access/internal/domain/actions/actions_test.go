package actions

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/messages"
)

// Логины, адреса и имена в тестах выдуманы.

func TestShadowActionsLogWithoutSecrets(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	ctx := context.Background()
	tmpl, err := messages.Load(os.DirFS(filepath.Join("..", "..", "..", "templates")))
	if err != nil {
		t.Fatal(err)
	}
	c := ShadowCRM{Log: log}
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	p := TodoProvisioner{CRM: c, Users: ShadowUsers{Log: log}, Templates: tmpl, Deadline: 24 * time.Hour,
		Now: func() time.Time { return now }, MaskLogin: true}
	res, err := p.RequestUser(ctx, UserRequest{DealID: 7, ResponsibleID: 3, Login: "ls123456", Group: "МКД Тестовая 1"})
	if err != nil || res.Ref != "todo:0" || res.Created {
		t.Fatalf("RequestUser: %+v %v", res, err)
	}
	if err := p.SetPassword(ctx, "ls123456", "Secret234Pw"); err != nil {
		t.Fatal(err)
	}
	if err := p.CompleteRequest(ctx, 7, res.Ref); err != nil {
		t.Fatal(err)
	}
	if err := c.SendEmail(ctx, Email{DealID: 1, To: "anna@example.test", Subject: "Тема", Body: "<пароль>"}); err != nil {
		t.Fatal(err)
	}
	c.MoveStage(ctx, 1, "C5:WON")
	c.AddTimelineComment(ctx, 1, "текст")
	out := buf.String()
	for _, secret := range []string{"123456", "Secret234Pw", "anna@example.test"} {
		if strings.Contains(out, secret) {
			t.Fatalf("в логе %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"ls######", "a***@***", "МКД Тестовая 1", "2026-10-27T10:00:00Z", "COMPLETED=Y"} {
		if !strings.Contains(out, want) {
			t.Fatalf("в логе нет %q:\n%s", want, out)
		}
	}
	if err := p.CompleteRequest(ctx, 7, "что-то"); err == nil {
		t.Fatal("неизвестная ссылка на запрос — ошибка")
	}
	if err := p.CompleteRequest(ctx, 7, ""); err != nil {
		t.Fatal("без запроса закрывать нечего")
	}
}
