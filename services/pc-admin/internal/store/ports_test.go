package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func portItem(proto, addr string, port int, process string, services ...string) domain.PortEntry {
	return domain.PortEntry{Protocol: proto, Address: addr, Port: port, Process: process, Services: services}
}

func addMachines(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	for i, id := range ids {
		m := machine(id, "11.100.0."+string(rune('1'+i)))
		if err := s.CreateMachine(context.Background(), m, rec(domain.ActionMachineCreate)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStore_Ports_ReplaceAndState(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if st, err := s.GetPortsState(ctx, "0001"); err != nil || st.CollectedAt != nil || st.Count != 0 || st.ErrorCode != "" {
		t.Fatalf("до опроса: %+v %v", st, err)
	}
	inv := domain.PortInventory{Items: []domain.PortEntry{
		portItem("tcp", "0.0.0.0", 3389, "svchost", "TermService"),
		portItem("udp", "0.0.0.0", 123, "svchost", "W32Time", "Foo"),
		portItem("tcp", "127.0.0.1", 80, "app"),
	}}
	if err := s.ReplacePorts(ctx, "0001", t0, inv); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetPortsState(ctx, "0001")
	if st.CollectedAt == nil || !st.CollectedAt.Equal(t0) || st.Count != 3 || st.Truncated || st.ErrorCode != "" {
		t.Errorf("состояние: %+v", st)
	}
	items, err := s.ListPorts(ctx, "0001")
	if err != nil || len(items) != 3 {
		t.Fatalf("список: %+v %v", items, err)
	}
	// Порядок — по порту, службы сохраняются списком, пустой список — не nil-значение для JSON.
	if items[0].Port != 80 || items[1].Port != 123 || len(items[1].Services) != 2 || items[2].Services[0] != "TermService" {
		t.Errorf("порядок или службы: %+v", items)
	}
	if items[0].Services == nil {
		t.Error("пустой список служб должен быть непустым значением []")
	}

	// Новый снимок заменяет прежний целиком.
	later := t0.Add(time.Hour)
	if err := s.ReplacePorts(ctx, "0001", later, domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 8080, "x")}, Truncated: true}); err != nil {
		t.Fatal(err)
	}
	items, _ = s.ListPorts(ctx, "0001")
	st, _ = s.GetPortsState(ctx, "0001")
	if len(items) != 1 || items[0].Port != 8080 || !st.Truncated || st.Count != 1 || !st.CollectedAt.Equal(later) {
		t.Errorf("после замены: %+v %+v", items, st)
	}
	// Пустой удачный снимок очищает список.
	if err := s.ReplacePorts(ctx, "0001", later, domain.PortInventory{}); err != nil {
		t.Fatal(err)
	}
	if items, _ = s.ListPorts(ctx, "0001"); len(items) != 0 {
		t.Errorf("пустой снимок должен очищать: %+v", items)
	}
}

func TestStore_Ports_ReplaceIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	old := domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 1, "a"), portItem("tcp", "0.0.0.0", 2, "b")}}
	if err := s.ReplacePorts(ctx, "0001", t0, old); err != nil {
		t.Fatal(err)
	}
	// Дубль ключа ломает запись: прежние строки и состояние остаются.
	bad := domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 9, "n"), portItem("tcp", "0.0.0.0", 9, "n"), portItem("tcp", "0.0.0.0", 10, "n")}}
	if err := s.ReplacePorts(ctx, "0001", t0.Add(time.Hour), bad); err == nil {
		t.Fatal("ожидалась ошибка записи")
	}
	items, _ := s.ListPorts(ctx, "0001")
	st, _ := s.GetPortsState(ctx, "0001")
	if len(items) != 2 || items[0].Port != 1 || st.Count != 2 || !st.CollectedAt.Equal(t0) {
		t.Errorf("прежний снимок должен остаться: %+v %+v", items, st)
	}
}

