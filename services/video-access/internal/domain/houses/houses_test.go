package houses

import (
	"os"
	"path/filepath"
	"testing"

	"bitrix-auto/services/video-access/internal/domain/docs"
)

// Все адреса в тестах выдуманы.

func testDir() *Directory {
	return New([]House{
		{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "12 корп. 1", IPEYEGroup: "grp-vym-12"},
		{ID: "h0002", City: "Тестоград", Street: "пр-кт Учебный", House: "7а"},
		{ID: "h0003", City: "Тестоград", Street: "ул. Пробная", House: "3"},
		{ID: "h0004", City: "Примерск", Street: "ул. Пробная", House: "3"},
	})
}

func TestFindExactAndFuzzy(t *testing.T) {
	d := testDir()
	// Адрес ЕГРН с квартирой и областью — квартира не мешает.
	h, res := d.Find(docs.ParseAddress("Тестовая область, г. Тестоград, ул. Вымышленная, д. 12, корп. 1, кв. 45"), 2)
	if res != Found || h.ID != "h0001" {
		t.Fatalf("точный поиск: %v %+v", res, h)
	}
	// Ошибка OCR в названии улицы.
	h, res = d.Find(docs.ParseAddress("г. Тестоград, ул. Вымышлеиная, д. 12к1, кв. 45"), 2)
	if res != Found || h.ID != "h0001" {
		t.Fatalf("нечёткий поиск: %v %+v", res, h)
	}
	// Другой номер дома — не найден.
	if _, res = d.Find(docs.ParseAddress("г. Тестоград, ул. Вымышленная, д. 14, кв. 1"), 2); res != NotFound {
		t.Fatalf("другой дом: %v", res)
	}
	// Без города одинаковые улица и дом в двух городах — неоднозначно.
	if _, res = d.Find(docs.AddressFromParts("", "Пробная", "3", ""), 2); res != Ambiguous {
		t.Fatalf("неоднозначный: %v", res)
	}
	// С городом — однозначно.
	h, res = d.Find(docs.AddressFromParts("Примерск", "ул. Пробная", "д. 3", "10"), 2)
	if res != Found || h.ID != "h0004" {
		t.Fatalf("с городом: %v %+v", res, h)
	}
}

func TestMergeKeepsGroupsAndIDs(t *testing.T) {
	existing := []House{{ID: "h0007", City: "Тестоград", Street: "ул. Вымышленная", House: "12", IPEYEGroup: "grp", Deals: 1}}
	scanned := []House{
		{City: "Тестоград", Street: "Вымышленная", House: "д. 12", Deals: 5}, // тот же дом, другое написание
		{City: "Тестоград", Street: "ул. Новая", House: "1", Deals: 2},
	}
	out, added := Merge(existing, scanned)
	if added != 1 || len(out) != 2 {
		t.Fatalf("added=%d len=%d", added, len(out))
	}
	if out[0].ID != "h0007" || out[0].IPEYEGroup != "grp" || out[0].Deals != 5 {
		t.Fatalf("существующий дом изменён: %+v", out[0])
	}
	if out[1].ID != "h0008" || out[1].IPEYEGroup != "" {
		t.Fatalf("новый дом: %+v", out[1])
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "houses.yaml")
	if err := saveFile(path, testDir().Houses, nil); err != nil {
		t.Fatal(err)
	}
	d, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Houses) != 4 || d.Houses[0].House != "12 корп. 1" || d.Houses[0].IPEYEGroup != "grp-vym-12" {
		t.Fatalf("после чтения: %+v", d.Houses)
	}
	if h, ok := d.ByID("h0002"); !ok || h.House != "7а" {
		t.Fatalf("ByID: %+v %v", h, ok)
	}
}

func TestFindByAlias(t *testing.T) {
	d := New([]House{
		// Дом записан по улице; в ЕГРН его адрес — по микрорайону.
		{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "5", Aliases: []string{"мкр. 16А, д. 5", "мкр-н Учебный, зд. 5"}},
		{ID: "h0002", City: "Тестоград", Street: "мкр 16-А", House: "7"},
	})
	for _, s := range []string{
		"Российская Федерация, Тестовый автономный округ - Тестия, г Тестоград, мкр 16-А, д 5, кв 12",
		"г. Тестоград, микрорайон 16 А, дом 5, квартира 3",
		"г. Тестоград, мкр. Учебный, д. 5, кв. 1",
		"г. Тестоград, ул. Вымышленная, д. 5, кв. 9",
	} {
		h, res := d.Find(docs.ParseAddress(s), 2)
		if res != Found || h.ID != "h0001" {
			t.Errorf("%q: %v %s", s, res, h.ID)
		}
	}
	// Тот же микрорайон, другой дом — свой дом, а не синоним.
	if h, res := d.Find(docs.ParseAddress("г. Тестоград, мкр 16а, д. 7, кв. 1"), 2); res != Found || h.ID != "h0002" {
		t.Errorf("мкр 16а, д. 7: %v %s", res, h.ID)
	}
	// Адрес без дома в справочнике.
	if _, res := d.Find(docs.ParseAddress("г. Тестоград, мкр 16а, д. 9, кв. 1"), 2); res != NotFound {
		t.Errorf("мкр 16а, д. 9: %v", res)
	}
}

