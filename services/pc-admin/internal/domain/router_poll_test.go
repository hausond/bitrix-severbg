package domain

import (
	"strings"
	"testing"
	"time"
)

var pt0 = time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)

func policy() PollPolicy {
	return PollPolicy{Collect: true, LightInterval: 30 * time.Minute, SectionsInterval: 6 * time.Hour, ConfigInterval: 24 * time.Hour,
		MaxBackoff: 2 * time.Hour}
}

// После неудачи — сразу потолок (как на эталоне), без наращивания; потолок ниже интервала интервал не уменьшает.
func TestBackoffIsFlatMax(t *testing.T) {
	p := policy()
	if got := p.Backoff(); got != 2*time.Hour {
		t.Errorf("Backoff = %s, ожидалось 2h", got)
	}
	if got := (PollPolicy{LightInterval: time.Hour, MaxBackoff: time.Minute}).Backoff(); got != time.Hour {
		t.Errorf("потолок ниже интервала: %s", got)
	}
	if got := p.NextAfterFailure(pt0); !got.Equal(pt0.Add(2 * time.Hour)) {
		t.Errorf("NextAfterFailure: %s", got)
	}
	if got := p.NextAfterSuccess(pt0); !got.Equal(pt0.Add(30 * time.Minute)) {
		t.Errorf("NextAfterSuccess (сброс после удачи): %s", got)
	}
}

// Без Collect у сеанса нет ни тяжёлого профиля, ни конфигурации.
func TestDueProfilesWithoutCollect(t *testing.T) {
	p := policy()
	p.Collect = false
	due := pt0.Add(-time.Second)
	prof, ok := p.DueProfiles(pt0, PollState{Enabled: true, NextDueAt: &due})
	if !ok || prof.Sections || prof.Config {
		t.Fatalf("только проверка связи: %+v %v", prof, ok)
	}
}

func TestDueProfiles(t *testing.T) {
	p := policy()
	due := pt0.Add(-time.Second)
	st := PollState{Enabled: true, NextDueAt: &due}
	prof, ok := p.DueProfiles(pt0, st)
	if !ok || !prof.Sections || !prof.Config || prof.Name() != ProfileConfig {
		t.Fatalf("первый опрос: нужны все профили: %+v %v", prof, ok)
	}
	// Тяжёлый и конфиг подходят отдельно по своим интервалам.
	sec, cfg := pt0.Add(-time.Hour), pt0.Add(-time.Hour)
	st.LastSectionsAt, st.LastConfigAt = &sec, &cfg
	prof, ok = p.DueProfiles(pt0, st)
	if !ok || prof.Sections || prof.Config || prof.Name() != ProfileLight {
		t.Fatalf("только лёгкий: %+v %v", prof, ok)
	}
	sec = pt0.Add(-7 * time.Hour)
	prof, _ = p.DueProfiles(pt0, st)
	if !prof.Sections || prof.Config || prof.Name() != ProfileSections {
		t.Fatalf("лёгкий + разделы: %+v", prof)
	}
	// Не пора и выключено.
	later := pt0.Add(time.Minute)
	st.NextDueAt = &later
	if _, ok := p.DueProfiles(pt0, st); ok {
		t.Fatal("рано: профили не должны подходить")
	}
	st.NextDueAt, st.Enabled = &due, false
	if _, ok := p.DueProfiles(pt0, st); ok {
		t.Fatal("опрос выключен: профили не должны подходить")
	}
}

func TestJitterDeterministicAndSpread(t *testing.T) {
	span := 15 * time.Minute
	if Jitter("a", span) != Jitter("a", span) {
		t.Fatal("смещение должно быть одним и тем же для одного id")
	}
	if Jitter("a", 0) != 0 || Jitter("a", -time.Second) != 0 {
		t.Fatal("без интервала смещения нет")
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		j := Jitter(string(rune('A'+i%26))+strings.Repeat("x", i), span)
		if j < 0 || j >= span {
			t.Fatalf("смещение вне [0, span): %s", j)
		}
		seen[j] = true
	}
	if len(seen) < 30 {
		t.Fatalf("смещения не раздвинуты: %d разных из 50", len(seen))
	}
}

