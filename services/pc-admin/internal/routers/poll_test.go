package routers

import (
	"context"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// TestPollDue — кого автоопрос берёт в проход: не на паузе, с учётными данными и с истёкшей паузой.
func TestPollDue(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	s := &Service{o: Options{PollInterval: 30 * time.Minute, PollBackoffMax: 2 * time.Hour}}

	routers := []domain.Router{
		{ID: "ok", State: domain.RouterOK, PasswordSet: true, LastAttemptAt: ago(31 * time.Minute)},
		{ID: "fresh", State: domain.RouterOK, PasswordSet: true, LastAttemptAt: ago(5 * time.Minute)},
		{ID: "paused", State: domain.RouterPaused, PausedReason: domain.RouterPauseAuthFailed, PasswordSet: true},
		{ID: "nopass", State: domain.RouterNoPass, PasswordSet: true},
		{ID: "empty", State: domain.RouterUnchecked},
		{ID: "key", State: domain.RouterUnchecked, Access: &domain.RouterAccess{}, LastAttemptAt: ago(31 * time.Minute)},
		{ID: "failed", State: domain.RouterUnreachable, LastErrorCode: domain.RouterErrTimeout, PasswordSet: true,
			LastAttemptAt: ago(40 * time.Minute)},
		{ID: "failed-old", State: domain.RouterUnreachable, LastErrorCode: domain.RouterErrTimeout, PasswordSet: true,
			LastAttemptAt: ago(121 * time.Minute)},
		{ID: "never", State: domain.RouterUnchecked, PasswordSet: true},
	}
	got := make([]string, 0, len(routers))
	for _, r := range s.pollDue(now, routers) {
		got = append(got, r.ID)
	}
	if strings.Join(got, ",") != "ok,key,failed-old,never" {
		t.Fatalf("должники: %v", got)
	}
}

// TestPollTick — тик не чаще минуты и не реже 10 секунд.
func TestPollTick(t *testing.T) {
	for _, tc := range []struct {
		interval time.Duration
		want     time.Duration
	}{
		{30 * time.Minute, time.Minute},
		{5 * time.Minute, time.Minute},
		{2 * time.Minute, 24 * time.Second},
		{time.Minute, 12 * time.Second},
	} {
		s := &Service{o: Options{PollInterval: tc.interval}}
		if got := s.pollTick(); got != tc.want {
			t.Errorf("интервал %s: тик %s, ожидалось %s", tc.interval, got, tc.want)
		}
	}
}

// TestQuietCheckWritesNoAudit — фоновый автоопрос не забивает аудит: остаётся только первое запоминание ключа хоста.
func TestQuietCheckWritesNoAudit(t *testing.T) {
	e := newWEnv(t, nil)
	id := e.add(pwOne)
	who := Who{Actor: domain.ActorSystem, Caller: domain.CallerSystem, Quiet: true}
	if _, err := e.svc.Check(context.Background(), who, id); err != nil {
		t.Fatal(err)
	}
	if st := e.get(id).State; st != domain.RouterOK {
		t.Fatalf("проверка не прошла: %s", st)
	}
	for _, a := range e.auditActions(id) {
		if strings.HasPrefix(a, domain.ActionRouterCheck) {
			t.Fatalf("автоопрос записал аудит: %s", a)
		}
	}
}

// TestPollable — пауза, «нет пароля» и отсутствие учётных данных исключают автоопрос.
func TestPollable(t *testing.T) {
	if pollable(domain.Router{State: domain.RouterOK, PasswordSet: true}) != true {
		t.Error("роутер с паролем должен опрашиваться")
	}
	if pollable(domain.Router{State: domain.RouterOK, Access: &domain.RouterAccess{}}) != true {
		t.Error("роутер с ключом должен опрашиваться")
	}
	for _, r := range []domain.Router{
		{State: domain.RouterPaused, PausedReason: domain.RouterPauseAuthFailed, PasswordSet: true},
		{State: domain.RouterOK, PausedReason: domain.RouterPauseHostKeyMismatch, PasswordSet: true},
		{State: domain.RouterNoPass, PasswordSet: true},
		{State: domain.RouterOK},
	} {
		if pollable(r) {
			t.Errorf("не должен опрашиваться: %+v", r)
		}
	}
}
