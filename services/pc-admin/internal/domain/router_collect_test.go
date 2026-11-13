package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var mergeNow = time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)

func secs(n int64) *int64 { return &n }

func TestNormalizeMAC(t *testing.T) {
	for in, want := range map[string]string{
		"aa:bb:cc:00:00:01":   "AA:BB:CC:00:00:01",
		"AA-BB-CC-00-00-01":   "AA:BB:CC:00:00:01",
		"aabbcc000001":        "AA:BB:CC:00:00:01",
		" AA:BB:CC:00:00:01 ": "AA:BB:CC:00:00:01",
	} {
		if got, ok := NormalizeMAC(in); !ok || got != want {
			t.Errorf("NormalizeMAC(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "AA:BB", "AA:BB:CC:00:00:0", "AA:BB:CC:00:00:01:02", "GG:BB:CC:00:00:01", "AA::BB:CC:00:00:01", ":AA:BB:CC:00:00:01"} {
		if got, ok := NormalizeMAC(in); ok {
			t.Errorf("NormalizeMAC(%q) = %q; ожидался отказ", in, got)
		}
	}
}

func merge(raw RawSnapshot, o MergeOptions) RouterSnapshot {
	o.Now = mergeNow
	return MergeSnapshot(raw, 15*time.Minute, o)
}

func byMAC(s RouterSnapshot, mac string) (RouterClient, bool) {
	for _, c := range s.Clients {
		if c.MAC == mac {
			return c, true
		}
	}
	return RouterClient{}, false
}

func TestMergeActiveRule(t *testing.T) {
	raw := RawSnapshot{
		Leases: []RawLease{
			{MAC: "AA:BB:CC:00:00:01", Address: "192.0.2.1", Status: "bound", LastSeenSecs: secs(60)},                // свежая аренда → active
			{MAC: "AA:BB:CC:00:00:02", Address: "192.0.2.2", Status: "bound", LastSeenSecs: secs(3600)},              // старая аренда → нет
			{MAC: "AA:BB:CC:00:00:03", Address: "192.0.2.3", Status: "waiting", LastSeenSecs: secs(1)},               // не bound → нет
			{MAC: "AA:BB:CC:00:00:04", Address: "192.0.2.4", Status: "bound", LastSeenSecs: secs(1), Disabled: true}, // отключена → нет
			{MAC: "AA:BB:CC:00:00:05", Address: "192.0.2.5", Status: "bound"},                                        // last-seen не разобран → нет
			{MAC: "AA:BB:CC:00:00:08", Address: "192.0.2.8", Status: "bound", LastSeenSecs: secs(15 * 60)},           // ровно окно → active
		},
		ARP: []RawARP{
			{MAC: "AA:BB:CC:00:00:06", Address: "192.0.2.6", Complete: true},                     // ARP complete → active
			{MAC: "AA:BB:CC:00:00:07", Address: "192.0.2.7", Status: "failed"},                   // failed → нет
			{MAC: "AA:BB:CC:00:00:09", Address: "192.0.2.9", Status: "reachable", Invalid: true}, // invalid → нет
			{MAC: "AA:BB:CC:00:00:0A", Address: "192.0.2.10", Status: "stale", Disabled: true},   // отключена → нет
			{MAC: "AA:BB:CC:00:00:0B", Address: "192.0.2.11", Status: "stale"},                   // stale без флага C → active (рабочий статус)
		},
		Bridge: []RawBridgeHost{
			{MAC: "AA:BB:CC:00:00:0C", Interface: "ether3"},                // хост моста → active
			{MAC: "AA:BB:CC:FF:00:01", Interface: "bridge1", Local: true},  // собственный интерфейс → не active
			{MAC: "AA:BB:CC:00:00:0D", Interface: "ether4", Invalid: true}, // invalid → нет
		},
	}
	snap := merge(raw, MergeOptions{StoreHostnames: true})
	want := map[string]bool{
		"AA:BB:CC:00:00:01": true, "AA:BB:CC:00:00:02": false, "AA:BB:CC:00:00:03": false, "AA:BB:CC:00:00:04": false,
		"AA:BB:CC:00:00:05": false, "AA:BB:CC:00:00:08": true, "AA:BB:CC:00:00:06": true, "AA:BB:CC:00:00:07": false,
		"AA:BB:CC:00:00:09": false, "AA:BB:CC:00:00:0A": false, "AA:BB:CC:00:00:0B": true, "AA:BB:CC:00:00:0C": true,
		"AA:BB:CC:FF:00:01": false, "AA:BB:CC:00:00:0D": false,
	}
	if len(snap.Clients) != len(want) {
		t.Fatalf("устройств %d; ожидалось %d", len(snap.Clients), len(want))
	}
	for mac, active := range want {
		c, ok := byMAC(snap, mac)
		if !ok || c.Active != active {
			t.Errorf("%s: active=%v (есть=%v); ожидалось %v", mac, c.Active, ok, active)
		}
	}
	if c, _ := byMAC(snap, "AA:BB:CC:FF:00:01"); !c.IsRouterIface {
		t.Error("собственный интерфейс не помечен")
	}
	total, active := snap.CountClients()
	if total != 13 || active != 5 {
		t.Errorf("итоги без собственных интерфейсов: всего %d, активных %d", total, active)
	}
}

func TestMergeByMACAndSources(t *testing.T) {
	raw := RawSnapshot{
		Leases: []RawLease{
			{MAC: "AA:BB:CC:00:00:01", Address: "192.0.2.10", Hostname: "Host-Example", Status: "bound", Dynamic: true, LastSeenRaw: "5s", LastSeenSecs: secs(5)},
			// Повтор MAC: рабочая запись предпочтительнее отключённой.
			{MAC: "AA:BB:CC:00:00:01", Address: "192.0.2.99", Disabled: true},
		},
		ARP:    []RawARP{{MAC: "AA:BB:CC:00:00:01", Address: "192.0.2.20", Interface: "bridge1", Status: "reachable", Complete: true}},
		Bridge: []RawBridgeHost{{MAC: "AA:BB:CC:00:00:01", Interface: "ether3", VID: func() *int { v := 20; return &v }()}},
	}
	snap := merge(raw, MergeOptions{StoreHostnames: true})
	if len(snap.Clients) != 1 {
		t.Fatalf("устройств %d", len(snap.Clients))
	}
	c := snap.Clients[0]
	if c.LeaseAddress != "192.0.2.10" || c.ARPAddress != "192.0.2.20" || !c.IPMismatch || c.Hostname != "Host-Example" ||
		c.Interface != "ether3" || c.VID == nil || *c.VID != 20 || !c.DHCPDynamic || c.LastSeenRouter != "5s" || c.ARPStatus != "reachable" {
		t.Fatalf("устройство: %+v", c)
	}
	if strings.Join(c.Sources, ",") != "dhcp,arp,bridge" {
		t.Fatalf("источники: %v", c.Sources)
	}
	if !c.FirstSeenAt.Equal(mergeNow) || !c.LastCollectedAt.Equal(mergeNow) {
		t.Fatalf("время: %+v", c)
	}
}

func TestMergeStoreHostnamesOff(t *testing.T) {
	raw := RawSnapshot{
		Leases:    []RawLease{{MAC: "AA:BB:CC:00:00:01", Hostname: "ivanov-kv15", Status: "bound"}},
		Neighbors: []RawNeighbor{{MAC: "AA:BB:CC:11:00:01", Identity: "switch-example"}},
	}
	snap := merge(raw, MergeOptions{StoreHostnames: false})
	if snap.Clients[0].Hostname != "" {
		t.Fatal("имя хоста сохранено при StoreHostnames=false")
	}
	if snap.Neighbors[0].Identity != "switch-example" {
		t.Fatal("идентификатор соседа — служебное имя сетевого оборудования, он сохраняется")
	}
}

func TestMergeLimitsAndSorting(t *testing.T) {
	var raw RawSnapshot
	for i := 300; i > 0; i-- {
		mac, _ := NormalizeMAC(strings.Repeat("0", 8) + hex4(i))
		raw.Leases = append(raw.Leases, RawLease{MAC: mac, Status: "bound"})
	}
	snap := merge(raw, MergeOptions{MaxClients: 100})
	if len(snap.Clients) != 100 || !snap.Truncated {
		t.Fatalf("устройств %d, truncated=%v", len(snap.Clients), snap.Truncated)
	}
	for i := 1; i < len(snap.Clients); i++ {
		if snap.Clients[i-1].MAC >= snap.Clients[i].MAC {
			t.Fatal("устройства не упорядочены по MAC")
		}
	}
	for i := 0; i < MaxRouterNeighbors+5; i++ {
		raw.Neighbors = append(raw.Neighbors, RawNeighbor{MAC: mustMAC(i + 1000), Interface: "ether1"})
	}
	snap = merge(raw, MergeOptions{})
	if len(snap.Neighbors) != MaxRouterNeighbors || !snap.Truncated {
		t.Fatalf("соседей %d, truncated=%v", len(snap.Neighbors), snap.Truncated)
	}
}

func hex4(i int) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[i>>12&15], digits[i>>8&15], digits[i>>4&15], digits[i&15]})
}