func TestFailureClasses(t *testing.T) {
	for _, c := range []string{RouterErrTimeout, RouterErrRefused} {
		if !IsNetworkFailure(c) || IsPausingFailure(c) {
			t.Errorf("%s: сетевая неудача", c)
		}
	}
	for _, c := range []string{RouterErrAuthFailed, RouterErrHostKeyMismatch} {
		if IsNetworkFailure(c) || !IsPausingFailure(c) {
			t.Errorf("%s: неудача с паузой", c)
		}
	}
	if IsNetworkFailure("x") || IsPausingFailure("x") {
		t.Error("неизвестный код не относится ни к одному классу")
	}
}

func rc(mac, ip, iface string) RouterClient {
	return RouterClient{MAC: mac, ARPAddress: ip, Interface: iface, Present: true}
}

func TestDiffDevices(t *testing.T) {
	prev := []ClientView{
		{MAC: "AA:00:00:00:00:01", IP: "192.0.2.1", Interface: "ether2", Present: true, LastPresent: pt0.Add(-time.Hour)},
		{MAC: "AA:00:00:00:00:02", IP: "192.0.2.2", Interface: "ether3", Present: true, LastPresent: pt0.Add(-time.Hour)},
		{MAC: "AA:00:00:00:00:03", IP: "192.0.2.3", Interface: "ether4", Present: true, LastPresent: pt0.Add(-48 * time.Hour)},
		{MAC: "AA:00:00:00:00:04", IP: "192.0.2.4", Interface: "ether5", Present: true, LastPresent: pt0.Add(-time.Hour)},
		{MAC: "AA:00:00:00:00:05", IP: "192.0.2.5", Interface: "ether6", Present: false, LastPresent: pt0.Add(-72 * time.Hour)},
		{MAC: "AA:00:00:00:00:06", IP: "", Interface: "ether7", Present: true, LastPresent: pt0.Add(-time.Hour), Local: true},
	}
	next := []RouterClient{
		rc("AA:00:00:00:00:01", "192.0.2.1", "ether2"),  // без изменений
		rc("AA:00:00:00:00:02", "192.0.2.22", "ether3"), // сменился IP
		rc("AA:00:00:00:00:04", "192.0.2.4", "ether9"),  // сменился порт
		rc("AA:00:00:00:00:05", "192.0.2.5", "ether6"),  // вернулся после отсутствия
		rc("AA:00:00:00:00:07", "192.0.2.7", "ether1"),  // новый
		{MAC: "AA:00:00:00:00:08", ARPAddress: "192.0.2.8", Interface: "bridge", Present: true, IsRouterIface: true},
	}
	d := DiffDevices(prev, next, pt0, 24*time.Hour)
	got := map[string]string{}
	for _, e := range d.Events {
		got[e.Kind+"/"+e.MAC] = e.Details["old_ip"] + e.Details["old_interface"]
	}
	want := map[string]string{
		EventDeviceIPChanged + "/AA:00:00:00:00:02":   "192.0.2.2",
		EventDevicePortChanged + "/AA:00:00:00:00:04": "ether5",
		EventDeviceAppeared + "/AA:00:00:00:00:07":    "",
		EventDeviceGone + "/AA:00:00:00:00:03":        "", // пропало 48 ч назад
	}
	if len(got) != len(want) {
		t.Fatalf("события: %v", got)
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("нет события %s (детали %q): %v", k, v, got)
		}
	}
	if len(d.Returned) != 1 || d.Returned[0] != "AA:00:00:00:00:05" {
		t.Errorf("вернувшиеся: %v", d.Returned)
	}
	// Пропавшее недавно (01, 02, 04) события не даёт, собственный интерфейс (06) — тоже; уже пропавшее и ушедшее за порог
	// (05) подтверждает прежнее событие (дубликат отсекает база по ключу).
	d = DiffDevices(prev, nil, pt0, 24*time.Hour)
	if len(d.Events) != 2 {
		t.Fatalf("события пропажи: %+v", d.Events)
	}
	for _, e := range d.Events {
		if (e.MAC != "AA:00:00:00:00:03" && e.MAC != "AA:00:00:00:00:05") || e.Kind != EventDeviceGone {
			t.Errorf("лишнее событие: %+v", e)
		}
	}
}

