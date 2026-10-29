package snapshot

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

func TestNew_Validation(t *testing.T) {
	if _, err := New(nil, time.Second, nil); err == nil {
		t.Error("без чтения: ожидалась ошибка")
	}
	if _, err := New(func(context.Context) (*ipeye.Snapshot, error) { return nil, nil }, -time.Second, nil); err == nil {
		t.Error("отрицательный срок: ожидалась ошибка")
	}
}

func TestCache_TTLRefreshInvalidate(t *testing.T) {
	ck := &clock{t: time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)}
	loads := 0
	fail := false
	c, err := New(func(context.Context) (*ipeye.Snapshot, error) {
		if fail {
			return nil, errors.New("сбой IPEYE")
		}
		loads++
		return &ipeye.Snapshot{TakenAt: ck.t}, nil
	}, 30*time.Second, ck.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	steps := []struct {
		name      string
		advance   time.Duration
		refresh   bool
		invalid   bool
		wantHit   bool
		wantLoads int
	}{
		{name: "first_read", wantLoads: 1},
		{name: "within_ttl", advance: 10 * time.Second, wantHit: true, wantLoads: 1},
		{name: "refresh", refresh: true, wantLoads: 2},
		{name: "after_refresh_cached", advance: 29 * time.Second, wantHit: true, wantLoads: 2},
		{name: "expired", advance: time.Second, wantLoads: 3},
		{name: "invalidated", invalid: true, wantLoads: 4},
	}
	for _, s := range steps {
		ck.t = ck.t.Add(s.advance)
		if s.invalid {
			c.Invalidate()
		}
		snap, hit, err := c.Get(ctx, s.refresh)
		if err != nil || snap == nil || hit != s.wantHit || loads != s.wantLoads {
			t.Fatalf("%s: hit=%v loads=%d err=%v", s.name, hit, loads, err)
		}
	}
	// Неудачное чтение не портит кэш: после ошибки refresh прежний снимок ещё жив.
	fail = true
	if _, _, err := c.Get(ctx, true); err == nil {
		t.Fatal("ожидалась ошибка чтения")
	}
	if _, hit, err := c.Get(ctx, false); err != nil || !hit {
		t.Fatalf("после ошибки ожидался прежний снимок: hit=%v err=%v", hit, err)
	}
}

func TestCache_ZeroTTLAlwaysLoads(t *testing.T) {
	loads := 0
	c, _ := New(func(context.Context) (*ipeye.Snapshot, error) {
		loads++
		return &ipeye.Snapshot{}, nil
	}, 0, nil)
	for i := 0; i < 3; i++ {
		if _, hit, err := c.Get(context.Background(), false); err != nil || hit {
			t.Fatalf("hit=%v err=%v", hit, err)
		}
	}
	if loads != 3 {
		t.Fatalf("чтений %d, ожидалось 3", loads)
	}
}
