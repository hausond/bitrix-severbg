package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/services/max-gateway/internal/domain"
)

// Все данные в тестах выдуманы: только адреса и подъезды панелей.

var fixedNow = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "t.db"),
		func() time.Time { return fixedNow })
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sampleStatus() domain.Status {
	return domain.Status{
		Device:   domain.Device{ID: "iw-10-0-0-5", Kind: domain.KindDomophone, Site: "МКД Тестовая 1", Entrance: "подъезд 1", Host: "10.0.0.5"},
		State:    domain.StateDown,
		Fail:     3,
		OK:       0,
		LastErr:  "нет связи",
		Changed:  fixedNow.Add(-time.Hour),
		LastOK:   fixedNow.Add(-2 * time.Hour),
		Notified: fixedNow.Add(-30 * time.Minute),
	}
}

func TestOpen_AppliesMigrationsAndPing(t *testing.T) {
	s := openTest(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if _, err := Open(context.Background(), "   ", nil); err == nil {
		t.Error("пустой путь — ожидалась ошибка")
	}
}

func TestOpen_Pragmas(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()

	var journal string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if journal != "wal" {
		t.Errorf("journal_mode = %q, ожидалось wal", journal)
	}

	var busy int
	if err := s.db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busy != 5000 {
		t.Errorf("busy_timeout = %d, ожидалось 5000", busy)
	}

	var fk int
	if err := s.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, ожидалось 1", fk)
	}
}

func TestSaveStatus_RoundTrip(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	want := sampleStatus()
	if err := s.SaveStatus(ctx, want, fixedNow); err != nil {
		t.Fatalf("SaveStatus: %v", err)
	}
	got, err := s.Statuses(ctx)
	if err != nil {
		t.Fatalf("Statuses: %v", err)
	}
	st, ok := got[want.Device.ID]
	if !ok {
		t.Fatalf("панель %s не найдена: %+v", want.Device.ID, got)
	}
	if st.State != want.State || st.Fail != want.Fail || st.OK != want.OK || st.LastErr != want.LastErr {
		t.Errorf("поля статуса: %+v, ожидалось %+v", st, want)
	}
	if !st.Changed.Equal(want.Changed) || !st.LastOK.Equal(want.LastOK) || !st.Notified.Equal(want.Notified) {
		t.Errorf("время статуса: changed=%v last_ok=%v notified=%v", st.Changed, st.LastOK, st.Notified)
	}
	if st.Device != want.Device {
		t.Errorf("панель: %+v, ожидалось %+v", st.Device, want.Device)
	}
}

func TestSaveStatus_Upsert(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	want := sampleStatus()
	if err := s.SaveStatus(ctx, want, fixedNow); err != nil {
		t.Fatal(err)
	}
	want.State = domain.StateUp
	want.Fail = 0
	want.OK = 2
	want.LastErr = ""
	if err := s.SaveStatus(ctx, want, fixedNow); err != nil {
		t.Fatal(err)
	}
	got, err := s.Statuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("после повторного сохранения записей %d, ожидалось 1", len(got))
	}
	if got[want.Device.ID].State != domain.StateUp || got[want.Device.ID].OK != 2 {
		t.Errorf("upsert не обновил состояние: %+v", got[want.Device.ID])
	}
}

func TestMarkNotified(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	want := sampleStatus()
	if err := s.SaveStatus(ctx, want, fixedNow); err != nil {
		t.Fatal(err)
	}
	at := fixedNow.Add(15 * time.Minute)
	if err := s.MarkNotified(ctx, want.Device.ID, at); err != nil {
		t.Fatalf("MarkNotified: %v", err)
	}
	got, err := s.Statuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got[want.Device.ID].Notified.Equal(at) {
		t.Errorf("Notified = %v, ожидалось %v", got[want.Device.ID].Notified, at)
	}
}