func TestStore_Ports_ErrorKeepsSnapshot(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if err := s.MarkPortsError(ctx, "0001", "unreachable"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetPortsState(ctx, "0001"); st.ErrorCode != "unreachable" || st.CollectedAt != nil {
		t.Errorf("ошибка до первого опроса: %+v", st)
	}
	_ = s.ReplacePorts(ctx, "0001", t0, domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 1, "a")}})
	if st, _ := s.GetPortsState(ctx, "0001"); st.ErrorCode != "" {
		t.Errorf("удачный опрос снимает причину: %+v", st)
	}
	if err := s.MarkPortsError(ctx, "0001", "auth_failed"); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetPortsState(ctx, "0001")
	items, _ := s.ListPorts(ctx, "0001")
	if st.ErrorCode != "auth_failed" || st.Count != 1 || st.CollectedAt == nil || !st.CollectedAt.Equal(t0) || len(items) != 1 {
		t.Errorf("снимок должен остаться: %+v %+v", st, items)
	}
	if err := s.MarkPortsError(ctx, "none", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("MarkPortsError: %v", err)
	}
	if err := s.ReplacePorts(ctx, "none", t0, domain.PortInventory{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplacePorts: %v", err)
	}
}

func TestStore_Ports_FindAndCascade(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	group := "Бухгалтерия"
	addMachines(t, s, "0001", "0002", "0003")
	if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Group: &group}, t0, rec(domain.ActionMachineUpdate)); err != nil {
		t.Fatal(err)
	}

	_ = s.ReplacePorts(ctx, "0001", t0, domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 3389, "svchost"), portItem("udp", "0.0.0.0", 3389, "svchost")}})
	_ = s.ReplacePorts(ctx, "0002", t0, domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "127.0.0.1", 3389, "x")}})
	_ = s.ReplacePorts(ctx, "0003", t0, domain.PortInventory{Items: []domain.PortEntry{portItem("tcp", "0.0.0.0", 8080, "y")}})

	all, err := s.PortMachines(ctx, 3389, "")
	if err != nil || len(all) != 3 || all[0].ID != "0001" || all[0].Group == nil || *all[0].Group != group {
		t.Fatalf("все протоколы: %+v %v", all, err)
	}
	tcp, _ := s.PortMachines(ctx, 3389, "tcp")
	if len(tcp) != 2 {
		t.Errorf("tcp: %+v", tcp)
	}
	if none, _ := s.PortMachines(ctx, 9999, ""); len(none) != 0 || none == nil {
		t.Errorf("пусто должно быть пустым списком: %+v", none)
	}

	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if items, _ := s.ListPorts(ctx, "0001"); len(items) != 0 {
		t.Errorf("снимок удалённой машины: %+v", items)
	}
	if st, _ := s.GetPortsState(ctx, "0001"); st.CollectedAt != nil || st.Count != 0 {
		t.Errorf("состояние удалённой машины: %+v", st)
	}
	if left, _ := s.PortMachines(ctx, 3389, ""); len(left) != 1 || left[0].ID != "0002" {
		t.Errorf("после удаления: %+v", left)
	}
}

func fwRule(name, display, dir string) domain.FirewallRule {
	return domain.FirewallRule{Name: name, DisplayName: display, Direction: dir, Action: "allow", Enabled: true,
		Profile: "any", Protocol: "tcp", LocalPorts: "80", RemotePorts: "any", Program: "app.exe", Group: "g"}
}

