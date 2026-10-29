package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func openTest(t *testing.T) (*Store, *fakeClock) {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)}
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "gw.db"), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, clock
}

const ttl = 24 * time.Hour

func TestOpen_MigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "gw.db") // каталога ещё нет
	for i := 0; i < 2; i++ {
		s, err := Open(context.Background(), path, nil)
		if err != nil {
			t.Fatalf("открытие %d: %v", i+1, err)
		}
		if err := s.Ping(context.Background()); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
	if _, err := Open(context.Background(), " ", nil); err == nil {
		t.Error("пустой путь — ожидалась ошибка")
	}
}

func TestBegin_NewThenReplay(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	b, err := s.Begin(ctx, "video-access", "video-access:deal:1:send-email", "h1", ttl)
	if err != nil || b.State != BeginNew {
		t.Fatalf("первый вызов: %+v, %v", b, err)
	}
	if err := s.Finish(ctx, "video-access", "video-access:deal:1:send-email",
		Response{Status: 201, Body: []byte(`{"activity_id":7}`)}, ttl); err != nil {
		t.Fatal(err)
	}
	b, err = s.Begin(ctx, "video-access", "video-access:deal:1:send-email", "h1", ttl)
	if err != nil || b.State != BeginReplay || b.Response.Status != 201 || string(b.Response.Body) != `{"activity_id":7}` {
		t.Fatalf("повтор: %+v, %v", b, err)
	}
}

func TestBegin_SameKeyOtherBody_Conflict(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, "video-access", "k:1", Response{Status: 200, Body: []byte(`{}`)}, ttl); err != nil {
		t.Fatal(err)
	}
	b, err := s.Begin(ctx, "video-access", "k:1", "h2", ttl)
	if err != nil || b.State != BeginConflict || b.Conflict == "" {
		t.Fatalf("другое тело: %+v, %v", b, err)
	}
}

func TestBegin_InProgress_Conflict(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil {
		t.Fatal(err)
	}
	b, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl)
	if err != nil || b.State != BeginConflict {
		t.Fatalf("пока выполняется: %+v, %v", b, err)
	}
}

func TestBegin_KeysAreScopedByCaller(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil {
		t.Fatal(err)
	}
	b, err := s.Begin(ctx, "parking", "k:1", "h2", ttl)
	if err != nil || b.State != BeginNew {
		t.Fatalf("другой вызывающий: %+v, %v", b, err)
	}
}

func TestRelease_AllowsRetry(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil {
		t.Fatal(err)
	}
	if err := s.Release(ctx, "video-access", "k:1"); err != nil {
		t.Fatal(err)
	}
	b, err := s.Begin(ctx, "video-access", "k:1", "h2", ttl)
	if err != nil || b.State != BeginNew {
		t.Fatalf("после освобождения: %+v, %v", b, err)
	}
	if err := s.Finish(ctx, "video-access", "other:1", Response{Status: 200}, ttl); err == nil {
		t.Error("Finish незанятого ключа — ожидалась ошибка")
	}
}

func TestBegin_KeptAtLeastTTLThenExpires(t *testing.T) {
	s, clock := openTest(t)
	ctx := context.Background()
	if _, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, "video-access", "k:1", Response{Status: 200, Body: []byte(`{"ok":1}`)}, ttl); err != nil {
		t.Fatal(err)
	}
	clock.Add(ttl - time.Minute)
	if b, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil || b.State != BeginReplay {
		t.Fatalf("через 23ч59м ключ должен храниться: %+v, %v", b, err)
	}
	clock.Add(2 * time.Minute)
	if b, err := s.Begin(ctx, "video-access", "k:1", "h1", ttl); err != nil || b.State != BeginNew {
		t.Fatalf("после срока ключ должен освободиться: %+v, %v", b, err)
	}
}

func TestTestObjects(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if ok, err := s.IsTestObject(ctx, KindDeal, 9001); err != nil || ok {
		t.Fatalf("пустой реестр: %v, %v", ok, err)
	}
	if err := s.AddTestObject(ctx, KindDeal, 9001, "video-access"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.IsTestObject(ctx, KindDeal, 9001); !ok {
		t.Error("сделка не найдена в реестре")
	}
	if ok, _ := s.IsTestObject(ctx, KindContact, 9001); ok {
		t.Error("контакт с тем же id не должен считаться тестовым")
	}
	if err := s.MarkTestObjectDeleted(ctx, KindDeal, 9001); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.IsTestObject(ctx, KindDeal, 9001); ok {
		t.Error("удалённая сделка не должна считаться тестовой")
	}
	if err := s.AddTestObject(ctx, KindDeal, 9001, "video-access"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.IsTestObject(ctx, KindDeal, 9001); !ok {
		t.Error("повторное занесение должно снять пометку удаления")
	}
}