func TestMergeUsesAliases(t *testing.T) {
	existing := []House{{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "5", Aliases: []string{"мкр. 16А, д. 5"}}}
	scanned := []House{
		{City: "Тестоград", Street: "Вымышленная", House: "5", Deals: 3},
		{City: "Тестоград", Street: "мкр 16-А", House: "5", Deals: 2}, // синоним — не новый дом
	}
	out, added := Merge(existing, scanned)
	if added != 0 || len(out) != 1 || out[0].Deals != 5 {
		t.Fatalf("added=%d out=%+v", added, out)
	}
}

func TestLoadRejectsBadAlias(t *testing.T) {
	path := filepath.Join(t.TempDir(), "houses.yaml")
	if err := saveFile(path, []House{{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "5", Aliases: []string{"просто текст"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFile(path); err == nil {
		t.Fatal("синоним без улицы и дома должен быть ошибкой")
	}
}

// Группы IPEYE, обязательный набор, manual_extra и префикс логина — сохраняются и проверяются.
func TestIPEYEFieldsRoundTripAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "houses.yaml")
	h := House{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "6/1", Cameras: true, CamerasVerified: true,
		IPEYEGroup: "Двор; Улица", IPEYEGroupIDs: []int64{10, 20, 30}, RequiredGroupIDs: []int64{10, 20}, ManualExtra: true,
		LoginPrefix: "vym6-1"}
	if err := saveFile(path, []House{h}, nil); err != nil {
		t.Fatal(err)
	}
	d, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := d.Houses[0]
	if got.LoginPrefix != "vym6-1" || !got.ManualExtra || len(got.RequiredGroups()) != 2 || len(got.GroupNames()) != 2 {
		t.Fatalf("после чтения: %+v", got)
	}
	if hs := (House{IPEYEGroupIDs: []int64{5}}); len(hs.RequiredGroups()) != 1 || hs.RequiredGroups()[0] != 5 {
		t.Fatal("без required_group_ids обязательны все ipeye_group_ids")
	}
	for _, bad := range []House{
		{ID: "h0001", City: "Т", Street: "ул. В", House: "1", IPEYEGroupIDs: []int64{10}, RequiredGroupIDs: []int64{99}},
		{ID: "h0001", City: "Т", Street: "ул. В", House: "1", IPEYEGroupIDs: []int64{10}, ManualExtra: true},
	} {
		if err := saveFile(path, []House{bad}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := loadFile(path); err == nil {
			t.Fatalf("ожидалась ошибка: %+v", bad)
		}
	}
}

func TestFindStreetParsedAsCity(t *testing.T) {
	// В выписке «Вымышленная, д. 12» без «ул.» — название попало в город.
	h, res := testDir().Find(docs.Address{City: "вымышленная", House: "12к1"}, 2)
	if res != Found || h.ID != "h0001" {
		t.Fatalf("улица в городе: %v %+v", res, h)
	}
}

func TestDistrictHouseAndPlaceholders(t *testing.T) {
	d := New([]House{
		{ID: "h0001", City: "г. Пробный", Street: "мкр 17", House: "1/2"},
		{ID: "h0002", City: "новый", Street: "Учебная", House: "8/1"}, // город — заглушка списка
	})
	h, res := d.Find(docs.ParseAddress("г. Пробный, мкр. 17-й, д. 1к2, кв. 3"), 2)
	if res != Found || h.ID != "h0001" {
		t.Fatalf("микрорайон: %v %+v", res, h)
	}
	h, res = d.Find(docs.ParseAddress("г. Пробный, ул. Учебная, д. 8, корп. 1"), 2)
	if res != Found || h.ID != "h0002" {
		t.Fatalf("дом без города: %v %+v", res, h)
	}
}

func TestMergeResetsUnseenDeals(t *testing.T) {
	existing := []House{
		{ID: "h0001", City: "Тестоград", Street: "ул. Вымышленная", House: "12", Deals: 7, Aliases: []string{"мкр. 3, д. 1"}},
		{ID: "h0002", City: "Тестоград", Street: "ул. Старая", House: "1", Deals: 4},
	}
	// Адрес из сделок в написании синонима — счётчик складывается с основным.
	scanned := []House{
		{City: "Тестоград", Street: "Вымышленная", House: "12", Deals: 5},
		{City: "Тестоград", Street: "мкр 3", House: "1", Deals: 2},
	}
	out, added := Merge(existing, scanned)
	if added != 0 || out[0].Deals != 7 || out[1].Deals != 0 || len(out[0].Aliases) != 1 {
		t.Fatalf("added=%d %+v", added, out)
	}
}

func TestIgnoredRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "houses.yaml")
	ign := []string{"г. Тестоград, ул. Чужая, д. 1/1"}
	if err := saveFile(path, testDir().Houses, ign); err != nil {
		t.Fatal(err)
	}
	d, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !d.IsIgnored(docs.AddressFromParts("Тестоград", "Чужая", "1 корп. 1", "")) {
		t.Fatal("адрес из ignored не распознан")
	}
	if d.IsIgnored(docs.AddressFromParts("Тестоград", "Чужая", "2", "")) {
		t.Fatal("другой дом не должен быть в ignored")
	}
	if err := saveFile(path, nil, []string{"просто текст"}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFile(path); err == nil {
		t.Fatal("ignored без улицы и дома должен давать ошибку")
	}
}

func TestExampleFileLoads(t *testing.T) {
	d, err := loadFile(filepath.Join("..", "..", "..", "houses.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Houses) != 4 || !d.Houses[0].Cameras || !d.Houses[0].CamerasVerified || d.Houses[0].LoginPrefix == "" ||
		!d.Houses[2].ManualExtra || len(d.Houses[2].RequiredGroups()) != 2 || d.Houses[3].Cameras || len(d.Ignored) != 1 {
		t.Fatalf("образец: %+v %v", d.Houses, d.Ignored)
	}
}

func TestFindSettlementVariants(t *testing.T) {
	// Посёлок с типом «пос.» в справочнике; в выписках — «п.», «поселок», «с.п.», район.
	d := New([]House{
		{ID: "h0001", City: "пос. Светлый", Street: "Юношеская", House: "5"},
		{ID: "h0002", City: "г. Тестоград", Street: "ул. Юношеская", House: "5"},
	})
	for _, s := range []string{
		"п. Светлый, ул. Юношеская, д. 5, кв. 7",
		"поселок Светлый, улица Юношеская, дом 5",
		"Тестовский район, с.п. Светлый, ул. Юношеская, д.5, кв. 7",
		"ХМАО-Югра, Тестовский р-н, пос. Светлый, ул. Юношеская, д. 5",
	} {
		if h, res := d.Find(docs.ParseAddress(s), 2); res != Found || h.ID != "h0001" {
			t.Errorf("%q: %v %+v", s, res, h)
		}
	}
}

func TestServesCity(t *testing.T) {
	d := testDir()
	for city, want := range map[string]bool{
		"Тестоград":                true,
		"тестоград":                true,
		"Тестовый район Тестоград": true, // к городу прилипли слова соседних элементов
		"Примерск":                 true,
		"Дальний":                  false,
		"":                         false,
	} {
		if got := d.ServesCity(docs.AddressFromParts(city, "", "", "").City, 2); got != want {
			t.Errorf("ServesCity(%q) = %v, нужно %v", city, got, want)
		}
	}
	if (*Directory)(nil).ServesCity("Тестоград", 2) {
		t.Error("пустой справочник не обслуживает города")
	}
}

// Корпус указан, а его номер потерян: ближайший дом не берётся.
func TestFindCorpusUnknown(t *testing.T) {
	d := New([]House{
		{ID: "h1", City: "Тестоград", Street: "мкр 17", House: "1"},
		{ID: "h2", City: "Тестоград", Street: "мкр 17", House: "1/1"},
		{ID: "h3", City: "Тестоград", Street: "мкр 17", House: "1/2"},
		{ID: "h4", City: "Тестоград", Street: "мкр 5", House: "9"},
	})
	for _, s := range []string{
		"г. Тестоград, мкр 17, д. 1к, кв. 5",
		"г. Тестоград, мкр 17, д. 1 корп., кв. 5",
		"г. Тестоград, мкр 17, д. 1, корп.",
	} {
		if _, res := d.Find(docs.ParseAddress(s), 2); res != CorpusUnknown {
			t.Errorf("%q: %v, ждали CorpusUnknown", s, res)
		}
	}
	// Все записи корпуса находят свой дом.
	for _, s := range []string{
		"г. Тестоград, мкр 17, д. 1 корп. 2", "г. Тестоград, мкр 17, д. 1 к. 2", "г. Тестоград, мкр 17, д. 1к2",
		"г. Тестоград, мкр 17, д. 1, корпус 2", "г. Тестоград, мкр 17, д. 1/2",
	} {
		if h, res := d.Find(docs.ParseAddress(s), 2); res != Found || h.ID != "h3" {
			t.Errorf("%q: %v %s, ждали h3", s, res, h.ID)
		}
	}
	// Без номера корпуса, но дом без корпуса есть.
	if h, res := d.Find(docs.ParseAddress("г. Тестоград, мкр 17, д. 1, кв. 5"), 2); res != Found || h.ID != "h1" {
		t.Errorf("дом без корпуса: %v %s", res, h.ID)
	}
	// Потерянный корпус у дома, которого нет на улице, — просто не найден.
	if _, res := d.Find(docs.ParseAddress("г. Тестоград, мкр 5, д. 3к"), 2); res != NotFound {
		t.Errorf("нет такого дома: %v", res)
	}
	if _, res := d.Find(docs.ParseAddress("г. Тестоград, мкр 5, д. 9к"), 2); res != CorpusUnknown {
		t.Errorf("дом есть без корпуса: %v", res)
	}
}

// saveFile и loadFile — запись и чтение справочника в тестах (в рабочем коде — config).
func saveFile(path string, hs []House, ignored []string) error {
	data, err := Marshal(hs, ignored)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func loadFile(path string) (*Directory, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, path)
}