func TestStore_Firewall_ReplaceAndState(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if st, err := s.GetFirewallState(ctx, "0001"); err != nil || st.CollectedAt != nil {
		t.Fatalf("до опроса: %+v %v", st, err)
	}
	snap := domain.FirewallSnapshot{
		Profiles: []domain.FirewallProfile{
			{Profile: "public", Enabled: true, DefaultInbound: "block", DefaultOutbound: "allow"},
			{Profile: "domain", Enabled: false, DefaultInbound: "allow", DefaultOutbound: "allow"},
		},
		Rules: []domain.FirewallRule{fwRule("{B}", "B rule", "inbound"), fwRule("{A}", "A rule", "outbound")},
	}
	if err := s.ReplaceFirewall(ctx, "0001", t0, snap); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetFirewallState(ctx, "0001")
	if st.CollectedAt == nil || st.Count != 2 || st.Truncated || st.ErrorCode != "" {
		t.Errorf("состояние: %+v", st)
	}
	profiles, rules, err := s.ListFirewall(ctx, "0001")
	if err != nil || len(profiles) != 2 || profiles[0].Profile != "domain" || profiles[0].Enabled || profiles[1].Profile != "public" {
		t.Fatalf("профили: %+v %v", profiles, err)
	}
	if len(rules) != 2 || rules[0].Program != "app.exe" || !rules[0].Enabled {
		t.Errorf("правила: %+v", rules)
	}

	// Замена целиком и пометка обрезанного.
	if err := s.ReplaceFirewall(ctx, "0001", t0.Add(time.Hour), domain.FirewallSnapshot{Rules: []domain.FirewallRule{fwRule("{C}", "C", "inbound")}, Truncated: true}); err != nil {
		t.Fatal(err)
	}
	profiles, rules, _ = s.ListFirewall(ctx, "0001")
	st, _ = s.GetFirewallState(ctx, "0001")
	if len(profiles) != 0 || len(rules) != 1 || !st.Truncated || st.Count != 1 {
		t.Errorf("после замены: %+v %+v %+v", profiles, rules, st)
	}
}

func TestStore_Firewall_AtomicAndErrors(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	good := domain.FirewallSnapshot{
		Profiles: []domain.FirewallProfile{{Profile: "domain", Enabled: true, DefaultInbound: "block", DefaultOutbound: "allow"}},
		Rules:    []domain.FirewallRule{fwRule("{A}", "A", "inbound")},
	}
	if err := s.ReplaceFirewall(ctx, "0001", t0, good); err != nil {
		t.Fatal(err)
	}
	// Дубль имени правила — запись падает, прежние профили и правила остаются.
	bad := domain.FirewallSnapshot{
		Profiles: []domain.FirewallProfile{{Profile: "public", Enabled: true, DefaultInbound: "allow", DefaultOutbound: "allow"}},
		Rules:    []domain.FirewallRule{fwRule("{X}", "X", "inbound"), fwRule("{X}", "X", "inbound")},
	}
	if err := s.ReplaceFirewall(ctx, "0001", t0.Add(time.Hour), bad); err == nil {
		t.Fatal("ожидалась ошибка записи")
	}
	profiles, rules, _ := s.ListFirewall(ctx, "0001")
	st, _ := s.GetFirewallState(ctx, "0001")
	if len(profiles) != 1 || profiles[0].Profile != "domain" || len(rules) != 1 || rules[0].Name != "{A}" || !st.CollectedAt.Equal(t0) {
		t.Errorf("прежний снимок должен остаться: %+v %+v %+v", profiles, rules, st)
	}

	if err := s.MarkFirewallError(ctx, "0001", "script_failed"); err != nil {
		t.Fatal(err)
	}
	st, _ = s.GetFirewallState(ctx, "0001")
	_, rules, _ = s.ListFirewall(ctx, "0001")
	if st.ErrorCode != "script_failed" || st.Count != 1 || len(rules) != 1 {
		t.Errorf("ошибка не должна стирать снимок: %+v %+v", st, rules)
	}
	if err := s.MarkFirewallError(ctx, "none", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("MarkFirewallError: %v", err)
	}
	if err := s.ReplaceFirewall(ctx, "none", t0, domain.FirewallSnapshot{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceFirewall: %v", err)
	}

	// Каскад.
	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	profiles, rules, _ = s.ListFirewall(ctx, "0001")
	if len(profiles) != 0 || len(rules) != 0 {
		t.Errorf("каскад: %+v %+v", profiles, rules)
	}
}
