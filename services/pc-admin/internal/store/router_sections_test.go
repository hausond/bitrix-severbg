package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

const secretConfigLine = "/ip address add address=198.51.100.77/24 comment=\"Петров Пётр\""

func configRec() domain.AuditRecord {
	return domain.AuditRecord{Actor: "tester", Caller: "test", Action: domain.ActionRouterConfigSnapshot, Result: domain.ResultOK}
}

func saveConfig(t *testing.T, s *Store, id, text string, keep int, now time.Time) *domain.ConfigSnapshot {
	t.Helper()
	_, snap, err := s.SaveRouterConfig(context.Background(), id, okOutcome(),
		&domain.ConfigSave{Reason: domain.ConfigReasonManual, Content: text, ROSVersion: "7.14", Keep: keep}, now, configRec())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// В базе нет открытого текста конфигурации; расшифровывается тем же ключом.
func TestConfigEncryptedAtRest(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	snap := saveConfig(t, s, "r1", "# header\n"+secretConfigLine, 5, t0)
	var enc string
	if err := s.db.QueryRow("SELECT content_enc FROM router_config_snapshots WHERE id = ?", snap.ID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"198.51.100.77", "Петров", "ip address"} {
		if strings.Contains(enc, leak) {
			t.Fatalf("в базе открытый текст: %q", leak)
		}
	}
	if !strings.HasPrefix(enc, "v1:") {
		t.Fatalf("ожидалось шифрованное значение: %.10s", enc)
	}
	got, err := s.GetConfigSnapshot(context.Background(), "r1", snap.ID)
	if err != nil || !strings.Contains(got.Content, "198.51.100.77") || got.Size != len("# header\n"+secretConfigLine) {
		t.Fatalf("чтение: %+v err=%v", got, err)
	}
	if got.SHA256 != ConfigHash("# other header\n"+secretConfigLine) {
		t.Fatal("хеш считается по нормализованному тексту")
	}
}

func TestConfigWithoutKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, nil)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), "")
	_, _, err := s.SaveRouterConfig(context.Background(), "r1", okOutcome(), &domain.ConfigSave{Reason: domain.ConfigReasonManual, Content: "x"}, t0, configRec())
	if !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("без ключа конфигурацию не сохранить: %v", err)
	}
}

func TestConfigKeepLastAndCascade(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	for i := 0; i < 6; i++ {
		saveConfig(t, s, "r1", strings.Repeat("x", i+1), 3, t0.Add(time.Duration(i)*time.Minute))
	}
	list, err := s.ListConfigSnapshots(context.Background(), "r1")
	if err != nil || len(list) != 3 || list[0].Size != 6 || list[2].Size != 4 {
		t.Fatalf("список: %+v err=%v", list, err)
	}
	if list[0].Content != "" {
		t.Fatal("список не содержит текст")
	}
	if err := s.DeleteRouter(context.Background(), "r1", t0, domain.AuditRecord{Actor: "t", Action: domain.ActionRouterDelete, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = s.db.QueryRow("SELECT count(*) FROM router_config_snapshots").Scan(&n)
	if n != 0 {
		t.Fatalf("версии должны удаляться вместе с роутером: %d", n)
	}
}

func TestConfigReadErrors(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	if _, err := s.GetConfigSnapshot(context.Background(), "r1", 999); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("нет версии: %v", err)
	}
	if _, err := s.ListConfigSnapshots(context.Background(), "nope"); !errors.Is(err, ErrRouterNotFound) {
		t.Fatalf("нет роутера: %v", err)
	}
	// Версия другого роутера не читается по чужому id.
	mustCreateRouter(t, s, newRouter("r2", "203.0.113.2", 22), rtPwOne)
	other := saveConfig(t, s, "r2", "text", 3, t0)
	if _, err := s.GetConfigSnapshot(context.Background(), "r1", other.ID); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("чужая версия: %v", err)
	}
}

func TestSectionsCascadeAndOrder(t *testing.T) {
	s := open(t)
	mustCreateRouter(t, s, newRouter("r1", "203.0.113.1", 22), rtPwOne)
	secs := []domain.RouterSectionSave{
		{Section: domain.SectionUsers, OK: true, Data: []byte(`{"users":[]}`)},
		{Section: domain.SectionInterfaces, OK: true, Data: []byte(`{"interfaces":[]}`)},
	}
	if _, _, err := s.SaveRouterCollect(context.Background(), "r1", domain.RouterCollectSave{Outcome: okOutcome(), Run: runOK(t0), Sections: secs}, t0, collectRec()); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListRouterSections(context.Background(), "r1")
	if err != nil || len(list) != 2 || list[0].Section != domain.SectionInterfaces || list[1].Section != domain.SectionUsers {
		t.Fatalf("порядок разделов: %+v err=%v", list, err)
	}
	if err := s.DeleteRouter(context.Background(), "r1", t0, domain.AuditRecord{Actor: "t", Action: domain.ActionRouterDelete, Result: domain.ResultOK}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = s.db.QueryRow("SELECT count(*) FROM router_sections").Scan(&n)
	if n != 0 {
		t.Fatalf("разделы должны удаляться вместе с роутером: %d", n)
	}
}