func TestDropMissing(t *testing.T) {
	ctx := context.Background()
	mk := func(t *testing.T, s *Store, ids ...string) {
		t.Helper()
		for _, id := range ids {
			st := sampleStatus()
			st.Device.ID = id
			st.Device.Host = "10.0.0.9"
			if err := s.SaveStatus(ctx, st, fixedNow); err != nil {
				t.Fatalf("SaveStatus %s: %v", id, err)
			}
		}
	}
	ids := func(got map[string]domain.Status) map[string]bool {
		out := map[string]bool{}
		for id := range got {
			out[id] = true
		}
		return out
	}

	t.Run("keeps_listed_removes_others", func(t *testing.T) {
		s := openTest(t)
		mk(t, s, "a", "b", "c")
		if err := s.DropMissing(ctx, []string{"b", "c", "d"}); err != nil {
			t.Fatalf("DropMissing: %v", err)
		}
		got, err := s.Statuses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"b": true, "c": true}
		if len(got) != len(want) || !ids(got)["b"] || !ids(got)["c"] {
			t.Errorf("осталось %v, ожидалось %v", ids(got), want)
		}
	})

	t.Run("empty_keep_clears_all", func(t *testing.T) {
		s := openTest(t)
		mk(t, s, "a", "b")
		if err := s.DropMissing(ctx, nil); err != nil {
			t.Fatalf("DropMissing(nil): %v", err)
		}
		got, err := s.Statuses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("пустой keep должен очищать всё, осталось %v", ids(got))
		}
	})
}

