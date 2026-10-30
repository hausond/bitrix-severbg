package main

import (
	"strings"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/docs"
	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/ipeye"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

// Адреса и названия групп выдуманы.
func TestCompareIPEYE(t *testing.T) {
	dir := houses.New([]houses.House{
		{ID: "h1", City: "Тестоград", Street: "Вымышленная", House: "12", Cameras: true, CamerasVerified: true,
			IPEYEGroup: "МКД Вымышленная 12", IPEYEGroupIDs: []int64{20}}, // верно
		{ID: "h2", City: "Тестоград", Street: "Пробная", House: "3", Cameras: true, CamerasVerified: true,
			IPEYEGroup: "МКД Пробная 3"}, // id не заполнен — подсказка
		{ID: "h3", City: "Тестоград", Street: "Учебная", House: "5", Cameras: true, CamerasVerified: true,
			IPEYEGroup: "МКД Учебная 5", IPEYEGroupIDs: []int64{20}}, // чужой id
		{ID: "h4", City: "Тестоград", Street: "Дальняя", House: "1", Cameras: true, CamerasVerified: true,
			IPEYEGroup: "Нет такой", IPEYEGroupIDs: []int64{99}},
		{ID: "h5", City: "Тестоград", Street: "Ближняя", House: "2", Cameras: true},
	})
	// Как после AssignGroupIDs с якорями: у трёх групп id известен, «Склад» — пустая.
	snap := &ipeye.Snapshot{
		Groups: []ipeye.Group{
			{Name: "МКД Вымышленная 12", ID: 20, Cameras: []string{"a"}},
			{Name: "МКД  Пробная 3", ID: 30, Cameras: []string{"b"}}, // лишний пробел — то же название
			{Name: "МКД Учебная 5", ID: 40, Cameras: []string{"c"}},
			{Name: "Склад"},
		},
		Devices: []ipeye.Device{{Devcode: "a", GroupID: 20}, {Devcode: "b", GroupID: 30}, {Devcode: "c", GroupID: 40}},
	}
	c := compareIPEYE(dir, snap)
	if len(c.unknownNames) != 1 || c.unknownNames[0].house.ID != "h4" {
		t.Fatalf("несуществующие названия: %+v", c.unknownNames)
	}
	if len(c.badIDs) != 1 || c.badIDs[0].house.ID != "h4" {
		t.Fatalf("id без камер: %+v", c.badIDs)
	}
	if len(c.mismatched) != 1 || c.mismatched[0].house.ID != "h3" || !strings.Contains(c.mismatched[0].text, "id 40") {
		t.Fatalf("не сходятся: %+v", c.mismatched)
	}
	if len(c.suggested) != 1 || c.suggested[0].house.ID != "h2" || !strings.Contains(c.suggested[0].text, "→ 30") {
		t.Fatalf("подсказка: %+v", c.suggested)
	}
	if len(c.camerasNoIDs) != 1 || c.camerasNoIDs[0].ID != "h5" {
		t.Fatalf("с камерами без группы: %+v", c.camerasNoIDs)
	}
	if len(c.empty) != 1 || c.empty[0].Name != "Склад" || len(c.unreferenced) != 1 || c.unreferenced[0].Name != "Склад" {
		t.Fatalf("пустые/не в справочнике: %+v %+v", c.empty, c.unreferenced)
	}
}

// Предложение по домам: группы — только если доступ есть хотя бы у половины жильцов.
func TestBuildProposals(t *testing.T) {
	snap := &ipeye.Snapshot{Groups: []ipeye.Group{{Name: "МКД Тестовая 1", ID: 10}}}
	byLogin := map[string]*loginEvidence{
		"h1": {house: houses.House{ID: "h1"}, users: 3, combos: map[string]int{"10": 3}},
		"h2": {house: houses.House{ID: "h2", Cameras: true}, users: 5, noRights: 4, combos: map[string]int{"10": 1}},
		"h3": {house: houses.House{ID: "h3"}, users: 2, noRights: 2, combos: map[string]int{}},
	}
	props := buildProposals(archiveReport{byHouse: map[string]*houseEvidence{}}, byLogin, snap)
	if len(props) != 3 {
		t.Fatalf("предложений: %+v", props)
	}
	if p := props[0]; p.IPEYEGroup != "МКД Тестовая 1" || len(p.IPEYEGroupIDs) != 1 || p.IPEYEGroupIDs[0] != 10 || !p.Cameras || !p.CamerasVerified {
		t.Fatalf("h1: %+v", p)
	}
	if p := props[1]; len(p.IPEYEGroupIDs) != 0 || !strings.Contains(p.Note, "не предлагаю") {
		t.Fatalf("h2 (меньшинство): %+v", p)
	}
	if p := props[2]; len(p.IPEYEGroupIDs) != 0 || !strings.Contains(p.Note, "ни у кого нет") {
		t.Fatalf("h3 (без прав): %+v", p)
	}
}

// Префикс дома — самый частый в формате «префикс_kvN» среди логинов жильцов;
// без логинов — по образцу (транслит улицы + номер, мкр — mkr<N>-<дом>).
func TestHousePrefixes(t *testing.T) {
	dir := houses.New([]houses.House{
		{ID: "h1", City: "пгт Тестовый", Street: "Тестовая", House: "10"},
		{ID: "h2", City: "пгт Тестовый", Street: "Учебная", House: "10"},
		{ID: "h3", City: "г. Тестоград", Street: "мкр 99", House: "1/2"},
		{ID: "h4", City: "г. Тестоград", Street: "Высоковольтная", House: "6/1"},
		{ID: "h5", City: "г. Тестоград", Street: "мкр 99", House: "11/1"},
	})
	snap := &ipeye.Snapshot{Users: []ipeye.PseudoUser{
		{ID: 1, Login: "Test10_kv9001"}, {ID: 2, Login: "test10_kv9022"}, {ID: 3, Login: "Test10_kv9003"}, {ID: 4, Login: "test10"},
		{ID: 5, Login: "uch10_a"}, {ID: 6, Login: "mkr99-1_2-9015kv"}, {ID: 7, Login: "policy_05"},
	}}
	rows := housePrefixes(snap, dir)
	got := map[string]prefixRow{}
	for _, r := range rows {
		got[r.house.ID] = r
	}
	if r := got["h1"]; r.prefix != "Test10" || r.source != "логины" || r.logins != 4 || r.matched != 4 || r.kv != 3 {
		t.Fatalf("h1: %+v", r)
	}
	if r := got["h2"]; r.prefix != "uch10" || r.source != "логины (не _kv)" {
		t.Fatalf("h2: %+v", r)
	}
	if r := got["h3"]; r.prefix != "mkr99-1_2" || r.kv != 0 {
		t.Fatalf("h3: %+v", r)
	}
	if r := got["h4"]; r.prefix != "VYSO6-1" || r.source != "предложен" {
		t.Fatalf("h4: %+v", r)
	}
	if r := got["h5"]; r.prefix != "MKR99-11_1" || r.source != "предложен" {
		t.Fatalf("h5: %+v", r)
	}
}

// Шаблон логина — номер квартиры рядом с «kv» заменён на {flat}; поиск без учёта регистра.
func TestLoginTemplates(t *testing.T) {
	for in, want := range map[string]string{
		"TEST10_kv9012":        "TEST10_kv{flat}",
		"mkr99-1_2-9015kv":     "mkr99-1_2-{flat}kv",
		"teststreet30_9001_kv": "teststreet30_{flat}_kv",
		"A_10_kv_9007":         "A_10_kv_{flat}",
		"TESTZK_6-1-2P":        "",
		"TESTA19042_KV":        "TESTA{flat}_KV", // без префикса дома граница не видна
		"uch10_a":              "",
	} {
		if got := loginTemplate(in); got != want {
			t.Errorf("loginTemplate(%q) = %q, ждали %q", in, got, want)
		}
	}
	tpl := []string{"MKR99-1_2_kv{flat}", "mkr99-1_2-{flat}kv"}
	for login, want := range map[string]bool{"MKR99-1_2-9015KV": true, "mkr99-1_2_kv9007a": true, "mkr99-1_2-kv": false, "mkr99-1_3-9015kv": false} {
		if got := matchTemplates(login, tpl); got != want {
			t.Errorf("matchTemplates(%q) = %v", login, got)
		}
	}
	// Дом по префиксу справочника: самый длинный префикс.
	dir := houses.New([]houses.House{
		{ID: "h1", City: "г. Тестоград", Street: "мкр 99", House: "1", LoginPrefix: "MKR99-1"},
		{ID: "h2", City: "г. Тестоград", Street: "мкр 99", House: "1/2", LoginPrefix: "MKR99-1_2"},
		{ID: "h3", City: "пгт Тестовый", Street: "Высоковольтная", House: "6/1", LoginPrefix: "TESTZK_6-1"},
	})
	for login, want := range map[string]string{"mkr99-1_2-9015": "h2", "MKR99-1-9003": "h1", "testzk_6-1-2p": "h3", "testzk_6-12": ""} {
		h, kind := loginHouse(login, dir)
		if got := h.ID; kind != "house" && got != "" || got != want {
			t.Errorf("loginHouse(%q) = %q (%s), ждали %q", login, got, kind, want)
		}
	}
}

// Логин псевдопользователя → дом справочника.
func TestLoginHouse(t *testing.T) {
	dir := houses.New([]houses.House{
		{ID: "h1", City: "пгт Тестовый", Street: "Тестовая", House: "10"},
		{ID: "h2", City: "г. Тестоград", Street: "мкр 99", House: "1/2"},
		{ID: "h3", City: "г. Тестоград", Street: "мкр 99", House: "1"},
		{ID: "h4", City: "пгт Тестовый", Street: "Высоковольтная", House: "6/1"},
	})
	for login, want := range map[string]string{
		"test10_kv9045":    "h1",
		"Test10":           "h1",
		"mkr99-1_2-9123kv": "h2",
		"mkr99-1-9015":     "h3",
		"vysok6-1_kv9003":  "h4",
		"parking_st1_9012": "parking",
		"policy_05":        "service",
		"ivanov":           "",
	} {
		h, kind := loginHouse(login, dir)
		got := h.ID
		if kind != "house" {
			got = kind
		}
		if got != want {
			t.Errorf("%s → %q (%s), ждали %q", login, h.ID, kind, want)
		}
	}
}

// Адреса выдуманы.
func TestCheckHouses(t *testing.T) {
	dir := houses.New([]houses.House{
		{ID: "h0001", City: "г. Тестоград", Street: "ул. Вымышленная", House: "12", Cameras: true, CamerasVerified: true, IPEYEGroup: "Вымышленная 12"},
		{ID: "h0002", City: "г. Тестоград", Street: "мкр 17", House: "1/2", Cameras: true, CamerasVerified: true, Aliases: []string{"ул. Учебная, д. 3"}},
		{ID: "h0003", City: "г. Тестоград", Street: "ул. Пробная", House: "7", Cameras: true, CamerasVerified: true},
		{ID: "h0004", City: "г. Тестоград", Street: "ул. Пробная", House: "9"},
	})
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	old, recent := now.AddDate(0, 0, -200), now.AddDate(0, 0, -10)
	addr := func(street, house string) docs.Address {
		return docs.AddressFromParts("г. Тестоград", street, house, "")
	}
	deals := []dealHouseAddr{
		{old, addr("Вымышленная", "12")},
		{recent, addr("мкр 17", "1к2")},
		{recent, addr("Учебная", "3")}, // синоним дома h0002
		{recent, addr("Новостроечная", "1")},
		{recent, addr("Новостроечная", "1")},
		{old, addr("Забытая", "5")}, // давно — не в списке «не нашедших»
		{recent, addr("", "4")},
	}
	rep := checkHouses(dir, deals, now.AddDate(0, 0, -90), 2)
	if len(rep.noGroup) != 2 || rep.noGroup[0].house.ID != "h0002" || rep.noGroup[0].deals != 2 {
		t.Fatalf("без группы: %+v", rep.noGroup)
	}
	if len(rep.unverified) != 1 || rep.unverified[0].house.ID != "h0004" {
		t.Fatalf("не подтверждены: %+v", rep.unverified)
	}
	if rep.noCameras != 1 || len(rep.idle) != 2 || rep.idle[0].ID != "h0003" {
		t.Fatalf("без сделок: %+v", rep.idle)
	}
	if rep.recent != 5 || rep.recentFound != 2 || rep.recentNotFound != 2 || rep.recentNoAddr != 1 {
		t.Fatalf("итоги: %+v", rep)
	}
	if len(rep.unmatched) != 1 || rep.unmatched[0].deals != 2 {
		t.Fatalf("не нашедшие дом: %+v", rep.unmatched)
	}
}

func TestLoginTemplateForPrefix(t *testing.T) {
	if got := loginTemplateFor("TESTA19042_KV", "TESTA1"); got != "TESTA1{flat}_KV" {
		t.Fatalf("с префиксом дома: %q", got)
	}
	if got := loginTemplateFor("teststreet_10_kv_9007", "TEST10"); got != "teststreet_10_kv_{flat}" {
		t.Fatalf("не с префикса: %q", got)
	}
	// Логин без квартиры: номер дома не принимается за квартиру.
	if got := loginTemplateFor("TESTA1_KV", "TESTA1"); got != "" {
		t.Fatalf("без квартиры: %q", got)
	}
}

// Адреса выдуманы.
func TestBuildReasonRows(t *testing.T) {
	dir := houses.New([]houses.House{
		{ID: "h1", City: "Тестоград", Street: "Вымышленная", House: "12", Cameras: false, CamerasVerified: true, LoginPrefix: "vym12"},
		{ID: "h2", City: "Тестоград", Street: "Пробная", House: "3", Cameras: true, CamerasVerified: false, IPEYEGroup: "Группа"},
	})
	src := func(id int64, form, houseID string, text string, addr docs.Address, reasons ...string) reasonSource {
		return reasonSource{req: requests.State{DealID: id, Form: form, HouseID: houseID, Reasons: reasons}, addr: addr, text: text}
	}
	lost := docs.AddressFromParts("Тестоград", "Вымышленая", "13", "")
	rows := buildReasonRows([]reasonSource{
		src(1, "ipeye_access", "h1", "", docs.Address{}, "house_no_cameras", "no_account"),
		src(2, "video_fragment", "h1", "", docs.Address{}, "house_no_cameras"),
		src(3, "video_fragment", "h1", "", docs.Address{}, "house_no_cameras"),
		src(4, "ipeye_access", "h2", "", docs.Address{}, "house_cameras_unverified"),
		src(5, "ipeye_access", "", "Тестоград, Вымышленая, д. 13", lost, "house_not_found"),
		src(6, "video_fragment", "", "Тестоград, Вымышленая, д. 13", lost, "house_not_found"),
		src(7, "ipeye_access", "", "", docs.Address{}, "house_address_unknown"),
		src(8, "ipeye_access", "h1", "", docs.Address{}, "passport_missing"), // не из целевых
	}, dir)
	if len(rows) != 4 {
		t.Fatalf("строк %d: %+v", len(rows), rows)
	}
	// Порядок: причины как в houseReasons, внутри — по числу заявок.
	if r := rows[0]; r.reason != "house_no_cameras" || r.total() != 3 || r.byForm["video_fragment"] != 2 ||
		r.house == nil || len(r.house.LoginTemplates()) == 0 {
		t.Fatalf("house_no_cameras: %+v", r)
	}
	if r := rows[1]; r.reason != "house_cameras_unverified" || r.address != "Тестоград, Пробная, д. 3" {
		t.Fatalf("house_cameras_unverified: %+v", r)
	}
	if r := rows[2]; r.reason != "house_not_found" || r.total() != 2 || !strings.HasPrefix(r.nearest, "Тестоград, Вымышленная, д. 12") {
		t.Fatalf("house_not_found: %+v", r)
	}
	if r := rows[3]; r.reason != "house_address_unknown" || r.house != nil || !strings.Contains(r.address, "адреса нет") {
		t.Fatalf("house_address_unknown: %+v", r)
	}
	var sb strings.Builder
	printHouseReasonRows(&sb, rows, []string{"ipeye_access", "video_fragment"})
	if !strings.Contains(sb.String(), "== house_not_found ==") || !strings.Contains(sb.String(), "ближайший дом справочника") {
		t.Fatalf("вывод:\n%s", sb.String())
	}
}