func mustMAC(i int) string {
	m, ok := NormalizeMAC(strings.Repeat("0", 8) + hex4(i))
	if !ok {
		panic("mac")
	}
	return m
}

func TestSanitizeRouterText(t *testing.T) {
	if got := SanitizeRouterText("  a\x00b\x1b[31mc\n\td e  "); got != "ab[31mcde" {
		t.Errorf("управляющие символы: %q", got)
	}
	if got := SanitizeRouterText("\xff\xfeok"); got != "ok" {
		t.Errorf("невалидный UTF-8: %q", got)
	}
	long := strings.Repeat("я", 500)
	if got := SanitizeRouterText(long); len([]rune(got)) != MaxRouterTextRunes {
		t.Errorf("длина %d", len([]rune(got)))
	}
}

func TestParseClientSearch(t *testing.T) {
	cases := []struct {
		q             string
		mac, ip, host string
		wantErr       bool
	}{
		{"aa:bb:cc", "AABBCC", "", "aa:bb:cc", false},
		{"AABB", "AABB", "", "aabb", false},
		{"aa-bb-cc-dd", "AABBCCDD", "", "aa-bb-cc-dd", false},
		{"10.20.", "", "10.20.", "", false},
		{"10.20.30.4", "", "10.20.30.4", "", false},
		{"ivanov", "", "", "ivanov", false},
		{"Иванов", "", "", "иванов", false},
		{"abc", "", "", "abc", false}, // три символа: только имя хоста
		{"ab", "", "", "", true},
		{"", "", "", "", true},
		{"12", "", "", "", true},
		{strings.Repeat("x", 65), "", "", "", true},
	}
	for _, c := range cases {
		got, err := ParseClientSearch(c.q)
		var qe *ClientQueryError
		if c.wantErr {
			if !errors.As(err, &qe) {
				t.Errorf("%q: ошибка %v", c.q, err)
			} else if strings.Contains(qe.Error(), c.q) && c.q != "" {
				t.Errorf("%q: значение строки в тексте ошибки", c.q)
			}
			continue
		}
		if err != nil || got.MACFragment != c.mac || got.IPPrefix != c.ip || got.Hostname != c.host {
			t.Errorf("%q: %+v %v", c.q, got, err)
		}
	}
}