func TestAlerts_OrderAndLimit(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		rec := AlertRecord{
			TS:       fixedNow.Add(time.Duration(i) * time.Minute),
			DeviceID: "iw-10-0-0-5",
			Site:     "МКД Тестовая 1",
			Entrance: "подъезд 1",
			Host:     "10.0.0.5",
			Kind:     domain.EventDown,
			Sent:     i%2 == 0,
		}
		if err := s.AddAlert(ctx, rec); err != nil {
			t.Fatalf("AddAlert %d: %v", i, err)
		}
	}
	got, err := s.Alerts(ctx, 10)
	if err != nil {
		t.Fatalf("Alerts: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("оповещений %d, ожидалось 3", len(got))
	}
	// Свежие сверху: последняя запись идёт первой.
	if !got[0].TS.Equal(fixedNow.Add(2 * time.Minute)) {
		t.Errorf("порядок: %v", got[0].TS)
	}
	if !got[0].Sent {
		t.Error("для i=2 ожидалось sent=true")
	}
	if got[1].Sent {
		t.Error("для i=1 ожидалось sent=false")
	}

	limited, err := s.Alerts(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 2 {
		t.Errorf("limit=2 вернул %d записей", len(limited))
	}
	if !limited[0].TS.Equal(fixedNow.Add(2 * time.Minute)) {
		t.Errorf("limit: первая запись %v", limited[0].TS)
	}
}

func TestAlertStats_EmptyAndWindow(t *testing.T) {
	ctx := context.Background()

	t.Run("empty_base", func(t *testing.T) {
		s := openTest(t)
		got, err := s.AlertStats(ctx, 30)
		if err != nil {
			t.Fatalf("AlertStats: %v", err)
		}
		if got.Total != 0 || got.Down != 0 || got.Up != 0 || got.Sent != 0 || got.Failed != 0 {
			t.Errorf("на пустой базе ожидались нули: %+v", got)
		}
		if !got.LastAlertAt.IsZero() || !got.LastSentAt.IsZero() {
			t.Errorf("на пустой базе времена должны быть нулевыми: %+v", got)
		}
		if got.WindowDays != 30 {
			t.Errorf("WindowDays = %d, ожидалось 30", got.WindowDays)
		}
	})

	t.Run("counts_and_times", func(t *testing.T) {
		s := openTest(t)
		records := []AlertRecord{
			{TS: fixedNow.Add(-2 * time.Hour), DeviceID: "a", Kind: domain.EventDown, Sent: true},
			{TS: fixedNow.Add(-1 * time.Hour), DeviceID: "b", Kind: domain.EventDown, Sent: false},
			{TS: fixedNow.Add(-30 * time.Minute), DeviceID: "c", Kind: domain.EventUp, Sent: true},
		}
		for i, rec := range records {
			if err := s.AddAlert(ctx, rec); err != nil {
				t.Fatalf("AddAlert %d: %v", i, err)
			}
		}
		got, err := s.AlertStats(ctx, 30)
		if err != nil {
			t.Fatalf("AlertStats: %v", err)
		}
		if got.Total != 3 || got.Down != 2 || got.Up != 1 || got.Sent != 2 || got.Failed != 1 {
			t.Errorf("счётчики: %+v", got)
		}
		if !got.LastAlertAt.Equal(records[2].TS) {
			t.Errorf("LastAlertAt = %v, ожидалось %v", got.LastAlertAt, records[2].TS)
		}
		if !got.LastSentAt.Equal(records[2].TS) {
			t.Errorf("LastSentAt = %v, ожидалось %v", got.LastSentAt, records[2].TS)
		}
	})

	t.Run("window_filter", func(t *testing.T) {
		s := openTest(t)
		recent := AlertRecord{TS: fixedNow.Add(-time.Hour), DeviceID: "a", Kind: domain.EventDown, Sent: true}
		old := AlertRecord{TS: fixedNow.Add(-40 * 24 * time.Hour), DeviceID: "b", Kind: domain.EventUp, Sent: true}
		for _, rec := range []AlertRecord{recent, old} {
			if err := s.AddAlert(ctx, rec); err != nil {
				t.Fatalf("AddAlert: %v", err)
			}
		}
		got, err := s.AlertStats(ctx, 30)
		if err != nil {
			t.Fatalf("AlertStats: %v", err)
		}
		if got.Total != 1 || got.Down != 1 || got.Up != 0 {
			t.Errorf("запись старше окна не должна учитываться: %+v", got)
		}
		if !got.LastAlertAt.Equal(recent.TS) {
			t.Errorf("LastAlertAt = %v, ожидалось %v", got.LastAlertAt, recent.TS)
		}
	})

	t.Run("default_window", func(t *testing.T) {
		s := openTest(t)
		got, err := s.AlertStats(ctx, 0)
		if err != nil {
			t.Fatalf("AlertStats: %v", err)
		}
		if got.WindowDays != 30 {
			t.Errorf("days<=0 должен давать окно 30, получено %d", got.WindowDays)
		}
	})
}

func TestAddRun_LastRun(t *testing.T) {
	ctx := context.Background()

	t.Run("empty_base", func(t *testing.T) {
		s := openTest(t)
		rec, ok, err := s.LastRun(ctx)
		if err != nil {
			t.Fatalf("LastRun: %v", err)
		}
		if ok {
			t.Errorf("на пустой базе ok=false, получено %+v", rec)
		}
	})

	t.Run("after_add", func(t *testing.T) {
		s := openTest(t)
		want := RunRecord{
			StartedAt:  fixedNow,
			FinishedAt: fixedNow.Add(5 * time.Second),
			Total:      4,
			Up:         3,
			Down:       1,
			Events:     1,
			Sent:       1,
			Error:      "",
		}
		if err := s.AddRun(ctx, want); err != nil {
			t.Fatalf("AddRun: %v", err)
		}
		got, ok, err := s.LastRun(ctx)
		if err != nil {
			t.Fatalf("LastRun: %v", err)
		}
		if !ok {
			t.Fatal("ok=true после записи цикла")
		}
		if !got.StartedAt.Equal(want.StartedAt) || !got.FinishedAt.Equal(want.FinishedAt) ||
			got.Total != want.Total || got.Up != want.Up || got.Down != want.Down ||
			got.Events != want.Events || got.Sent != want.Sent || got.Error != want.Error {
			t.Errorf("LastRun = %+v, ожидалось %+v", got, want)
		}
	})
}

func TestAlertSettings_DefaultsAndRoundTrip(t *testing.T) {
	ctx := context.Background()

	t.Run("defaults_on_empty", func(t *testing.T) {
		s := openTest(t)
		def := AlertSettings{Enabled: true, DownAfterSeconds: 1200, ConfirmOK: 2}
		got, err := s.LoadAlertSettings(ctx, def)
		if err != nil {
			t.Fatalf("LoadAlertSettings: %v", err)
		}
		if got != def {
			t.Errorf("на пустой базе ожидались defaults: %+v, получено %+v", def, got)
		}
	})

	t.Run("saved_values_win", func(t *testing.T) {
		s := openTest(t)
		saved := AlertSettings{Enabled: false, DownAfterSeconds: 300, ConfirmOK: 4}
		if err := s.SaveAlertSettings(ctx, saved); err != nil {
			t.Fatalf("SaveAlertSettings: %v", err)
		}
		got, err := s.LoadAlertSettings(ctx, AlertSettings{Enabled: true, DownAfterSeconds: 1200, ConfirmOK: 2})
		if err != nil {
			t.Fatalf("LoadAlertSettings: %v", err)
		}
		if got != saved {
			t.Errorf("ожидалось %+v, получено %+v", saved, got)
		}
	})

	t.Run("partial_settings_keep_defaults", func(t *testing.T) {
		s := openTest(t)
		// Сохраняем только флаги, оставив пороги пустыми: при чтении с defaults
		// недостающие ключи берутся из defaults.
		if err := s.SaveAlertSettings(ctx, AlertSettings{Enabled: true, DownAfterSeconds: 600, ConfirmOK: 6}); err != nil {
			t.Fatal(err)
		}
		got, err := s.LoadAlertSettings(ctx, AlertSettings{Enabled: false, DownAfterSeconds: 60, ConfirmOK: 1})
		if err != nil {
			t.Fatal(err)
		}
		if !got.Enabled || got.DownAfterSeconds != 600 || got.ConfirmOK != 6 {
			t.Errorf("ожидалось {true 600 6}, получено %+v", got)
		}
	})
}

// Реестр камер: найденное автоисточником вносится выключенным; повторный прогон
// не дублирует, не включает и обновляет описательные поля (вид/метку), не задевая
// подтверждение; вручную заведённое включается сразу; удаление убирает запись.
func TestRegistry_DiscoverConfirmEnableDelete(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()

	discovered := []domain.Device{
		{ID: "cam-192-0-2-1", Kind: domain.KindCamera, Label: "Cam1", Host: "192.0.2.1"},
		{ID: "ipeye-abc", Kind: domain.KindCloudCamera, Label: "Камера", Devcode: "abc"},
	}
	if err := s.UpsertDiscovered(ctx, discovered, fixedNow); err != nil {
		t.Fatalf("UpsertDiscovered: %v", err)
	}
	entries, err := s.RegistryEntries(ctx)
	if err != nil {
		t.Fatalf("RegistryEntries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("записей %d, ожидалось 2: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Enabled {
			t.Errorf("найденная запись должна быть выключена: %+v", e)
		}
		if e.Source != RegistryAuto {
			t.Errorf("источник = %q, ожидалось auto", e.Source)
		}
	}
	// Повторный прогон не дублирует и не включает.
	if err := s.UpsertDiscovered(ctx, discovered, fixedNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	entries, _ = s.RegistryEntries(ctx)
	if len(entries) != 2 {
		t.Fatalf("после повторного прогона записей %d, ожидалось 2", len(entries))
	}
	for _, e := range entries {
		if e.Enabled {
			t.Errorf("повторный прогон не должен включать запись: %+v", e)
		}
	}
	// Подтверждение: включаем — запись попадает в мониторинг; авто-запись обновляет
	// описательные поля (вид/метку), не задевая подтверждение.
	ok, err := s.SetRegistryEnabled(ctx, "cam-192-0-2-1", true, fixedNow)
	if err != nil || !ok {
		t.Fatalf("SetRegistryEnabled: ok=%v err=%v", ok, err)
	}
	if err := s.UpsertDiscovered(ctx, []domain.Device{
		{ID: "cam-192-0-2-1", Kind: domain.KindGatewayCamera, Label: "Новое имя", Host: "192.0.2.1"},
	}, fixedNow.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := s.RegistryEntryByID(ctx, "cam-192-0-2-1"); e.Kind != domain.KindGatewayCamera || e.Label != "Новое имя" || !e.Enabled {
		t.Errorf("авто-запись не обновила вид/метку или потеряла подтверждение: %+v", e)
	}
	devices, err := s.EnabledDevices(ctx)
	if err != nil {
		t.Fatalf("EnabledDevices: %v", err)
	}
	if len(devices) != 1 || devices[0].ID != "cam-192-0-2-1" {
		t.Fatalf("включённые устройства: %+v", devices)
	}

	// Ручная запись включается сразу.
	if err := s.UpsertManual(ctx, RegistryEntry{
		ID: "cam-192-0-2-9", Kind: domain.KindCamera, Label: "Ручная", Host: "192.0.2.9", Enabled: true,
	}, fixedNow); err != nil {
		t.Fatalf("UpsertManual: %v", err)
	}
	got, found, err := s.RegistryEntryByID(ctx, "cam-192-0-2-9")
	if err != nil || !found {
		t.Fatalf("RegistryEntryByID: found=%v err=%v", found, err)
	}
	if !got.Enabled || got.Source != RegistryManual {
		t.Errorf("ручная запись: %+v", got)
	}

	// Удаление.
	ok, err = s.DeleteRegistry(ctx, "cam-192-0-2-9")
	if err != nil || !ok {
		t.Fatalf("DeleteRegistry: ok=%v err=%v", ok, err)
	}
	if _, found, _ := s.RegistryEntryByID(ctx, "cam-192-0-2-9"); found {
		t.Error("запись не удалена")
	}

	// Включение несуществующей записи — ok=false.
	if ok, _ := s.SetRegistryEnabled(ctx, "нет-такой", true, fixedNow); ok {
		t.Error("включение несуществующей записи должно вернуть false")
	}
}
