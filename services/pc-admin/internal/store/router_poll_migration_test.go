package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Миграция 0017 поверх базы шага 10.19: устройства остаются «присутствующими», снимки конфигурации и их причины целы,
// опрос у роутеров выключен, таблицы событий пусты, строка общего состояния планировщика есть.
func TestMigration0017KeepsDataAndKeepsPollOn(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, testBox(t))
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	saveCollect(t, s, "r1", snapshot(t0, 1, 2), runOK(t0), t0)
	if _, _, err := s.SaveRouterCollect(ctx, "r1", domain.RouterCollectSave{Outcome: okOutcome(), Run: runOK(t0)}, t0, collectRec()); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{domain.ConfigReasonManual, domain.ConfigReasonPreChange} {
		if _, err := s.db.Exec(`INSERT INTO router_config_snapshots (router_id, taken_at, last_checked_at, reason, sha256_normalized, size, content_enc)
			VALUES ('r1', ?, ?, ?, ?, 10, 'v1:x')`, formatTime(t0), formatTime(t0), reason, "sha-"+reason); err != nil {
			t.Fatal(err)
		}
	}
	// Возвращаем базу в состояние до 0017.
	for _, q := range []string{"DROP TABLE router_events", "DROP TABLE router_poll_state", "DROP TABLE router_poller_state",
		"ALTER TABLE routers DROP COLUMN poll_enabled", "DROP INDEX router_clients_present", "ALTER TABLE router_clients DROP COLUMN present", "ALTER TABLE router_clients DROP COLUMN gone_at",
		"ALTER TABLE router_clients DROP COLUMN dhcp_hostname", "ALTER TABLE router_clients DROP COLUMN lease_comment",
		"DELETE FROM schema_migrations WHERE version = '0017_router_poll'"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = s.Close()

	s2 := openAt(t, path, testBox(t))
	all := list(t, s2, ClientFilter{RouterID: "r1", Present: PresentAny})
	if len(all) != 2 {
		t.Fatalf("устройства после миграции: %d", len(all))
	}
	for _, h := range all {
		if !h.Present || h.GoneAt != nil {
			t.Fatalf("существующие устройства присутствуют: %+v", h)
		}
	}
	snaps, err := s2.ListConfigSnapshots(ctx, "r1")
	if err != nil || len(snaps) != 2 {
		t.Fatalf("снимки конфигурации: %d %v", len(snaps), err)
	}
	r, err := s2.GetRouter(ctx, "r1")
	if err != nil || !r.PollEnabled || r.NextDueAt != nil {
		t.Fatalf("опрос у существующих роутеров включён, как у опроса шага 10.18c: %+v %v", r, err)
	}
	if evs := events(t, s2, EventFilter{}); len(evs) != 0 {
		t.Fatalf("события пусты: %+v", evs)
	}
	st, err := s2.PollerState(ctx)
	if err != nil || st.Halted || st.NetworkIssue {
		t.Fatalf("общее состояние планировщика: %+v %v", st, err)
	}
	// Новая причина снимка принимается.
	if _, err := s2.db.Exec(`INSERT INTO router_config_snapshots (router_id, taken_at, last_checked_at, reason, sha256_normalized, size, content_enc)
		VALUES ('r1', ?, ?, 'post-change', 'sha-post', 10, 'v1:x')`, formatTime(t0.Add(time.Hour)), formatTime(t0.Add(time.Hour))); err != nil {
		t.Fatalf("причина post-change: %v", err)
	}
	// Повторное открытие — миграции идемпотентны.
	_ = s2.Close()
	s3 := openAt(t, path, testBox(t))
	if n := len(list(t, s3, ClientFilter{RouterID: "r1", Present: PresentAny})); n != 2 {
		t.Fatalf("после повторного открытия: %d", n)
	}
}
