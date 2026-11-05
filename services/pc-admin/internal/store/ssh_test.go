package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func sampleSystem(host string) *domain.SystemStatus {
	st := &domain.SystemStatus{Hostname: host, Disks: []domain.DiskStatus{{Letter: "C:", SizeBytes: 100, FreeBytes: 50}},
		Network: []domain.AdapterStatus{{IPv4: []string{"11.100.0.1"}, MAC: "AA:BB"}}, BootTime: t0}
	st.OS.Name = "Windows"
	return st
}

func TestStore_SaveStatus(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec("a")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.GetStatus(ctx, "0001"); err != nil || ok {
		t.Fatalf("снимка ещё нет: ok=%v err=%v", ok, err)
	}

	// Удачный опрос: снимок с характеристиками, online и last_seen_at в машине.
	ok1 := domain.MachineStatus{MachineID: "0001", CollectedAt: t0, Online: true, System: sampleSystem("PC1")}
	if err := s.SaveStatus(ctx, ok1); err != nil {
		t.Fatal(err)
	}
	m, _ := s.GetMachine(ctx, "0001")
	if m.Online == nil || !*m.Online || m.LastSeenAt == nil || !m.LastSeenAt.Equal(t0) {
		t.Fatalf("машина после удачного опроса: %+v", m)
	}

	// Неудачный опрос: online=false, код причины, прежние характеристики и last_seen_at остаются.
	later := t0.Add(time.Hour)
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0001", CollectedAt: later, ErrorCode: "ssh_unreachable"}); err != nil {
		t.Fatal(err)
	}
	st, ok, err := s.GetStatus(ctx, "0001")
	if err != nil || !ok || st.Online || st.ErrorCode != "ssh_unreachable" || !st.CollectedAt.Equal(later) ||
		st.System == nil || st.System.Hostname != "PC1" {
		t.Fatalf("снимок после неудачи: %+v ok=%v err=%v", st, ok, err)
	}
	m, _ = s.GetMachine(ctx, "0001")
	if m.Online == nil || *m.Online || m.LastSeenAt == nil || !m.LastSeenAt.Equal(t0) {
		t.Errorf("машина после неудачи: %+v", m)
	}

	// Новая удача обновляет характеристики и очищает код причины.
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0001", CollectedAt: later, Online: true, System: sampleSystem("PC1-new")}); err != nil {
		t.Fatal(err)
	}
	if st, _, _ = s.GetStatus(ctx, "0001"); st.ErrorCode != "" || st.System.Hostname != "PC1-new" {
		t.Errorf("после новой удачи: %+v", st)
	}

	// Снимок пропадает вместе с машиной; снимок несуществующей машины — ErrNotFound.
	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetStatus(ctx, "0001"); ok {
		t.Error("снимок должен удаляться вместе с машиной")
	}
	if err := s.SaveStatus(ctx, ok1); !errors.Is(err, ErrNotFound) {
		t.Errorf("снимок несуществующей машины: %v", err)
	}
}

func TestStore_HostKeyAndKeyInstalled(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateMachine(ctx, machine("0001", "11.100.0.1"), rec("a")); err != nil {
		t.Fatal(err)
	}
	if pinned, err := s.PinHostKey(ctx, "0001", "SHA256:first"); err != nil || !pinned {
		t.Fatalf("первое запоминание: %v %v", pinned, err)
	}
	// Запомненный отпечаток не перезаписывается вторым подключением (TOFU).
	if pinned, err := s.PinHostKey(ctx, "0001", "SHA256:second"); err != nil || pinned {
		t.Fatalf("повторное запоминание: %v %v", pinned, err)
	}
	if m, _ := s.GetMachine(ctx, "0001"); m.SSHHostKeySHA256 != "SHA256:first" {
		t.Errorf("отпечаток: %q", m.SSHHostKeySHA256)
	}

	if err := s.ClearHostKey(ctx, "0001", t0, rec(domain.ActionForgetHostKey)); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetMachine(ctx, "0001"); m.SSHHostKeySHA256 != "" {
		t.Errorf("отпечаток не сброшен: %q", m.SSHHostKeySHA256)
	}
	if err := s.ClearHostKey(ctx, "9999", t0, rec(domain.ActionForgetHostKey)); !errors.Is(err, ErrNotFound) {
		t.Errorf("сброс у неизвестной машины: %v", err)
	}

	if m, _ := s.GetMachine(ctx, "0001"); m.SSHKeyInstalled {
		t.Fatal("по умолчанию ключ не установлен")
	}
	if err := s.MarkKeyInstalled(ctx, "0001", t0, rec(domain.ActionInstallKey)); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetMachine(ctx, "0001"); !m.SSHKeyInstalled {
		t.Error("флаг ssh_key_installed не поставлен")
	}
	if err := s.MarkKeyInstalled(ctx, "9999", t0, rec(domain.ActionInstallKey)); !errors.Is(err, ErrNotFound) {
		t.Errorf("отметка у неизвестной машины: %v", err)
	}
	// Аудит записан в той же транзакции, что и изменение; при ошибке — не записан.
	entries, err := s.ListAudit(ctx, AuditFilter{MachineID: "9999", Limit: 10})
	if err != nil || len(entries) != 0 {
		t.Errorf("аудит неудавшихся изменений: %v %v", entries, err)
	}
}