func TestClientCursor(t *testing.T) {
	c := ClientCursor{RouterID: "0192c3a4-5b6c-7d8e-9f00-112233445566", MAC: "AA:BB:CC:00:00:01"}
	s := c.Encode()
	got, err := ParseClientCursor(&s)
	if err != nil || got != c {
		t.Fatalf("круг: %+v %v", got, err)
	}
	if z, err := ParseClientCursor(nil); err != nil || z != (ClientCursor{}) {
		t.Fatalf("нет курсора: %+v %v", z, err)
	}
	bad := "не-курсор"
	if _, err := ParseClientCursor(&bad); err == nil {
		t.Fatal("мусорный курсор принят")
	}
}

// Название из комментария аренды заменяет host-name; без комментария остаётся host-name; при StoreHostnames=false — пусто.
func TestMergeLeaseCommentIsName(t *testing.T) {
	raw := RawSnapshot{Leases: []RawLease{
		{MAC: "AA:BB:CC:00:00:01", Hostname: "device-example", Comment: "Кв. 15 Подъезд 2", Status: "bound"},
		{MAC: "AA:BB:CC:00:00:02", Hostname: "phone-example", Status: "bound"},
	}}
	snap := merge(raw, MergeOptions{StoreHostnames: true})
	a, _ := byMAC(snap, "AA:BB:CC:00:00:01")
	b, _ := byMAC(snap, "AA:BB:CC:00:00:02")
	if a.Hostname != "Кв. 15 Подъезд 2" || b.Hostname != "phone-example" {
		t.Fatalf("имена: %q, %q", a.Hostname, b.Hostname)
	}
	snap = merge(raw, MergeOptions{StoreHostnames: false})
	for _, c := range snap.Clients {
		if c.Hostname != "" {
			t.Fatal("название сохранено при StoreHostnames=false")
		}
	}
}