func TestDiffDevicesWirelessRoamingIsNotPortChange(t *testing.T) {
	prev := []ClientView{{MAC: "AA:00:00:00:00:01", IP: "192.0.2.1", Interface: "wlan1-2g", Present: true, LastPresent: pt0}}
	d := DiffDevices(prev, []RouterClient{rc("AA:00:00:00:00:01", "192.0.2.1", "wlan2-5g")}, pt0, time.Hour)
	if len(d.Events) != 0 {
		t.Fatalf("роуминг между беспроводными интерфейсами не событие: %+v", d.Events)
	}
	d = DiffDevices(prev, []RouterClient{rc("AA:00:00:00:00:01", "192.0.2.1", "ether5")}, pt0, time.Hour)
	if len(d.Events) != 1 || d.Events[0].Kind != EventDevicePortChanged {
		t.Fatalf("с беспроводного на проводной — смена порта: %+v", d.Events)
	}
}

func TestDiffDevicesCapsEvents(t *testing.T) {
	var next []RouterClient
	for i := 0; i < MaxEventsPerSnapshot+30; i++ {
		next = append(next, rc("AA:00:00:00:"+hex2(i>>8)+":"+hex2(i), "192.0.2.1", "ether1"))
	}
	d := DiffDevices(nil, next, pt0, time.Hour)
	if len(d.Events) != MaxEventsPerSnapshot || d.Dropped != 30 {
		t.Fatalf("предел событий за снимок: %d событий, отброшено %d", len(d.Events), d.Dropped)
	}
}

func hex2(n int) string {
	const digits = "0123456789ABCDEF"
	n &= 0xff
	return string([]byte{digits[n>>4], digits[n&15]})
}

func TestRebooted(t *testing.T) {
	a, b := int64(1000), int64(50)
	if !Rebooted(&a, &b) || Rebooted(&b, &a) || Rebooted(nil, &a) || Rebooted(&a, nil) || Rebooted(&a, &a) {
		t.Fatal("перезагрузка — только уменьшение аптайма при известных значениях")
	}
}

func TestExposedServices(t *testing.T) {
	data := []byte(`{"services":[{"name":"telnet","disabled":false},{"name":"ssh","disabled":false},
		{"name":"www","disabled":true},{"name":"api","disabled":false}]}`)
	set, ok := ExposedServices(data)
	if !ok || !set["telnet"] || !set["api"] || set["www"] || set["ssh"] || len(set) != 2 {
		t.Fatalf("включённые небезопасные службы: %v %v", set, ok)
	}
	for _, bad := range [][]byte{nil, []byte(`not json`), []byte(`{}`)} {
		if _, ok := ExposedServices(bad); ok {
			t.Errorf("%q: данные не разобрались, сравнения не делаются", bad)
		}
	}
}

func TestDetailsSanitizeAndLimit(t *testing.T) {
	d := Details("k", "a\x00b\nc", "empty", "", "long", strings.Repeat("я", 200), "odd")
	if _, ok := d["empty"]; ok {
		t.Error("пустые значения не пишутся")
	}
	if _, ok := d["odd"]; ok {
		t.Error("ключ без значения отбрасывается")
	}
	if strings.ContainsAny(d["k"], "\x00\n") {
		t.Errorf("управляющие символы не очищены: %q", d["k"])
	}
	if n := len([]rune(d["long"])); n != MaxEventDetailRunes {
		t.Errorf("длина значения: %d", n)
	}
	if DetailsJSON(nil) != "{}" || DetailsJSON(map[string]string{}) != "{}" {
		t.Error("пустые детали — {}")
	}
}

func TestEventKindsCatalog(t *testing.T) {
	for _, k := range EventKinds {
		if !ValidEventKind(k) || !ValidEventSeverity(EventSeverityOf(k)) {
			t.Errorf("%s: нет в справочнике", k)
		}
	}
	if ValidEventKind("nope") || ValidEventSeverity("fatal") {
		t.Error("неизвестные значения приняты")
	}
	for _, k := range []string{EventRouterUnreachable, EventRouterPaused, EventDeviceGone, EventRouterServiceOpen, EventSchedulerHalted, EventNetworkIssue} {
		if !IsStateEvent(k) {
			t.Errorf("%s — событие-состояние", k)
		}
	}
	for _, k := range []string{EventDeviceAppeared, EventRouterRecovered, EventRouterRebooted, EventRouterConfig, EventSchedulerResumed} {
		if IsStateEvent(k) {
			t.Errorf("%s — разовое событие", k)
		}
	}
}
